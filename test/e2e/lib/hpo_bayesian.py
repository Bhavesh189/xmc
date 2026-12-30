# Copyright 2026 Google LLC
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

"""Measured Bayesian (``DEFAULT``) HPO KinD E2E scenario and validators (M2 / HPO-11)."""

from __future__ import annotations

import dataclasses
import json
import logging
import math
from collections.abc import Mapping, Sequence
from typing import Any

from test.e2e.lib.hpo_deployer import (
    INGESTION_GATEWAY_URL,
    TRIAL_CLUSTER_IMAGE,
)
from test.e2e.lib.hpo_s1_3 import (
    VIZIER_OWNER_PARENT,
    _kubectl,
    _wait_finalized,
    assert_all_work_units_completed,
    assert_distinct_trials_and_jobsets,
    assert_no_pending_redis_tick,
    assert_study_finalized,
    extract_work_unit_params,
    list_study_jobsets,
    submit_study_config,
    work_unit_id_from_name,
)
from test.e2e.testdata.hpo_trial.trial_worker import (
    FINAL_STEP,
    INTERMEDIATE_STEP,
    OBJECTIVE_METRIC_NAME,
    compute_objective,
    replica_step_values,
)

logger = logging.getLogger("xmc_hpo_e2e")

BAYESIAN_ALGORITHM = "DEFAULT"
BAYESIAN_TRIAL_BUDGET = 7
BAYESIAN_MAX_PARALLEL = 1
BAYESIAN_JOB_NAME = "trainer"
BAYESIAN_REPLICAS = 2
BAYESIAN_EXPECTED_REPLICAS = ("0", "1")
GP_METADATA_NAMESPACE = ":google_gp_ucb_pe_bandit:prediction_in_warped_y_space"
FLOAT_TOLERANCE = 1e-5
BAYESIAN_FINALIZE_TIMEOUT_SECONDS = 600.0

VIZIER_TRIALS_WITH_METADATA_PROBE_SCRIPT = (
    "import json, sys, grpc\n"
    "from vizier._src.service import study_pb2, vizier_service_pb2, vizier_service_pb2_grpc\n"
    'stub = vizier_service_pb2_grpc.VizierServiceStub(grpc.insecure_channel("127.0.0.1:7077"))\n'
    "trials, token = [], ''\n"
    "while True:\n"
    "    req = vizier_service_pb2.ListTrialsRequest(parent=sys.argv[1], page_token=token)\n"
    "    resp = stub.ListTrials(req, timeout=10)\n"
    "    for t in resp.trials:\n"
    "        has_fm = t.HasField('final_measurement')\n"
    "        m = {x.metric_id: x.value for x in t.final_measurement.metrics} if has_fm else {}\n"
    "        step = int(t.final_measurement.step_count) if has_fm else 0\n"
    "        ns = sorted({kv.ns for kv in t.metadata if kv.ns})\n"
    "        trials.append({'id': t.id or t.name.rsplit('/', 1)[-1], "
    "'state': study_pb2.Trial.State.Name(t.state), 'step_count': step, "
    "'metrics': m, 'metadata_namespaces': ns})\n"
    "    if not resp.next_page_token:\n"
    "        break\n"
    "    token = resp.next_page_token\n"
    "print(json.dumps(trials))\n"
)


@dataclasses.dataclass(frozen=True)
class ExpectedWinner:
    """Independently computed winning trial for a completed measured study."""

    work_unit_id: int
    trial_id: str
    objective_value: float
    step: int
    parameters: Mapping[str, float]


def _work_unit_xy(work_unit: Any) -> tuple[float, float]:
    """Extracts float ``(x, y)`` trial parameters from a WorkUnit."""
    params = extract_work_unit_params(work_unit)
    if "x" not in params or "y" not in params:
        raise AssertionError(f"WorkUnit {getattr(work_unit, 'name', '')!r} missing x/y: {params!r}")
    return float(params["x"]), float(params["y"])


def _work_unit_execution_id(work_unit: Any) -> int:
    """Extracts the numeric execution ID from ``current_work_unit_execution``."""
    exe = work_unit.current_work_unit_execution
    raw = getattr(exe, "execution_id", None)
    if raw:
        return int(raw)
    name = str(getattr(exe, "name", ""))
    if "/executions/" in name:
        return int(name.rsplit("/", 1)[-1])
    return 1


