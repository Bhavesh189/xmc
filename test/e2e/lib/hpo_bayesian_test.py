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
import sys
import types
import unittest
from typing import Any
from unittest.mock import MagicMock, patch

from test.e2e.lib import hpo_bayesian as hb, hpo_s1_3 as hs
from test.e2e.testdata.hpo_trial import trial_worker as tw

_NS = types.SimpleNamespace


def _wu(wid: int, tid: str, x: float, y: float, eid: int = 1) -> _NS:
    ex = _NS(execution_id=eid, name=f"experiments/7/workUnits/{wid}/executions/{eid}")
    p = {"x": x, "y": y}
    return _NS(
        name=f"experiments/7/workUnits/{wid}",
        trial_id=tid,
        parameters=p,
        current_work_unit_execution=ex,
    )


def _tr(tid: str, loss: float, gp: bool = False, step: int = 2) -> dict[str, Any]:
    ns = [hb.GP_METADATA_NAMESPACE] if gp else []
    return {
        "id": tid,
        "state": "SUCCEEDED",
        "step_count": step,
        "metrics": {"loss": loss},
        "metadata_namespaces": ns,
    }


class TestHpoBayesianValidators(unittest.TestCase):
    """Tests for pure ClickHouse, Vizier, and SDK winner validators."""

    def test_clickhouse_and_vizier_validators(self) -> None:
        wus = [_wu(1, "1", 0.3, -0.5), _wu(2, "2", 1.0, 0.5, eid=2)]
        rows = [
            {
                "xid": 7,
                "work_unit_id": int(w.name.rsplit("/", 1)[-1]),
                "execution_id": w.current_work_unit_execution.execution_id,
                "job_name": "trainer",
                "replica_id": r,
                "metric_name": "loss",
                "metric_value": v,
                "step": s,
            }
            for w in wus
            for r in ("0", "1")
            for s, v in tw.replica_step_values(w.parameters["x"], w.parameters["y"], r)
        ]
        parsed = hb.parse_clickhouse_jsonl("\n".join(json.dumps(r) for r in rows) + "\n")
        hb.assert_clickhouse_trial_rows(parsed, 7, wus)
        self.assertRaises(ValueError, hb.parse_clickhouse_jsonl, "[1]\n")
        self.assertRaises(AssertionError, hb.assert_clickhouse_trial_rows, parsed[:-1], 7, wus)
        bad = [dict(r) for r in parsed]
        bad[0]["metric_value"] = 99.0
        self.assertRaises(AssertionError, hb.assert_clickhouse_trial_rows, bad, 7, wus)

        v_wus = [_wu(1, "1", 0.3, -0.5), _wu(2, "2", 1.3, 0.5)]
        o1, o2 = tw.compute_objective(0.3, -0.5), tw.compute_objective(1.3, 0.5)
        vp = hs.parse_vizier_trials_json(json.dumps([_tr("1", o1), _tr("2", o2, gp=True)]))
        hb.assert_bayesian_vizier_trials(vp, v_wus)
        for bad_v in (
            [_tr("1", o1), _tr("2", o2)],
            [_tr("1", 9.9), _tr("2", o2, gp=True)],
            [_tr("1", o1, step=1), _tr("2", o2, gp=True)],
        ):
            self.assertRaises(AssertionError, hb.assert_bayesian_vizier_trials, bad_v, v_wus)

    def test_winner_and_fresh_sdk_client_readback(self) -> None:
        wus = [_wu(5, "5", 0.3, -0.5), _wu(2, "2", 0.3, -0.5), _wu(3, "3", 1.5, 1.5)]
        w, fn = hb.compute_expected_winner(wus), hb.assert_persisted_winner
        self.assertEqual((w.work_unit_id, w.trial_id, w.step), (2, "2", tw.FINAL_STEP))
        p = {"x": 0.3, "y": -0.5}
        best = _NS(work_unit_id=2, trial_id="2", objective_value=0.2, step=2, parameters=p)
        fn(_NS(status="BEST", best_trial=best), w, "BEST")
        self.assertRaises(AssertionError, fn, _NS(status="PENDING", best_trial=None), w, "BEST")

        api = MagicMock()
        st = _NS(BEST_TRIAL_FOUND="BEST")
        xmc = _NS(
            get_experiment=MagicMock(return_value=_NS(study_result="ok")), StudyResultStatus=st
        )
        ess = _NS(get_experiment_state_api=lambda: api)
        m1 = _NS(experiment_state_api=ess)
        mods = {
            "xm_cloud": xmc,
            "xmanager_cloud.experiment_state_server": m1,
            "xmanager_cloud.experiment_state_server.experiment_state_api": ess,
        }
        with patch.dict(sys.modules, mods):
            res, status = hb.read_study_result_fresh_client(42)
        api.close.assert_called_once_with()
        xmc.get_experiment.assert_called_once_with(42)
        self.assertEqual((res, status), ("ok", "BEST"))


if __name__ == "__main__":
    unittest.main()
