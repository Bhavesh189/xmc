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

"""Unit tests for HelmDeployer."""

import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import call, patch

from test.e2e.lib.config import DatabaseBackend, E2EConfig, PostgresE2EConfig
from test.e2e.lib.helm_deployer import (
    HelmDeployer,
    copy_helm_chart,
    make_tree_writable,
    patch_image_pull_policy,
    restart_gateway_proxy,
    run_helm_upgrade,
    wait_for_deployment_rollouts,
)


class TestHelmDeployer(unittest.TestCase):
    """Tests for HelmDeployer."""

    def setUp(self):
        self.tmp_dir = tempfile.TemporaryDirectory()
        self.screenshots_dir = os.path.join(self.tmp_dir.name, "screenshots")
        self.cfg = E2EConfig(
            project_id="test-proj",
            spanner_instance="test-inst",
            cluster_name="test-cluster",
            kind_bin="kind",
            workspace_root="/workspace",
            screenshots_dir=self.screenshots_dir,
            ess_db="e2e-ess-1234-abc",
            xid_db="e2e-xid-1234-abc",
            temp_dir=self.tmp_dir.name,
        )
        self.deployer = HelmDeployer(self.cfg)

    def tearDown(self):
        self.tmp_dir.cleanup()

    def test_patch_image_pull_policy(self):
        # Create a mock template in helm_dir
        os.makedirs(os.path.join(self.deployer.helm_dir, "templates"), exist_ok=True)
        sample_yaml = os.path.join(self.deployer.helm_dir, "templates", "deploy.yaml")
        with open(sample_yaml, "w", encoding="utf-8") as f:
            f.write(
                "spec:\n"
                "  containers:\n"
                "    - imagePullPolicy: Always\n"
                '    - imagePullPolicy: "Always"\n'
            )

        self.deployer._patch_image_pull_policy()

        with open(sample_yaml, encoding="utf-8") as f:
            content = f.read()
        self.assertEqual(
            content,
            "spec:\n"
            "  containers:\n"
            "    - imagePullPolicy: IfNotPresent\n"
            "    - imagePullPolicy: IfNotPresent\n",
        )

    def test_generate_values_file(self) -> None:
        self.deployer._generate_values_file()

        self.assertTrue(os.path.isfile(self.deployer.values_file))
        with open(self.deployer.values_file, encoding="utf-8") as f:
            values = f.read()

        self.assertIn('projectId: "test-proj"', values)
        self.assertIn("e2e-ess-1234-abc", values)
        self.assertIn("e2e-xid-1234-abc", values)
        self.assertIn('jwksUrl: "http://dex.dex.svc.cluster.local:5556/dex/keys"', values)
        self.assertIn('issuerUrl: "http://localhost:5556/dex"', values)
        self.assertIn('allowedEmails: "admin@xmc.local,viewer@xmc.local"', values)
        self.assertIn('username: "admin@xmc.local"', values)
        self.assertIn('password: "password123"', values)
        self.assertIn('xmc_bridge_custom_image: "xmc_bridge_image:latest"', values)
        self.assertIn('health_service_custom_image: "health_service_image:latest"', values)
        self.assertIn('dashboard_service_custom_image: "dashboard_service_image:latest"', values)
        self.assertIn('rod_custom_image: "rod_data_provider_image:latest"', values)
        self.assertIn('hpo_custom_image: "study_controller_image:latest"', values)
        self.assertIn('postgres_migrator_custom_image: "postgres_migrator_image:latest"', values)
        self.assertIn('componentsDeployment:\n  probeInterval: "2s"', values)
        self.assertIn('defaultImagePullPolicy: "IfNotPresent"', values)
        self.assertIn("healthServiceDeployment:\n  enabled: true", values)
        self.assertIn("dashboardServiceDeployment:\n  enabled: true", values)
        self.assertIn("rodDeployment:\n  enabled: true", values)
        self.assertIn("logMonitorDeployment:\n  enabled: false", values)
        self.assertIn("gateway:\n  enabled: false\n  gke:\n    enabled: false", values)
        self.assertIn("vpa:\n  enabled: false", values)
        self.assertIn('certs:\n  validator:\n    existingSecret: "validation-secret"', values)
        self.assertIn(
            "queues:\n"
            "  cpu:\n"
            "    limits:\n"
            "      defaultRequest:\n"
            '        cpu: "50m"\n'
            '        memory: "64Mi"',
            values,
        )
        self.assertNotIn("metrics:\n  clickhouse:", values)
        self.assertNotIn("clickhouse-secret", values)

    def test_generate_values_file_uses_existing_clickhouse_secret_for_hpo_modes(self) -> None:
        for mode_name, hpo, hpo_chart in (
            ("hpo", True, False),
            ("hpo_chart", False, True),
        ):
            with self.subTest(mode=mode_name):
                hpo_cfg = E2EConfig(
                    project_id="test-proj",
                    spanner_instance="test-inst",
                    cluster_name="test-cluster",
                    kind_bin="kind",
                    workspace_root="/workspace",
                    screenshots_dir=self.screenshots_dir,
                    temp_dir=self.tmp_dir.name,
                    hpo=hpo,
                    hpo_chart=hpo_chart,
                )
                hpo_deployer = HelmDeployer(hpo_cfg)
                hpo_deployer._generate_values_file()

                with open(hpo_deployer.values_file, encoding="utf-8") as f:
                    values = f.read()

                self.assertIn("dashboardServiceDeployment:\n  enabled: true", values)
                self.assertIn(
                    'dashboard_service_custom_image: "dashboard_service_image:latest"', values
                )
                self.assertIn("gateway:\n  enabled: false\n  gke:\n    enabled: false", values)
                self.assertIn(
                    'metrics:\n  clickhouse:\n    existingSecret: "clickhouse-secret"\n',
                    values,
                )
                self.assertNotIn("metrics:\n  clickhouse:\n    password:", values)

    def test_generate_values_file_for_postgres(self) -> None:
        pg_cfg = E2EConfig(
            project_id="test-proj",
            spanner_instance="test-inst",
            cluster_name="test-cluster",
            kind_bin="kind",
            workspace_root="/workspace",
            screenshots_dir=self.screenshots_dir,
            db_backend=DatabaseBackend.POSTGRES,
            postgres=PostgresE2EConfig(
                host="pg.custom.svc",
                port=5433,
                user="custom_user",
                password="custom_password",
                ess_database="custom_ess",
                xid_database="custom_xid",
                ssl_mode="require",
            ),
            temp_dir=self.tmp_dir.name,
        )
        pg_deployer = HelmDeployer(pg_cfg)
        pg_deployer._generate_values_file()

        with open(pg_deployer.values_file, encoding="utf-8") as f:
            values = f.read()

        self.assertIn('backend: "postgres"', values)
        self.assertNotIn("experimentalPostgres", values)
        self.assertIn('host: "pg.custom.svc"', values)
        self.assertIn("port: 5433", values)
        self.assertIn('user: "custom_user"', values)
        self.assertIn('password: "custom_password"', values)
        self.assertIn('essDatabase: "custom_ess"', values)
        self.assertIn('xidDatabase: "custom_xid"', values)
        self.assertIn('sslMode: "require"', values)
        self.assertIn("runMigrations: true", values)
        self.assertNotIn("spannerDatabaseName", values)

    @patch("test.e2e.lib.helm_deployer.run_cmd")
    def test_wait_for_rollouts_waits_for_postgres_migrations_job(self, mock_run) -> None:
        self.cfg.db_backend = DatabaseBackend.POSTGRES
        self.deployer._wait_for_rollouts()

        expected_wait = [
            "kubectl",
            "--context",
            "kind-test-cluster",
            "wait",
            "--for=condition=complete",
            "job",
            "-l",
            "app=postgres-migrations",
            "-n",
            "xmc",
            "--timeout=180s",
        ]
        self.assertEqual(mock_run.call_args_list[0].args[0], expected_wait)

    @patch("test.e2e.lib.helm_deployer.run_cmd")
    def test_wait_for_rollouts_success(self, mock_run) -> None:
        self.deployer._wait_for_rollouts()

        context = f"kind-{self.cfg.cluster_name}"
        mock_run.assert_any_call(
            [
                "kubectl",
                "--context",
                context,
                "rollout",
                "status",
                "deployment/dex",
                "-n",
                "dex",
                "--timeout=180s",
            ]
        )
        for deploy_name in (
            "xid-service-deployment",
            "experiment-state-server-deployment",
            "health-service-deployment",
            "dashboard-service-deployment",
            "rod-data-provider-deployment",
            "actuator-deployment",
            "reconciler-deployment",
            "xmc-bridge-deployment",
            "ui-deployment",
            "gateway-proxy",
        ):
            mock_run.assert_any_call(
                [
                    "kubectl",
                    "--context",
                    context,
                    "rollout",
                    "status",
                    f"deployment/{deploy_name}",
                    "-n",
                    "xmc",
                    "--timeout=180s",
                ]
            )

    @patch("test.e2e.lib.helm_deployer.run_cmd")
    def test_wait_for_rollouts_failure_captures_diagnostics(self, mock_run):
        def _side_effect(cmd, *args, **kwargs):
            if "rollout" in cmd:
                raise RuntimeError("Rollout timed out")
            return unittest.mock.MagicMock(stdout="mock-pod-1", stderr="")

        mock_run.side_effect = _side_effect

        with self.assertRaises(RuntimeError):
            self.deployer._wait_for_rollouts()

        diag_file = os.path.join(self.cfg.screenshots_dir, "k8s_diagnostics.log")
        self.assertTrue(os.path.isfile(diag_file))
        with open(diag_file, encoding="utf-8") as f:
            diagnostics = f.read()
        for ns in ("xmc", "dex", "jobset-system", "kueue-system", "cpu-queue", "preemption-queue"):
            self.assertIn(f"=== PODS (ns: {ns}) ===", diagnostics)
            self.assertIn(f"=== EVENTS (ns: {ns}) ===", diagnostics)
        self.assertIn("=== JOBS (ns: xmc) ===", diagnostics)
        self.assertIn("--- Logs for pod: mock-pod-1 ---", diagnostics)

    @patch("test.e2e.lib.helm_deployer.run_cmd")
    def test_capture_diagnostics_logs_and_swallows_kubectl_failures(
        self, mock_run: unittest.mock.MagicMock
    ) -> None:
        """A missing or hung kubectl is logged instead of escaping the failure handler."""
        for error in (
            FileNotFoundError("kubectl"),
            subprocess.TimeoutExpired(cmd="kubectl", timeout=900),
        ):
            with self.subTest(error=type(error).__name__):
                mock_run.side_effect = error

                with self.assertLogs(level="WARNING") as logs:
                    self.deployer.capture_diagnostics()

                self.assertIn(
                    "WARNING:xmc_e2e_runner:Failed to capture cluster diagnostics", logs.output[-1]
                )

    def test_prepare_helm_chart_keeps_value_gated_templates_and_prunes_secretproviderclass(
        self,
    ) -> None:
        src_helm = os.path.join(self.cfg.temp_dir, "workspace_helm")
        for subdir in (
            "certs",
            "log-monitor",
            "health-service",
            "dashboard-service",
            "rod",
            "kueue-dev",
            "wpc",
            "ess",
            "actuator",
            "reconciler",
        ):
            os.makedirs(os.path.join(src_helm, "templates", subdir), exist_ok=True)
        preserved_rel_paths = (
            os.path.join("certs", "validator-cert.yaml"),
            os.path.join("log-monitor", "deployment.yaml"),
            os.path.join("health-service", "deployment.yaml"),
            os.path.join("dashboard-service", "deployment.yaml"),
            os.path.join("rod", "deployment.yaml"),
            os.path.join("kueue-dev", "cpu-queue.yaml"),
            os.path.join("wpc", "exp_medium_wu_medium.yaml"),
            os.path.join("ess", "gateway.yaml"),
            os.path.join("ess", "deployment.yaml"),
            os.path.join("ess", "hpa.yaml"),
            os.path.join("actuator", "vpa.yaml"),
            os.path.join("reconciler", "vpa.yaml"),
        )
        for rel_path in preserved_rel_paths:
            with open(os.path.join(src_helm, "templates", rel_path), "w", encoding="utf-8") as f:
                f.write("kind: Stub\n")
        with open(
            os.path.join(src_helm, "templates", "ess", "secretproviderclass.yaml"),
            "w",
            encoding="utf-8",
        ) as f:
            f.write("kind: SecretProviderClass\n")

        self.deployer.cfg = E2EConfig(
            project_id="test-proj",
            spanner_instance="test-inst",
            cluster_name="test-cluster",
            kind_bin="kind",
            workspace_root=self.cfg.temp_dir,
            screenshots_dir=self.cfg.screenshots_dir,
            temp_dir=self.cfg.temp_dir,
        )
        os.makedirs(os.path.join(self.cfg.temp_dir, "deploy"), exist_ok=True)
        os.rename(src_helm, os.path.join(self.cfg.temp_dir, "deploy", "helm"))

        self.deployer._prepare_helm_chart()

        for rel_path in preserved_rel_paths:
            self.assertTrue(
                os.path.isfile(os.path.join(self.deployer.helm_dir, "templates", rel_path)),
                f"Expected template {rel_path} to remain in chart for value gating",
            )
        self.assertFalse(
            os.path.exists(
                os.path.join(self.deployer.helm_dir, "templates", "ess", "secretproviderclass.yaml")
            )
        )

    @patch("test.e2e.lib.helm_deployer.ControllerInstaller")
    def test_install_controllers_installs_all_releases(
        self, mock_installer_cls: unittest.mock.MagicMock
    ) -> None:
        self.deployer._install_controllers()

        mock_installer_cls.assert_called_once_with(self.cfg)
        mock_installer_cls.return_value.install_all.assert_called_once_with()

    @patch.object(HelmDeployer, "capture_diagnostics")
    @patch("test.e2e.lib.helm_deployer.ControllerInstaller")
    def test_install_controllers_failure_captures_diagnostics(
        self, mock_installer_cls: unittest.mock.MagicMock, mock_capture: unittest.mock.MagicMock
    ) -> None:
        mock_installer_cls.return_value.install_all.side_effect = RuntimeError("webhook down")

        with self.assertRaisesRegex(RuntimeError, "webhook down"):
            self.deployer._install_controllers()

        mock_capture.assert_called_once_with()

    @patch("test.e2e.lib.helm_deployer.run_cmd")
    @patch("test.e2e.lib.helm_deployer.ControllerInstaller")
    def test_install_controllers_failure_is_not_masked_by_failing_diagnostics(
        self, mock_installer_cls: unittest.mock.MagicMock, _mock_run: unittest.mock.MagicMock
    ) -> None:
        """A diagnostics failure is logged while the original install error propagates."""
        mock_installer_cls.return_value.install_all.side_effect = RuntimeError("webhook down")
        # A regular file in place of the diagnostics directory makes writing the log fail.
        with open(self.screenshots_dir, "w", encoding="utf-8"):
            pass

        with (
            self.assertLogs(level="WARNING") as logs,
            self.assertRaisesRegex(RuntimeError, "webhook down"),
        ):
            self.deployer._install_controllers()

        self.assertIn(
            "WARNING:xmc_e2e_runner:Failed to capture cluster diagnostics", logs.output[-1]
        )

    @patch("test.e2e.lib.helm_deployer.run_cmd")
    def test_apply_preemption_queue_applies_workspace_manifest(
        self, mock_run: unittest.mock.MagicMock
    ) -> None:
        self.deployer._apply_preemption_queue()

        mock_run.assert_called_once_with(
            [
                "kubectl",
                "--context",
                "kind-test-cluster",
                "apply",
                "-f",
                "/workspace/test/e2e/manifests/preemption_queue.yaml",
            ]
        )

    @patch.object(HelmDeployer, "capture_diagnostics")
    @patch("test.e2e.lib.helm_deployer.run_cmd")
    def test_apply_preemption_queue_failure_captures_diagnostics(
        self, mock_run: unittest.mock.MagicMock, mock_capture: unittest.mock.MagicMock
    ) -> None:
        mock_run.side_effect = RuntimeError("admission webhook denied the request")

        with self.assertRaisesRegex(RuntimeError, "admission webhook denied the request"):
            self.deployer._apply_preemption_queue()

        mock_capture.assert_called_once_with()

    @patch.object(HelmDeployer, "_prepare_helm_chart")
    @patch.object(HelmDeployer, "_patch_image_pull_policy")
    @patch.object(HelmDeployer, "_generate_values_file")
    @patch.object(HelmDeployer, "_install_controllers")
    @patch.object(HelmDeployer, "_apply_preemption_queue")
    @patch.object(HelmDeployer, "_wait_for_rollouts")
    @patch("test.e2e.lib.helm_deployer.run_cmd")
    def test_deploy_orchestrates_release(
        self,
        mock_run,
        mock_wait,
        mock_apply_queue,
        mock_install_controllers,
        mock_gen_vals,
        mock_patch,
        mock_prep,
    ):
        self.deployer.deploy()

        mock_prep.assert_called_once()
        mock_patch.assert_called_once()
        mock_gen_vals.assert_called_once()
        mock_install_controllers.assert_called_once()
        mock_apply_queue.assert_called_once_with()
        mock_wait.assert_called_once()

        mock_run.assert_any_call(
            [
                "helm",
                "upgrade",
                "--install",
                "xmc",
                self.deployer.helm_dir,
                "--kube-context",
                "kind-test-cluster",
                "-n",
                "xmc",
                "-f",
                self.deployer.values_file,
            ]
        )