def parse_clickhouse_jsonl(raw_stdout: str) -> list[dict[str, Any]]:
    """Parses ClickHouse ``JSONEachRow`` output into a list of row dicts."""
    rows: list[dict[str, Any]] = []
    for line in raw_stdout.splitlines():
        stripped = line.strip()
        if not stripped:
            continue
        parsed = json.loads(stripped)
        if not isinstance(parsed, Mapping):
            raise ValueError(f"Expected JSON object row, got {type(parsed).__name__}")
        rows.append(dict(parsed))
    return rows


def parse_vizier_trials_with_metadata_json(raw_stdout: str) -> list[dict[str, Any]]:
    """Parses JSON trial summaries with metadata namespaces emitted by the Vizier probe."""
    parsed = json.loads(raw_stdout.strip())
    if not isinstance(parsed, list):
        raise ValueError(f"Expected JSON list of Vizier trials, got {type(parsed).__name__}")
    out: list[dict[str, Any]] = []
    for item in parsed:
        if not isinstance(item, Mapping):
            continue
        raw_ns = item.get("metadata_namespaces") or []
        out.append(
            {
                "id": str(item.get("id", "")),
                "state": str(item.get("state", "")),
                "step_count": int(item.get("step_count", 0)),
                "metrics": dict(item["metrics"])
                if isinstance(item.get("metrics"), Mapping)
                else {},
                "metadata_namespaces": [str(ns) for ns in raw_ns],
            }
        )
    return out


def assert_clickhouse_trial_rows(
    rows: Sequence[Mapping[str, Any]],
    xid: int,
    work_units: Sequence[Any],
    *,
    expected_job_name: str = BAYESIAN_JOB_NAME,
    expected_replicas: Sequence[str] = BAYESIAN_EXPECTED_REPLICAS,
) -> None:
    """Asserts ClickHouse ``xmc_metrics`` rows match every trial's IDs, job, replicas, and values."""
    indexed: dict[tuple[int, int, int, str, str, int], float] = {}
    for row in rows:
        if str(row.get("metric_name", "")) != OBJECTIVE_METRIC_NAME:
            continue
        key = (
            int(row["xid"]),
            int(row["work_unit_id"]),
            int(row["execution_id"]),
            str(row["job_name"]),
            str(row["replica_id"]),
            int(row["step"]),
        )
        indexed[key] = float(row["metric_value"])

    for wu in work_units:
        wid = int(work_unit_id_from_name(str(wu.name)))
        eid = _work_unit_execution_id(wu)
        x_val, y_val = _work_unit_xy(wu)
        for replica_id in expected_replicas:
            for step, want_val in replica_step_values(x_val, y_val, replica_id):
                key = (xid, wid, eid, expected_job_name, replica_id, step)
                if key not in indexed:
                    raise AssertionError(f"Missing ClickHouse row for {key!r}")
                got_val = indexed[key]
                if not math.isclose(got_val, want_val, abs_tol=FLOAT_TOLERANCE):
                    raise AssertionError(
                        f"ClickHouse row {key!r} value={got_val!r}, expected {want_val!r}"
                    )


def assert_bayesian_vizier_trials(
    trials: Sequence[Mapping[str, Any]],
    work_units: Sequence[Any],
    metric_id: str = OBJECTIVE_METRIC_NAME,
) -> None:
    """Asserts Vizier final measurements match fixture values and >=1 trial has GP metadata."""
    by_trial_id = {str(t.get("id", "")): t for t in trials if t.get("id")}
    if len(by_trial_id) != len(work_units):
        raise AssertionError(f"Expected {len(work_units)} Vizier trials, got {trials!r}")

    gp_trial_ids: list[str] = []
    for wu in work_units:
        tid = str(wu.trial_id)
        if tid not in by_trial_id:
            raise AssertionError(f"Missing Vizier trial {tid!r} for WorkUnit {wu.name!r}")
        trial = by_trial_id[tid]
        state = str(trial.get("state", ""))
        if state not in ("SUCCEEDED", "COMPLETED"):
            raise AssertionError(f"Trial {tid!r} unexpected state={state!r}")
        metrics = trial.get("metrics")
        if not isinstance(metrics, Mapping) or metric_id not in metrics:
            raise AssertionError(f"Trial {tid!r} missing final metric {metric_id!r}")
        x_val, y_val = _work_unit_xy(wu)
        want_obj = compute_objective(x_val, y_val)
        got_obj = float(metrics[metric_id])
        if not math.isclose(got_obj, want_obj, abs_tol=FLOAT_TOLERANCE):
            raise AssertionError(
                f"Trial {tid!r} final {metric_id}={got_obj!r}, expected {want_obj!r}"
            )
        if int(trial.get("step_count", 0)) != FINAL_STEP:
            raise AssertionError(
                f"Trial {tid!r} final step_count={trial.get('step_count')!r}, expected {FINAL_STEP}"
            )
        namespaces = trial.get("metadata_namespaces") or []
        if GP_METADATA_NAMESPACE in namespaces:
            gp_trial_ids.append(tid)

    if not gp_trial_ids:
        raise AssertionError(
            f"Expected at least one Vizier trial with GP metadata namespace "
            f"{GP_METADATA_NAMESPACE!r}, got {trials!r}"
        )


