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

"""Unit tests for the measured HPO KinD E2E trial worker."""

from __future__ import annotations

import sys
import types
import unittest
from unittest.mock import MagicMock, patch

import trial_worker as tw


class TestTrialWorker(unittest.TestCase):
    """Tests for deterministic objective computation and ``xmc`` SDK invocation."""

    def test_objective_and_replica_step_averaging(self) -> None:
        obj = tw.compute_objective(0.3, -0.5)
        self.assertAlmostEqual(obj, 0.2, places=6)
        r0 = dict(tw.replica_step_values(1.3, 0.5, "0"))
        r1 = dict(tw.replica_step_values(1.3, 0.5, "1"))
        expected = tw.compute_objective(1.3, 0.5)
        self.assertAlmostEqual((r0[tw.FINAL_STEP] + r1[tw.FINAL_STEP]) / 2.0, expected, places=6)
        self.assertGreater(r0[tw.INTERMEDIATE_STEP], r0[tw.FINAL_STEP])
        self.assertEqual(dict(tw.replica_step_values(1.3, 0.5, "2"))[tw.FINAL_STEP], expected)

    def test_run_trial_logs_with_log_all_replicas_and_shuts_down(self) -> None:
        fake_client = types.SimpleNamespace(
            disabled=False,
            is_silenced=False,
            replica_id="1",
            xid="7",
            work_unit_id="1",
            execution_id="1",
        )
        fake_xmc = types.SimpleNamespace(
            Client=MagicMock(return_value=fake_client),
            init=MagicMock(),
            log_metric=MagicMock(),
            shutdown=MagicMock(),
        )
        with patch.dict(sys.modules, {"xmc": fake_xmc}):
            self.assertEqual(tw.main(["--x=0.3", "--y=-0.5"]), 0)

        fake_xmc.Client.assert_called_once_with(log_all_replicas=True)
        fake_xmc.init.assert_called_once_with(log_all_replicas=True)
        self.assertEqual(
            [c.args + (c.kwargs.get("step"),) for c in fake_xmc.log_metric.call_args_list],
            [("loss", 1.2, 1), ("loss", 0.25, 2)],
        )
        fake_xmc.shutdown.assert_called_once_with()

    def test_run_trial_raises_when_sdk_silenced_or_disabled(self) -> None:
        silenced = types.SimpleNamespace(
            disabled=True,
            is_silenced=True,
            replica_id="0",
            xid="",
            work_unit_id="",
            execution_id="",
        )
        fake_xmc = types.SimpleNamespace(Client=MagicMock(return_value=silenced))
        with patch.dict(sys.modules, {"xmc": fake_xmc}):
            with self.assertRaisesRegex(RuntimeError, "silenced or disabled"):
                tw.run_trial(0.0, 0.0)


if __name__ == "__main__":
    unittest.main()