class TestHelmDeployerFunctions(unittest.TestCase):
    """Tests for shared module-level Helm preparation and deployment functions."""

    def setUp(self) -> None:
        self.tmp_dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp_dir.cleanup)
        self.root = Path(self.tmp_dir.name)

    def test_copy_helm_chart_replaces_existing_and_makes_writable(self) -> None:
        src = self.root / "src_chart"
        (src / "templates").mkdir(parents=True)
        (src / "Chart.yaml").write_text("name: xmc\n", encoding="utf-8")
        script = src / "hook.sh"
        script.write_text("#!/bin/sh\n", encoding="utf-8")
        script.chmod(0o555)
        dst = self.root / "dst_chart"
        dst.mkdir()
        (dst / "stale.yaml").write_text("stale: true\n", encoding="utf-8")

        result = copy_helm_chart(src, dst)

        self.assertEqual(result, dst)
        self.assertTrue((dst / "Chart.yaml").is_file())
        self.assertFalse((dst / "stale.yaml").exists())
        copied_mode = (dst / "hook.sh").stat().st_mode
        self.assertTrue(copied_mode & 0o200, "Copied script should be owner-writable")
        self.assertTrue(copied_mode & 0o100, "Copied script should preserve executable bit")
        make_tree_writable(self.root / "missing_dir")

    def test_copy_helm_chart_missing_source_raises(self) -> None:
        with self.assertRaises(FileNotFoundError):
            copy_helm_chart(self.root / "missing", self.root / "dst")

    def test_patch_image_pull_policy_covers_yaml_yml_tpl_and_skips_corrupt(self) -> None:
        chart = self.root / "chart"
        (chart / "templates").mkdir(parents=True)
        yaml_file = chart / "templates" / "a.yaml"
        yml_file = chart / "templates" / "b.yml"
        tpl_file = chart / "templates" / "_c.tpl"
        txt_file = chart / "templates" / "notes.txt"
        corrupt = chart / "templates" / "corrupt.yaml"

        yaml_file.write_text("imagePullPolicy: Always\n", encoding="utf-8")
        yml_file.write_text("imagePullPolicy: 'Always'\n", encoding="utf-8")
        tpl_file.write_text('imagePullPolicy: "Always"\n', encoding="utf-8")
        txt_file.write_text("imagePullPolicy: Always\n", encoding="utf-8")
        corrupt.write_bytes(b"\x80\xff\xfe")

        count = patch_image_pull_policy(chart)

        self.assertEqual(count, 3)
        for patched in (yaml_file, yml_file, tpl_file):
            self.assertEqual(patched.read_text(encoding="utf-8"), "imagePullPolicy: IfNotPresent\n")
        self.assertEqual(txt_file.read_text(encoding="utf-8"), "imagePullPolicy: Always\n")

    @patch("test.e2e.lib.helm_deployer.run_cmd")
    def test_run_helm_upgrade_with_create_namespace_and_values(
        self, mock_run: unittest.mock.MagicMock
    ) -> None:
        run_helm_upgrade(
            "xmc",
            Path("/tmp/chart"),
            context="kind-dev",
            namespace="custom-ns",
            values_files=(Path("/tmp/values-local.yaml"), Path("/tmp/values.yaml")),
            create_namespace=True,
        )

        mock_run.assert_called_once_with(
            [
                "helm",
                "upgrade",
                "--install",
                "xmc",
                "/tmp/chart",
                "--kube-context",
                "kind-dev",
                "--create-namespace",
                "-n",
                "custom-ns",
                "-f",
                "/tmp/values-local.yaml",
                "-f",
                "/tmp/values.yaml",
            ]
        )

    @patch("test.e2e.lib.helm_deployer.run_cmd")
    def test_wait_for_deployment_rollouts_checks_each_deployment(
        self, mock_run: unittest.mock.MagicMock
    ) -> None:
        wait_for_deployment_rollouts("kind-dev", "xmc", ("a", "b"), timeout_seconds=90)

        self.assertEqual(
            mock_run.call_args_list,
            [
                call(
                    [
                        "kubectl",
                        "--context",
                        "kind-dev",
                        "rollout",
                        "status",
                        "deployment/a",
                        "-n",
                        "xmc",
                        "--timeout=90s",
                    ]
                ),
                call(
                    [
                        "kubectl",
                        "--context",
                        "kind-dev",
                        "rollout",
                        "status",
                        "deployment/b",
                        "-n",
                        "xmc",
                        "--timeout=90s",
                    ]
                ),
            ],
        )

    @patch("test.e2e.lib.helm_deployer.run_cmd")
    def test_restart_gateway_proxy_with_and_without_wait(
        self, mock_run: unittest.mock.MagicMock
    ) -> None:
        restart_gateway_proxy("kind-dev", namespace="xmc", wait=False)
        mock_run.assert_called_once_with(
            [
                "kubectl",
                "--context",
                "kind-dev",
                "rollout",
                "restart",
                "deployment/gateway-proxy",
                "-n",
                "xmc",
            ],
            check=False,
        )

        mock_run.reset_mock()
        restart_gateway_proxy("kind-dev", namespace="xmc", wait=True, timeout_seconds=60)
        self.assertEqual(
            mock_run.call_args_list,
            [
                call(
                    [
                        "kubectl",
                        "--context",
                        "kind-dev",
                        "rollout",
                        "restart",
                        "deployment/gateway-proxy",
                        "-n",
                        "xmc",
                    ],
                    check=False,
                ),
                call(
                    [
                        "kubectl",
                        "--context",
                        "kind-dev",
                        "rollout",
                        "status",
                        "deployment/gateway-proxy",
                        "-n",
                        "xmc",
                        "--timeout=60s",
                    ]
                ),
            ],
        )


if __name__ == "__main__":
    unittest.main()