def compute_expected_winner(work_units: Sequence[Any]) -> ExpectedWinner:
    """Computes the winning trial (minimum objective, lowest ``work_unit_id`` on tie)."""
    if not work_units:
        raise ValueError("Cannot compute expected winner from empty work_units")
    best: ExpectedWinner | None = None
    for wu in work_units:
        wid = int(work_unit_id_from_name(str(wu.name)))
        x_val, y_val = _work_unit_xy(wu)
        obj = compute_objective(x_val, y_val)
        candidate = ExpectedWinner(
            work_unit_id=wid,
            trial_id=str(wu.trial_id),
            objective_value=obj,
            step=FINAL_STEP,
            parameters={"x": x_val, "y": y_val},
        )
        if best is None or (candidate.objective_value, candidate.work_unit_id) < (
            best.objective_value,
            best.work_unit_id,
        ):
            best = candidate
    assert best is not None
    return best


def assert_persisted_winner(result: Any, expected: ExpectedWinner, best_status: Any) -> None:
    """Asserts ``experiment.study_result`` matches ``expected`` across status, value, and params."""
    if result is None or getattr(result, "status", None) != best_status:
        raise AssertionError(f"Expected study_result status {best_status!r}, got {result!r}")
    best = getattr(result, "best_trial", None)
    if best is None:
        raise AssertionError(f"Expected non-None best_trial in {result!r}")
    if int(best.work_unit_id) != expected.work_unit_id or str(best.trial_id) != expected.trial_id:
        raise AssertionError(
            f"Winner mismatch: got wu={best.work_unit_id} trial={best.trial_id!r}, "
            f"expected wu={expected.work_unit_id} trial={expected.trial_id!r}"
        )
    if not math.isclose(
        float(best.objective_value), expected.objective_value, abs_tol=FLOAT_TOLERANCE
    ):
        raise AssertionError(
            f"Winner objective={best.objective_value!r}, expected {expected.objective_value!r}"
        )
    if int(best.step) != expected.step:
        raise AssertionError(f"Winner step={best.step!r}, expected {expected.step!r}")
    got_params = dict(best.parameters)
    if set(got_params.keys()) != set(expected.parameters.keys()):
        raise AssertionError(f"Winner parameters={got_params!r}, expected {expected.parameters!r}")
    for key, want_v in expected.parameters.items():
        if not math.isclose(float(got_params[key]), want_v, abs_tol=FLOAT_TOLERANCE):
            raise AssertionError(f"Winner param {key!r}={got_params[key]!r}, expected {want_v!r}")


def query_clickhouse_metrics_rows(ctx: str, xid: int) -> list[dict[str, Any]]:
    """Queries ClickHouse ``xmc_metrics`` rows for ``xid`` via ``kubectl exec``."""
    sql = (
        "SELECT xid, work_unit_id, execution_id, job_name, replica_id, "
        "metric_name, metric_value, step FROM xmc_metrics "
        f"WHERE xid = {int(xid)} FORMAT JSONEachRow"
    )
    client = 'clickhouse-client --password "$CLICKHOUSE_PASSWORD"'
    proc = _kubectl(
        ctx, "exec", "-i", "deployment/clickhouse", "--", "sh", "-c", client, input_text=sql
    )
    return parse_clickhouse_jsonl(proc.stdout)


def read_vizier_trials_with_metadata(ctx: str, xid: int) -> list[dict[str, Any]]:
    """Reads all Vizier trials and metadata namespaces for ``study-<xid>``."""
    study = f"{VIZIER_OWNER_PARENT}/studies/study-{xid}"
    args = ("exec", "deploy/vizier", "-i", "--", "python", "-", study)
    proc = _kubectl(ctx, *args, input_text=VIZIER_TRIALS_WITH_METADATA_PROBE_SCRIPT)
    return parse_vizier_trials_with_metadata_json(proc.stdout)


