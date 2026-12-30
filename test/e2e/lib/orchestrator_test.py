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

"""Unit tests for E2EOrchestrator."""

import signal
import tempfile
import threading
import time
import unittest
from unittest.mock import MagicMock, patch

from test.e2e.lib import cancellation
from test.e2e.lib.cancellation import HarnessStoppedError
from test.e2e.lib.config import DatabaseBackend, E2EConfig
from test.e2e.lib.orchestrator import E2EOrchestrator
from test.e2e.lib.phases import Phase, PhaseError

# Upper bound for a run whose halted sibling task would otherwise block for a minute.
_HALT_BOUND_SECONDS = 10


class TestE2EOrchestrator(unittest.TestCase):
    """Tests for E2EOrchestrator."""

    def setUp(self):
        self.tmp_dir = tempfile.TemporaryDirectory()
        self.cfg = E2EConfig(
            project_id="test-proj",
            spanner_instance="test-inst",
            cluster_name="test-cluster",
            kind_bin="kind",
            workspace_root="/workspace",
            screenshots_dir="/screenshots",
            temp_dir=self.tmp_dir.name,
        )
        self.orch = E2EOrchestrator(self.cfg)
        self.controller = cancellation.StopController()
        patcher = patch.object(cancellation, "CONTROLLER", self.controller)
        patcher.start()
        self.addCleanup(patcher.stop)

    def tearDown(self):
        self.tmp_dir.cleanup()

    def _mock_components(self) -> None:
        """Replaces every orchestrator component with a MagicMock also exposed on the test."""
        self.spanner = self.orch.spanner = MagicMock()
        self.kind = self.orch.kind = MagicMock()
        self.builder = self.orch.builder = MagicMock()
        self.helm = self.orch.helm = MagicMock()
        self.hpo = self.orch.hpo = MagicMock()
        self.tester = self.orch.tester = MagicMock()
        self.builder.build_all.return_value = ["img:latest"]

    def test_managed_lifecycle_guarantees_teardown_on_exit(self):
        self.orch.spanner = MagicMock()
        self.orch.kind = MagicMock()

        with self.orch.managed_lifecycle():
            # Teardown not called yet inside block
            self.orch.spanner.teardown.assert_not_called()
            self.orch.kind.teardown.assert_not_called()

        # Teardown called on exit
        self.orch.spanner.teardown.assert_called_once()
        self.orch.kind.teardown.assert_called_once()

    def test_run_executes_all_pipeline_stages(self):
        self.orch.spanner = MagicMock()
        self.orch.kind = MagicMock()
        self.orch.builder = MagicMock()
        self.orch.helm = MagicMock()
        self.orch.tester = MagicMock()

        self.orch.builder.build_all.return_value = ["img:latest"]

        self.orch.run()

        self.orch.spanner.setup.assert_called_once()
        self.orch.kind.setup.assert_called_once()
        self.orch.builder.build_all.assert_called_once()
        self.orch.kind.load_images.assert_called_once_with(["img:latest"])
        self.orch.helm.deploy.assert_called_once()
        self.orch.tester.execute.assert_called_once()
        self.orch.helm.capture_diagnostics.assert_not_called()
        self.orch.kind.teardown.assert_called_once()
        self.orch.spanner.teardown.assert_called_once()

    def test_run_captures_cluster_diagnostics_before_teardown_when_tests_fail(self) -> None:
        self._mock_components()
        events: list[str] = []
        self.helm.capture_diagnostics.side_effect = lambda: events.append("diagnostics")
        self.kind.teardown.side_effect = lambda: events.append("teardown")
        self.tester.execute.side_effect = RuntimeError("work unit FAILED")

        with self.assertRaises(PhaseError) as ctx:
            self.orch.run()

        self.assertIs(ctx.exception.phase, Phase.TESTS)
        self.assertIn("work unit FAILED", str(ctx.exception.__cause__))
        self.assertEqual(events, ["diagnostics", "teardown"])

    def test_managed_lifecycle_preserves_cluster_when_keep_cluster_set(self):
        self.cfg.keep_cluster = True
        self.orch.spanner = MagicMock()
        self.orch.kind = MagicMock()
        with self.orch.managed_lifecycle():
            pass

        self.orch.kind.teardown.assert_not_called()
        self.orch.spanner.teardown.assert_not_called()

    def test_run_fails_fast_when_phase1_task_fails(self):
        self.orch.spanner = MagicMock()
        self.orch.kind = MagicMock()
        self.orch.builder = MagicMock()
        self.orch.kind.setup.side_effect = RuntimeError("KinD setup failed")

        with self.assertRaises(PhaseError) as ctx:
            self.orch.run()
        self.assertIs(ctx.exception.phase, Phase.KIND_CREATE)
        self.assertIn("KinD setup failed", str(ctx.exception.__cause__))
        self.orch.kind.teardown.assert_called_once()
        self.orch.spanner.teardown.assert_called_once()

    def test_run_fails_fast_when_phase2_task_fails(self):
        self.orch.spanner = MagicMock()
        self.orch.kind = MagicMock()
        self.orch.builder = MagicMock()
        self.orch.builder.build_all.return_value = ["img:latest"]
        self.orch.spanner.setup.side_effect = RuntimeError("Spanner setup failed")

        with self.assertRaises(PhaseError) as ctx:
            self.orch.run()
        self.assertIs(ctx.exception.phase, Phase.SPANNER_SETUP)
        self.assertIn("Spanner setup failed", str(ctx.exception.__cause__))
        self.orch.kind.teardown.assert_called_once()
        self.orch.spanner.teardown.assert_called_once()

    def test_run_halts_running_sibling_task_when_phase_task_fails(self):
        self._mock_components()
        build_started = threading.Event()

        def _build_until_halted():
            build_started.set()
            cancellation.CONTROLLER.wait(60)

        def _fail_kind_setup():
            build_started.wait(_HALT_BOUND_SECONDS)
            raise RuntimeError("KinD setup failed")

        self.builder.build_all.side_effect = _build_until_halted
        self.kind.setup.side_effect = _fail_kind_setup
        start = time.monotonic()

        with self.assertRaises(PhaseError) as ctx:
            self.orch.run()

        self.assertLess(time.monotonic() - start, _HALT_BOUND_SECONDS)
        self.assertIs(ctx.exception.phase, Phase.KIND_CREATE)
        self.assertFalse(self.orch.images_built)
        self.kind.teardown.assert_called_once()

    def test_run_tags_helm_failure_after_images_were_built(self):
        self._mock_components()
        self.helm.deploy.side_effect = RuntimeError("rollout timed out")

        with self.assertRaises(PhaseError) as ctx:
            self.orch.run()

        self.assertIs(ctx.exception.phase, Phase.HELM_DEPLOY)
        self.assertTrue(self.orch.images_built)
        self.tester.execute.assert_not_called()

    def test_run_tears_down_and_propagates_harness_stop(self):
        self._mock_components()
        self.tester.execute.side_effect = HarnessStoppedError()

        with self.assertRaises(HarnessStoppedError):
            self.orch.run()

        self.kind.teardown.assert_called_once()
        self.spanner.teardown.assert_called_once()

    def test_managed_lifecycle_reports_stop_signal_before_teardown(self):
        self._mock_components()
        self.controller.request_stop(signal.SIGINT)

        with self.assertLogs("xmc_e2e_runner", level="WARNING") as logs:
            with self.orch.managed_lifecycle():
                pass

        self.assertEqual(logs.output, ["WARNING:xmc_e2e_runner:Stopped by signal 2; tearing down."])
        self.kind.teardown.assert_called_once()

    def test_run_postgres_skips_spanner_and_waits_for_postgres(self):
        self.cfg.db_backend = DatabaseBackend.POSTGRES
        self._mock_components()

        self.orch.run()

        self.spanner.setup.assert_not_called()
        self.spanner.teardown.assert_not_called()
        self.kind.setup.assert_called_once()
        self.kind.wait_for_postgres.assert_called_once()
        self.kind.load_images.assert_called_once_with(["img:latest"])
        self.helm.deploy.assert_called_once()
        self.tester.execute.assert_called_once()
        self.kind.teardown.assert_called_once()

    def test_run_postgres_tags_wait_failure_as_postgres_setup(self):
        self.cfg.db_backend = DatabaseBackend.POSTGRES
        self._mock_components()
        self.kind.wait_for_postgres.side_effect = RuntimeError("postgres not ready")

        with self.assertRaises(PhaseError) as ctx:
            self.orch.run()

        self.assertIs(ctx.exception.phase, Phase.POSTGRES_SETUP)
        self.assertIn("postgres not ready", str(ctx.exception.__cause__))
        self.kind.teardown.assert_called_once()
        self.spanner.teardown.assert_not_called()

    def _hpo_orch(self, *, allow_preview: bool) -> E2EOrchestrator:
        cfg = E2EConfig(
            "p",
            "i",
            "c",
            "kind",
            "/workspace",
            "/s",
            temp_dir=self.tmp_dir.name,
            db_backend=DatabaseBackend.POSTGRES,
            hpo=True,
            allow_preview_profile=allow_preview,
        )
        return E2EOrchestrator(cfg)

    def test_hpo_mode_deploy_failure_and_preview_guard(self) -> None:
        orch = self._hpo_orch(allow_preview=True)
        self.assertTrue(orch.builder.include_hpo)
        orch.kind, orch.builder, orch.helm, orch.hpo, orch.tester = (MagicMock() for _ in range(5))
        orch.builder.build_all.return_value = ["study_controller_image:latest", "xmc-vizier:0.1.24"]
        with self.assertLogs("xmc_e2e_runner", level="WARNING"):
            orch.run()
        orch.helm.deploy.assert_called_once()
        orch.hpo.deploy.assert_called_once()
        orch.tester.execute.assert_called_once()

        failing = self._hpo_orch(allow_preview=True)
        failing.kind, failing.builder, failing.helm, failing.hpo, failing.tester = (
            MagicMock() for _ in range(5)
        )
        failing.builder.build_all.return_value = ["img:latest"]
        failing.hpo.deploy.side_effect = RuntimeError("vizier rollout failed")
        with (
            self.assertRaises(PhaseError) as ctx,
            self.assertLogs("xmc_e2e_runner", level="WARNING"),
        ):
            failing.run()
        self.assertIs(ctx.exception.phase, Phase.HPO_DEPLOY)
        failing.helm.capture_diagnostics.assert_called_once()
        failing.tester.execute.assert_not_called()

        blocked = self._hpo_orch(allow_preview=False)
        blocked.kind, blocked.builder, blocked.helm, blocked.hpo = (MagicMock() for _ in range(4))
        with self.assertRaisesRegex(ValueError, "--allow-preview-profile"):
            blocked.run()
        blocked.kind.setup.assert_not_called()
        blocked.builder.build_all.assert_not_called()
        blocked.helm.deploy.assert_not_called()
        blocked.hpo.deploy.assert_not_called()

    def test_hpo_bayesian_mode_enables_bayesian_builder_and_hpo_deploy(self) -> None:
        cfg = E2EConfig(
            "p",
            "i",
            "c",
            "kind",
            "/workspace",
            "/s",
            temp_dir=self.tmp_dir.name,
            db_backend=DatabaseBackend.POSTGRES,
            hpo_bayesian=True,
            allow_preview_profile=True,
        )
        orch = E2EOrchestrator(cfg)
        self.assertTrue(orch.builder.include_hpo)
        self.assertTrue(orch.builder.include_hpo_bayesian)
        orch.kind, orch.builder, orch.helm, orch.hpo, orch.tester = (MagicMock() for _ in range(5))
        orch.builder.build_all.return_value = ["ingestion_gateway_image:latest"]
        with self.assertLogs("xmc_e2e_runner", level="WARNING"):
            orch.run()
        orch.hpo.deploy.assert_called_once_with()
        orch.tester.execute.assert_called_once_with()


if __name__ == "__main__":
    unittest.main()
