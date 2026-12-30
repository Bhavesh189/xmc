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

"""Unit tests for the M2 / HPO-11 measured Bayesian HPO KinD E2E scenario."""

from __future__ import annotations

import json
import subprocess
import sys
import types
import unittest
from typing import Any
from unittest.mock import MagicMock, patch

from test.e2e.lib import hpo_bayesian as hb
from test.e2e.testdata.hpo_trial.trial_worker import (
    FINAL_STEP,
    OBJECTIVE_METRIC_NAME,
    compute_objective,
    replica_step_values,
)


def _fake_wu(wid: int, trial_id: str, x: float, y: float, eid: int = 1) -> types.SimpleNamespace:
    ns = types.SimpleNamespace
    return ns(
        name=f"experiments/7/workUnits/{wid}",
        trial_id=trial_id,
        parameters={"x": x, "y": y},
        current_work_unit_execution=ns(
            execution_id=eid,
            name=f"experiments/7/workUnits/{wid}/executions/{eid}",
            status=ns(state=10),
        ),
    )


def _rows_for_wus(
    xid: int, wus: list[Any], job: str = hb.BAYESIAN_JOB_NAME
) -> list[dict[str, Any]]:
    rows: list[dict[str, Any]] = []
    for wu in wus:
        wid = int(wu.name.rsplit("/", 1)[-1])
        x_val, y_val = float(wu.parameters["x"]), float(wu.parameters["y"])
        for rep in hb.BAYESIAN_EXPECTED_REPLICAS:
            for step, val in replica_step_values(x_val, y_val, rep):
                rows.append(
                    {
                        "xid": xid,
                        "work_unit_id": wid,
                        "execution_id": wu.current_work_unit_execution.execution_id,
                        "job_name": job,
                        "replica_id": rep,
                        "metric_name": OBJECTIVE_METRIC_NAME,
                        "metric_value": val,
                        "step": step,
                    }
                )
    return rows


class TestHpoBayesianValidators(unittest.TestCase):
    """Tests for pure ClickHouse, Vizier, and SDK winner validators."""

    def test_parse_clickhouse_and_assert_trial_rows(self) -> None:
        wus = [_fake_wu(1, "1", 0.3, -0.5), _fake_wu(2, "2", 1.0, 0.5, eid=2)]
        rows = _rows_for_wus(7, wus)
        raw = "\n".join(json.dumps(r) for r in rows) + "\n\n"
        parsed = hb.parse_clickhouse_jsonl(raw)
        self.assertEqual(len(parsed), len(rows))
        hb.assert_clickhouse_trial_rows(parsed, 7, wus)

        with self.assertRaises(ValueError):
            hb.parse_clickhouse_jsonl("[1, 2]\n")
        with self.assertRaisesRegex(AssertionError, "Missing ClickHouse row"):
            hb.assert_clickhouse_trial_rows(parsed[:-1], 7, wus)
        bad = [dict(r) for r in parsed]
        bad[0]["metric_value"] = 99.0
        with self.assertRaisesRegex(AssertionError, "value=99.0"):
            hb.assert_clickhouse_trial_rows(bad, 7, wus)

    def test_parse_and_assert_bayesian_vizier_trials(self) -> None:
        wus = [_fake_wu(1, "1", 0.3, -0.5), _fake_wu(2, "2", 1.3, 0.5)]
        trials = [
            {
                "id": "1",
                "state": "SUCCEEDED",
                "step_count": FINAL_STEP,
                "metrics": {"loss": compute_objective(0.3, -0.5)},
                "metadata_namespaces": [],
            },
            {
                "id": "2",
                "state": "SUCCEEDED",
                "step_count": FINAL_STEP,
                "metrics": {"loss": compute_objective(1.3, 0.5)},
                "metadata_namespaces": [hb.GP_METADATA_NAMESPACE],
            },
        ]
        parsed = hb.parse_vizier_trials_with_metadata_json(json.dumps(trials))
        hb.assert_bayesian_vizier_trials(parsed, wus)

        no_gp: list[dict[str, Any]] = [dict(t, metadata_namespaces=[]) for t in parsed]
        with self.assertRaisesRegex(AssertionError, "GP metadata namespace"):
            hb.assert_bayesian_vizier_trials(no_gp, wus)

        wrong_val = [dict(parsed[0], metrics={"loss": 9.9}), parsed[1]]
        with self.assertRaisesRegex(AssertionError, "final loss="):
            hb.assert_bayesian_vizier_trials(wrong_val, wus)

        wrong_step = [dict(parsed[0], step_count=1), parsed[1]]
        with self.assertRaisesRegex(AssertionError, "step_count=1"):
            hb.assert_bayesian_vizier_trials(wrong_step, wus)

    def test_expected_winner_tiebreak_and_assert_persisted_winner(self) -> None:
        # Both (0.3, -0.5) and (0.3, -0.5) tie; lowest work_unit_id (2) must win.
        wus = [_fake_wu(5, "5", 0.3, -0.5), _fake_wu(2, "2", 0.3, -0.5), _fake_wu(3, "3", 1.5, 1.5)]
        winner = hb.compute_expected_winner(wus)
        self.assertEqual((winner.work_unit_id, winner.trial_id, winner.step), (2, "2", FINAL_STEP))

        best_status = "BEST_TRIAL_FOUND"
        ok_res = types.SimpleNamespace(
            status=best_status,
            best_trial=types.SimpleNamespace(
                work_unit_id=2,
                trial_id="2",
                objective_value=compute_objective(0.3, -0.5),
                step=FINAL_STEP,
                parameters={"x": 0.3, "y": -0.5},
            ),
        )
        hb.assert_persisted_winner(ok_res, winner, best_status)

        bad_res = types.SimpleNamespace(status="PENDING", best_trial=None)
        with self.assertRaisesRegex(AssertionError, "study_result status"):
            hb.assert_persisted_winner(bad_res, winner, best_status)

    def test_restart_and_fresh_sdk_client_readback(self) -> None:
        ok = subprocess.CompletedProcess(["kubectl"], 0, "", "")
        with patch.object(hb, "_kubectl", return_value=ok) as mock_k:
            hb.restart_study_controller("kind-c")
        self.assertEqual(mock_k.call_count, 2)
        self.assertEqual(
            mock_k.call_args_list[0].args,
            ("kind-c", "rollout", "restart", "deployment/xmc-study-controller"),
        )

        cached_api = MagicMock()
        exp = types.SimpleNamespace(study_result="sentinel-result")
        fake_xm_cloud = types.SimpleNamespace(
            get_experiment=MagicMock(return_value=exp),
            StudyResultStatus=types.SimpleNamespace(BEST_TRIAL_FOUND="BEST"),
        )
        fake_ess_api = types.SimpleNamespace(get_experiment_state_api=lambda: cached_api)
        mods = {
            "xm_cloud": fake_xm_cloud,
            "xmanager_cloud.experiment_state_server": types.SimpleNamespace(
                experiment_state_api=fake_ess_api
            ),
            "xmanager_cloud.experiment_state_server.experiment_state_api": fake_ess_api,
        }
        with patch.dict(sys.modules, mods):
            res, status = hb.read_study_result_fresh_client(42)
        cached_api.close.assert_called_once_with()
        fake_xm_cloud.get_experiment.assert_called_once_with(42)
        self.assertEqual((res, status), ("sentinel-result", "BEST"))


if __name__ == "__main__":
    unittest.main()