def restart_study_controller(ctx: str) -> None:
    """Restarts ``deployment/xmc-study-controller`` and waits for rollout completion."""
    _kubectl(ctx, "rollout", "restart", "deployment/xmc-study-controller")
    _kubectl(
        ctx,
        "rollout",
        "status",
        "deployment/xmc-study-controller",
        "--timeout=180s",
        timeout=190.0,
    )


def read_study_result_fresh_client(xid: int) -> tuple[Any, Any]:
    """Closes any cached gRPC client and reads ``study_result`` through a fresh SDK client."""
    import xm_cloud
    from xmanager_cloud.experiment_state_server import experiment_state_api

    experiment_state_api.get_experiment_state_api().close()
    exp = xm_cloud.get_experiment(xid)
    return exp.study_result, xm_cloud.StudyResultStatus.BEST_TRIAL_FOUND


def run_bayesian_measured_scenario(ctx: str, grpc_endpoint: str) -> None:
    """Runs the M2 / HPO-11 measured Bayesian study E2E scenario in KinD."""
    from xmanager import xm
    from xmanager_cloud.experiment_state_server import experiment_state_api
    from xmanager_cloud.experiment_state_server.proto import study_pb2 as sp

    logger.info("=== [M2 / HPO-11] Measured Bayesian (DEFAULT) study via real xmc SDK ===")
    params = [
        sp.ParameterSpec(
            parameter_id="x", double_value_spec=sp.DoubleValueSpec(min_value=-2.0, max_value=2.0)
        ),
        sp.ParameterSpec(
            parameter_id="y", double_value_spec=sp.DoubleValueSpec(min_value=-2.0, max_value=2.0)
        ),
    ]
    cfg = sp.StudyConfig(
        parameters=params,
        metrics=[sp.MetricSpec(metric_id=OBJECTIVE_METRIC_NAME, goal=sp.MetricSpec.MINIMIZE)],
        max_trial_budget=BAYESIAN_TRIAL_BUDGET,
        max_parallel_trials=BAYESIAN_MAX_PARALLEL,
        algorithm=BAYESIAN_ALGORITHM,
    )
    # Rely on Actuator-injected XMC_XID (do not set XMC_XID here); supply only XMC_GATEWAY_URL.
    xid = submit_study_config(
        "hpo-m2-measured-bayesian",
        cfg,
        lambda exe, ex: xm.Job(
            name=BAYESIAN_JOB_NAME,
            executable=exe,
            executor=ex,
            env_vars={"XMC_GATEWAY_URL": INGESTION_GATEWAY_URL},
        ),
        image_path=TRIAL_CLUSTER_IMAGE,
        executable_name="hpo-trial",
        replicas=BAYESIAN_REPLICAS,
    )
    with experiment_state_api.ExperimentStateGRpcApi(endpoint=grpc_endpoint) as ess:
        exp, wus = _wait_finalized(
            ess, xid, max_parallel=BAYESIAN_MAX_PARALLEL, timeout=BAYESIAN_FINALIZE_TIMEOUT_SECONDS
        )
        assert_study_finalized(exp)
        assert_all_work_units_completed(wus)
        jobsets = list_study_jobsets(ctx, xid)
        assert_distinct_trials_and_jobsets(wus, jobsets, BAYESIAN_TRIAL_BUDGET)
        assert_no_pending_redis_tick(ctx, xid)

    rows = query_clickhouse_metrics_rows(ctx, xid)
    assert_clickhouse_trial_rows(rows, xid, wus)
    trials = read_vizier_trials_with_metadata(ctx, xid)
    assert_bayesian_vizier_trials(trials, wus)

    expected_winner = compute_expected_winner(wus)
    restart_study_controller(ctx)
    result, best_status = read_study_result_fresh_client(xid)
    assert_persisted_winner(result, expected_winner, best_status)
    logger.info(
        "Measured Bayesian study %d passed (winner wu=%d, trial=%s, loss=%.6f, steps=%d..%d).",
        xid,
        expected_winner.work_unit_id,
        expected_winner.trial_id,
        expected_winner.objective_value,
        INTERMEDIATE_STEP,
        FINAL_STEP,
    )
