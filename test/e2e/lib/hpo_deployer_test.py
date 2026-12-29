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

"""Unit tests for HpoDeployer and HPO KinD manifest rendering."""

from __future__ import annotations

import os
import subprocess
import tempfile
import unittest
from unittest.mock import MagicMock, patch

from test.e2e.lib import cancellation, hpo_deployer as hd
from test.e2e.lib.config import E2EConfig


class TestHpoDeployer(unittest.TestCase):
    """Tests for opt-in HPO KinD provisioning."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.ws = tempfile.TemporaryDirectory()
        cfg = E2EConfig("p", "i", "c", "kind", self.ws.name, "/s", temp_dir=self.tmp.name, hpo=True)
        self.deployer = hd.HpoDeployer(cfg)
        self.controller = cancellation.StopController()
        patcher = patch.object(cancellation, "CONTROLLER", self.controller)
        patcher.start()
        self.addCleanup(patcher.stop)

    def tearDown(self) -> None:
        self.tmp.cleanup()
        self.ws.cleanup()

    def _write_schema_file(self, content: str) -> str:
        schema_path = os.path.join(self.ws.name, hd.CLICKHOUSE_SCHEMA_REL)
        os.makedirs(os.path.dirname(schema_path), exist_ok=True)
        with open(schema_path, "w", encoding="utf-8") as handle:
            handle.write(content)
        return schema_path

    def test_render_clickhouse_secret_has_helm_compatible_metadata(self) -> None:
        secret = hd.render_clickhouse_secret(
            password='p"w', namespace="xmc", helm_release_name="xmc"
        )
        tokens = (
            f"name: {hd.CLICKHOUSE_SECRET_NAME}",
            "namespace: xmc",
            '"app": "clickhouse"',
            '"app.kubernetes.io/managed-by": "Helm"',
            '"meta.helm.sh/release-name": "xmc"',
            '"meta.helm.sh/release-namespace": "xmc"',
            f'"{hd.CLICKHOUSE_SECRET_PASSWORD_KEY}": "p\\"w"',
        )
        self.assertTrue(all(t in secret for t in tokens), secret)

    def test_render_manifests_and_profile_values(self) -> None:
        ch, key = hd.render_clickhouse_manifest(password='p"w'), hd.CLICKHOUSE_SECRET_PASSWORD_KEY
        ch_tokens = (
            hd.CLICKHOUSE_IMAGE,
            hd.CLICKHOUSE_SECRET_NAME,
            f'"{key}": "p\\"w"',
            '"app.kubernetes.io/managed-by": "Helm"',
            '"meta.helm.sh/release-name": "xmc"',
            '"meta.helm.sh/release-namespace": "xmc"',
            "/ping",
            "8123",
            "9000",
        )
        self.assertTrue(all(t in ch for t in ch_tokens), ch)
        self.assertIn(f"key: {key}", ch)
        self.assertNotIn("redpanda", ch.lower())
        self.assertNotIn("ingestion-gateway", ch.lower())

        secret = hd.render_study_controller_oidc_secret(password='s"p')
        sec_tokens = ("study-controller-oidc", '"study-controller@xmc.local"', '"s\\"p"')
        self.assertTrue(all(t in secret for t in sec_tokens), secret)

        vals = hd.render_hpo_profile_values()
        val_tokens = (
            f'host: "{hd.CLICKHOUSE_SERVICE_HOST}"',
            "acknowledgeExperimental: true",
            'studyControllerServiceAccount: "study-controller@xmc.local"',
        )
        self.assertTrue(all(t in vals for t in val_tokens), vals)
        self.assertNotIn("redpanda:", vals)
        self.assertNotIn("ingestion-gateway:", vals)

    @patch("test.e2e.lib.hpo_deployer.subprocess.run")
    @patch("test.e2e.lib.hpo_deployer.run_cmd")
    def test_deploy_order(self, mock_run: MagicMock, mock_subproc: MagicMock) -> None:
        self.deployer.deploy()

        cmds = [" ".join(c.args[0]) for c in mock_run.call_args_list]
        ch = os.path.join(self.tmp.name, "clickhouse.yaml")
        oidc = os.path.join(self.tmp.name, "study_controller_oidc_secret.yaml")
        vals = os.path.join(self.tmp.name, "xmc_profile_values.yaml")
        viz = os.path.join(self.ws.name, "test", "e2e", "testdata", "vizier", "vizier.yaml")
        chart = os.path.join(self.ws.name, "deploy", "profiles", "stable-2026b")
        k = "kubectl --context kind-c -n xmc"
        helm = f"helm upgrade --install xmc-profile {chart} --kube-context kind-c -n xmc -f {vals}"
        self.assertEqual(
            cmds,
            [
                f"{k} apply -f {ch}",
                f"{k} rollout status deployment/clickhouse --timeout=180s",
                f"{k} apply -f {viz}",
                f"{k} rollout status deployment/vizier --timeout=180s",
                f"{k} apply -f {oidc}",
                helm,
            ],
        )
        self.assertTrue(all(os.path.isfile(p) for p in (ch, oidc, vals)))
        mock_subproc.assert_not_called()

    @patch("test.e2e.lib.hpo_deployer.subprocess.run")
    @patch("test.e2e.lib.hpo_deployer.run_cmd")
    def test_deploy_order_chart_mode_seeds_schema_after_clickhouse(
        self, mock_run: MagicMock, mock_subproc: MagicMock
    ) -> None:
        sql = "CREATE TABLE IF NOT EXISTS xmc_metrics (xid Int64) ENGINE = MergeTree() ORDER BY xid;\n"
        self._write_schema_file(sql)
        events: list[str] = []

        def record_run(cmd: list[str], **_kwargs: object) -> subprocess.CompletedProcess[str]:
            events.append(" ".join(cmd))
            return subprocess.CompletedProcess(cmd, 0, "", "")

        def record_subproc(cmd: list[str], **_kwargs: object) -> subprocess.CompletedProcess[str]:
            events.append(" ".join(cmd))
            return subprocess.CompletedProcess(cmd, 0, "", "")

        mock_run.side_effect = record_run
        mock_subproc.side_effect = record_subproc

        chart_cfg = E2EConfig(
            "p", "i", "c", "kind", self.ws.name, "/s", temp_dir=self.tmp.name, hpo_chart=True
        )
        hd.HpoDeployer(chart_cfg).deploy()

        ch = os.path.join(self.tmp.name, "clickhouse.yaml")
        oidc = os.path.join(self.tmp.name, "study_controller_oidc_secret.yaml")
        vals = os.path.join(self.tmp.name, "xmc_profile_values.yaml")
        viz = os.path.join(self.ws.name, "test", "e2e", "testdata", "vizier", "vizier.yaml")
        profile = os.path.join(self.ws.name, "deploy", "profiles", "stable-2026b")
        k = "kubectl --context kind-c -n xmc"
        exec_cmd = (
            f"{k} exec deploy/clickhouse -i -- clickhouse-client "
            f"--password {hd.CLICKHOUSE_PASSWORD} --multiquery"
        )
        helm = (
            f"helm upgrade --install xmc-profile {profile} --kube-context kind-c -n xmc -f {vals}"
        )
        self.assertEqual(
            events,
            [
                f"{k} apply -f {ch}",
                f"{k} rollout status deployment/clickhouse --timeout=180s",
                exec_cmd,
                f"{k} apply -f {viz}",
                f"{k} rollout status deployment/vizier --timeout=180s",
                f"{k} apply -f {oidc}",
                helm,
            ],
        )
        mock_subproc.assert_called_once()
        self.assertEqual(mock_subproc.call_args.kwargs["input"], sql)
        self.assertTrue(all("redpanda" not in e and "ingestion-gateway" not in e for e in events))

    @patch("test.e2e.lib.hpo_deployer.subprocess.run")
    def test_apply_clickhouse_schema_pipes_sql_and_args(self, mock_subproc: MagicMock) -> None:
        sql = "CREATE TABLE IF NOT EXISTS xmc_metrics (xid Int64) ENGINE = MergeTree() ORDER BY xid;\n"
        self._write_schema_file(sql)
        mock_subproc.return_value = subprocess.CompletedProcess([], 0, "", "")

        self.deployer.apply_clickhouse_schema(password="custom-pw")

        mock_subproc.assert_called_once_with(
            [
                "kubectl",
                "--context",
                "kind-c",
                "-n",
                "xmc",
                "exec",
                "deploy/clickhouse",
                "-i",
                "--",
                "clickhouse-client",
                "--password",
                "custom-pw",
                "--multiquery",
            ],
            input=sql,
            capture_output=True,
            text=True,
            timeout=hd.CLICKHOUSE_SCHEMA_TIMEOUT_SECONDS,
            check=False,
        )

    @patch("test.e2e.lib.hpo_deployer.subprocess.run")
    def test_apply_clickhouse_schema_raises_clear_error_on_nonzero_exit(
        self, mock_subproc: MagicMock
    ) -> None:
        self._write_schema_file("SELECT 1;\n")
        mock_subproc.return_value = subprocess.CompletedProcess(
            [], 1, stdout="", stderr="Code: 62. Syntax error"
        )

        with self.assertRaises(RuntimeError) as ctx:
            self.deployer.apply_clickhouse_schema(password="secret-pw-value")

        msg = str(ctx.exception)
        self.assertIn("exit 1", msg)
        self.assertIn("Code: 62. Syntax error", msg)
        self.assertNotIn("secret-pw-value", msg)

    @patch("test.e2e.lib.hpo_deployer.subprocess.run")
    def test_apply_clickhouse_schema_sanitizes_timeout_error(self, mock_subproc: MagicMock) -> None:
        self._write_schema_file("SELECT 1;\n")
        mock_subproc.side_effect = subprocess.TimeoutExpired(
            cmd=["kubectl", "exec", "deploy/clickhouse", "--", "--password", "secret-pw-value"],
            timeout=hd.CLICKHOUSE_SCHEMA_TIMEOUT_SECONDS,
        )

        with self.assertRaises(RuntimeError) as ctx:
            self.deployer.apply_clickhouse_schema(password="secret-pw-value")

        msg = str(ctx.exception)
        self.assertIn("timed out", msg)
        self.assertNotIn("secret-pw-value", msg)
        self.assertIsNone(ctx.exception.__cause__)
        self.assertTrue(ctx.exception.__suppress_context__)

    def test_apply_clickhouse_schema_missing_or_empty_file_raises(self) -> None:
        with self.assertRaises(FileNotFoundError):
            self.deployer.apply_clickhouse_schema()

        self._write_schema_file("   \n\t  ")
        with self.assertRaisesRegex(ValueError, "empty"):
            self.deployer.apply_clickhouse_schema()

    @patch("test.e2e.lib.hpo_deployer.run_cmd")
    def test_deploy_clickhouse_idempotent_in_chart_mode(self, mock_run: MagicMock) -> None:
        chart_cfg = E2EConfig(
            "p", "i", "c", "kind", self.ws.name, "/s", temp_dir=self.tmp.name, hpo_chart=True
        )
        deployer = hd.HpoDeployer(chart_cfg)
        deployer.deploy_clickhouse()
        deployer.deploy_clickhouse()

        ch_path = os.path.join(self.tmp.name, "clickhouse.yaml")
        with open(ch_path, encoding="utf-8") as handle:
            manifest = handle.read()
        self.assertIn(f"name: {hd.CLICKHOUSE_SECRET_NAME}", manifest)
        self.assertIn(f'"{hd.CLICKHOUSE_SECRET_PASSWORD_KEY}"', manifest)
        self.assertIn('"app.kubernetes.io/managed-by": "Helm"', manifest)
        self.assertNotIn("redpanda", manifest.lower())
        self.assertNotIn("ingestion-gateway", manifest.lower())
        self.assertEqual(mock_run.call_count, 4)


if __name__ == "__main__":
    unittest.main()
