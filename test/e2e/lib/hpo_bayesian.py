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

import json
import logging
import math
from collections.abc import Mapping, Sequence
from typing import Any, NamedTuple

from test.e2e.lib import hpo_deployer as hd, hpo_s1_3 as hs
from test.e2e.testdata.hpo_trial import trial_worker as tw

logger = logging.getLogger("xmc_hpo_e2e")
BAYESIAN_JOB_NAME, BAYESIAN_EXPECTED_REPLICAS = "trainer", ("0", "1")
GP_METADATA_NAMESPACE = ":google_gp_ucb_pe_bandit:prediction_in_warped_y_space"
FLOAT_TOLERANCE = 1e-5


class ExpectedWinner(NamedTuple):
    """Independently computed winning trial for a completed measured study."""

    work_unit_id: int
    trial_id: str
    objective_value: float
    step: int
    parameters: Mapping[str, float]


def _wu_xy(wu: Any) -> tuple[float, float]:
    p = hs.extract_work_unit_params(wu)
    if "x" not in p or "y" not in p:
        raise AssertionError(f"WorkUnit {getattr(wu, 'name', '')!r} missing x/y: {p!r}")
    return float(p["x"]), float(p["y"])


def parse_clickhouse_jsonl(raw_stdout: str) -> list[dict[str, Any]]:
    """Parses ClickHouse ``JSONEachRow`` output into a list of row dicts."""
    rows = [json.loads(s) for ln in raw_stdout.splitlines() if (s := ln.strip())]
    if any(not isinstance(r, Mapping) for r in rows):
        raise ValueError("Expected JSON object rows from ClickHouse")
    return [dict(r) for r in rows]


def assert_clickhouse_trial_rows(
    rows: Sequence[Mapping[str, Any]], xid: int, work_units: Sequence[Any]
) -> None:
    """Asserts ClickHouse ``xmc_metrics`` rows match every trial's IDs, job, replicas, and values."""
    idx: dict[tuple[int, int, int, str, str, int], float] = {}
    for r in rows:
        if str(r.get("metric_name", "")) == tw.OBJECTIVE_METRIC_NAME:
            k = (int(r["xid"]), int(r["work_unit_id"]), int(r["execution_id"]))
            idx[(*k, str(r["job_name"]), str(r["replica_id"]), int(r["step"]))] = float(
                r["metric_value"]
            )
    for wu in work_units:
        wid, exe = int(hs.work_unit_id_from_name(str(wu.name))), wu.current_work_unit_execution
        eid = int(
            getattr(exe, "execution_id", 0) or str(getattr(exe, "name", "")).rsplit("/", 1)[-1] or 1
        )
        xv, yv = _wu_xy(wu)
        for rep in BAYESIAN_EXPECTED_REPLICAS:
            for step, want in tw.replica_step_values(xv, yv, rep):
                key = (xid, wid, eid, BAYESIAN_JOB_NAME, rep, step)
                if key not in idx or not math.isclose(idx[key], want, abs_tol=FLOAT_TOLERANCE):
                    raise AssertionError(f"CH mismatch {key!r}: got={idx.get(key)!r} want={want!r}")


def assert_bayesian_vizier_trials(
    trials: Sequence[Mapping[str, Any]], work_units: Sequence[Any]
) -> None:
    """Asserts Vizier final measurements match fixture values and >=1 trial has GP metadata."""
    by_id = {str(t.get("id", "")): t for t in trials if t.get("id")}
    if len(by_id) != len(work_units):
        raise AssertionError(f"Expected {len(work_units)} Vizier trials, got {trials!r}")
    gp_found = False
    for wu in work_units:
        tid = str(wu.trial_id)
        tr = by_id.get(tid)
        m = tr.get("metrics") if tr else None
        if tr is None or str(tr.get("state", "")) not in ("SUCCEEDED", "COMPLETED"):
            raise AssertionError(f"Trial {tid!r} missing or bad state: {tr!r}")
        if not isinstance(m, Mapping) or tw.OBJECTIVE_METRIC_NAME not in m:
            raise AssertionError(f"Trial {tid!r} missing metric: {tr!r}")
        want, got = tw.compute_objective(*_wu_xy(wu)), float(m[tw.OBJECTIVE_METRIC_NAME])
        if (
            not math.isclose(got, want, abs_tol=FLOAT_TOLERANCE)
            or int(tr.get("step_count", 0)) != 2
        ):
            raise AssertionError(f"Trial {tid!r} bad value/step: {got!r} vs {want!r}, {tr!r}")
        gp_found = gp_found or GP_METADATA_NAMESPACE in (tr.get("metadata_namespaces") or [])
    if not gp_found:
        raise AssertionError(f"Missing GP metadata {GP_METADATA_NAMESPACE!r} in {trials!r}")


def compute_expected_winner(work_units: Sequence[Any]) -> ExpectedWinner:
    """Computes the winning trial (minimum objective, lowest ``work_unit_id`` on tie)."""
    if not work_units:
        raise ValueError("Cannot compute expected winner from empty work_units")
    cands = []
    for wu in work_units:
        xv, yv = _wu_xy(wu)
        wid = int(hs.work_unit_id_from_name(str(wu.name)))
        cands.append(
            ExpectedWinner(
                wid, str(wu.trial_id), tw.compute_objective(xv, yv), 2, {"x": xv, "y": yv}
            )
        )
    return min(cands, key=lambda c: (c.objective_value, c.work_unit_id))


