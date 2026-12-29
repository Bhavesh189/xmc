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
import tempfile
import unittest
from dataclasses import replace
from unittest.mock import patch

from test.e2e.lib import hpo_deployer as hd
from test.e2e.lib.config import E2EConfig


class TestHpoDeployer(unittest.TestCase):
    """Tests for opt-in HPO KinD provisioning."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        cfg = E2EConfig("p", "i", "c", "kind", "/ws", "/s", temp_dir=self.tmp.name, hpo=True)
        self.deployer = hd.HpoDeployer(cfg)

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def test_render_manifests_and_profile_values(self) -> None:
        ch, key = hd.render_clickhouse_manifest(password='p"w'), hd.CLICKHOUSE_SECRET_PASSWORD_KEY
        ch_tokens = (
            hd.CLICKHOUSE_IMAGE,
            hd.CLICKHOUSE_SECRET_NAME,
            f'"{key}": "p\\"w"',
            "/ping",
            "8123",
            "9000",
        )
        self.assertTrue(all(t in ch for t in ch_tokens), ch)
        self.assertIn(f"key: {key}", ch)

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

    def _write_schema(self, sql: str) -> None:
        """Points the deployer at a temporary workspace holding ``sql`` as the schema."""
        self.deployer.cfg = replace(self.deployer.cfg, workspace_root=self.tmp.name)
        path = os.path.join(self.tmp.name, hd.CLICKHOUSE_SCHEMA_REL)
        os.makedirs(os.path.dirname(path))
        with open(path, "w", encoding="utf-8") as handle:
            handle.write(sql)

    @patch("test.e2e.lib.hpo_deployer.run_cmd")
    def test_apply_clickhouse_schema_pipes_sql(self, mock_run: unittest.mock.MagicMock) -> None:
        self._write_schema("CREATE TABLE t (x Int64);")

        self.deployer.apply_clickhouse_schema()

        client = 'clickhouse-client --password "$CLICKHOUSE_PASSWORD" --multiquery'
        prefix = [
            "kubectl",
            "--context",
            "kind-c",
            "-n",
            "xmc",
            "exec",
            "-i",
            "deployment/clickhouse",
            "--",
            "sh",
            "-c",
        ]
        mock_run.assert_called_once_with(
            [*prefix, client],
            timeout=hd.CLICKHOUSE_SCHEMA_TIMEOUT_SECONDS,
            input_text="CREATE TABLE t (x Int64);",
        )

    @patch("test.e2e.lib.hpo_deployer.run_cmd")
    def test_deploy_order(self, mock_run: unittest.mock.MagicMock) -> None:
        self._write_schema("SELECT 1;")
        self.deployer.deploy()

        ws = self.tmp.name
        cmds = [" ".join(c.args[0]) for c in mock_run.call_args_list]
        ch = os.path.join(self.tmp.name, "clickhouse.yaml")
        oidc = os.path.join(self.tmp.name, "study_controller_oidc_secret.yaml")
        vals = os.path.join(self.tmp.name, "xmc_profile_values.yaml")
        viz = os.path.join(ws, "test", "e2e", "testdata", "vizier", "vizier.yaml")
        chart = os.path.join(ws, "deploy", "profiles", "stable-2026b")
        k = "kubectl --context kind-c -n xmc"
        schema = (
            f"{k} exec -i deployment/clickhouse -- sh -c "
            'clickhouse-client --password "$CLICKHOUSE_PASSWORD" --multiquery'
        )
        helm = f"helm upgrade --install xmc-profile {chart} --kube-context kind-c -n xmc -f {vals}"
        self.assertEqual(
            cmds,
            [
                f"{k} apply -f {ch}",
                f"{k} rollout status deployment/clickhouse --timeout=180s",
                schema,
                f"{k} apply -f {viz}",
                f"{k} rollout status deployment/vizier --timeout=180s",
                f"{k} apply -f {oidc}",
                helm,
            ],
        )
        self.assertTrue(all(os.path.isfile(p) for p in (ch, oidc, vals)))


if __name__ == "__main__":
    unittest.main()