def assert_persisted_winner(result: Any, expected: ExpectedWinner, best_status: Any) -> None:
    """Asserts ``experiment.study_result`` matches ``expected`` across status, value, and params."""
    best, tol = getattr(result, "best_trial", None), FLOAT_TOLERANCE
    if result is None or getattr(result, "status", None) != best_status or best is None:
        raise AssertionError(f"Expected study_result {best_status!r}, got {result!r}")
    gp = dict(best.parameters)
    ok_p = set(gp) == set(expected.parameters) and all(
        math.isclose(float(gp[k]), v, abs_tol=tol) for k, v in expected.parameters.items()
    )
    ok_v = math.isclose(float(best.objective_value), expected.objective_value, abs_tol=tol)
    if (
        (int(best.work_unit_id), str(best.trial_id), int(best.step))
        != (expected.work_unit_id, expected.trial_id, expected.step)
        or not ok_v
        or not ok_p
    ):
        raise AssertionError(f"Winner mismatch: got {best!r}, expected {expected!r}")


def read_study_result_fresh_client(xid: int) -> tuple[Any, Any]:
    """Closes any cached gRPC client and reads ``study_result`` through a fresh SDK client."""
    import xm_cloud
    from xmanager_cloud.experiment_state_server import experiment_state_api

    experiment_state_api.get_experiment_state_api().close()
    return xm_cloud.get_experiment(xid).study_result, xm_cloud.StudyResultStatus.BEST_TRIAL_FOUND


def run_bayesian_measured_scenario(ctx: str, grpc_endpoint: str) -> None:
    """Runs the M2 / HPO-11 measured Bayesian study E2E scenario in KinD."""
    from xmanager import xm
    from xmanager_cloud.experiment_state_server import experiment_state_api
    from xmanager_cloud.experiment_state_server.proto import study_pb2 as sp

    logger.info("=== [M2 / HPO-11] Measured Bayesian (DEFAULT) study via real xmc SDK ===")
    dbl = sp.DoubleValueSpec(min_value=-2.0, max_value=2.0)
    cfg = sp.StudyConfig(
        parameters=[sp.ParameterSpec(parameter_id=p, double_value_spec=dbl) for p in ("x", "y")],
        metrics=[sp.MetricSpec(metric_id="loss", goal=sp.MetricSpec.MINIMIZE)],
        max_trial_budget=7,
        max_parallel_trials=1,
        algorithm="DEFAULT",
    )
    # Rely on Actuator-injected XMC_XID (do not set XMC_XID here); supply only XMC_GATEWAY_URL.
    env = {"XMC_GATEWAY_URL": hd.INGESTION_GATEWAY_URL}
    xid = hs.submit_study_config(
        "hpo-m2-measured-bayesian",
        cfg,
        lambda exe, ex: xm.Job(name="trainer", executable=exe, executor=ex, env_vars=env),
        image_path=hd.TRIAL_CLUSTER_IMAGE,
        executable_name="hpo-trial",
        replicas=2,
    )
    with experiment_state_api.ExperimentStateGRpcApi(endpoint=grpc_endpoint) as ess:
        exp, wus = hs.wait_finalized(ess, xid, max_parallel=1, timeout=600.0)
        hs.assert_study_finalized(exp)
        hs.assert_all_work_units_completed(wus)
        hs.assert_distinct_trials_and_jobsets(wus, hs.list_study_jobsets(ctx, xid), 7)
        hs.assert_no_pending_redis_tick(ctx, xid)
    sql = f"SELECT xid, work_unit_id, execution_id, job_name, replica_id, metric_name, metric_value, step FROM xmc_metrics WHERE xid = {int(xid)} FORMAT JSONEachRow"
    ch_cmd = 'clickhouse-client --password "$CLICKHOUSE_PASSWORD"'
    ch_args = ("exec", "-i", "deployment/clickhouse", "--", "sh", "-c", ch_cmd)
    ch_out = hs.kubectl(ctx, *ch_args, input_text=sql).stdout
    assert_clickhouse_trial_rows(parse_clickhouse_jsonl(ch_out), xid, wus)
    study = f"{hs.VIZIER_OWNER_PARENT}/studies/study-{xid}"
    vz_args = ("exec", "deploy/vizier", "-i", "--", "python", "-", study)
    vz_out = hs.kubectl(ctx, *vz_args, input_text=hs.VIZIER_TRIALS_PROBE_SCRIPT).stdout
    assert_bayesian_vizier_trials(hs.parse_vizier_trials_json(vz_out), wus)
    winner = compute_expected_winner(wus)
    hs.kubectl(ctx, "rollout", "restart", "deployment/xmc-study-controller")
    hs.kubectl(ctx, "rollout", "status", "deployment/xmc-study-controller", "--timeout=180s")
    res, best_status = read_study_result_fresh_client(xid)
    assert_persisted_winner(res, winner, best_status)
    logger.info("Measured Bayesian study %d passed (wu=%d).", xid, winner.work_unit_id)
