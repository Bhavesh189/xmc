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

    def test_render_metrics_pipeline_manifests(self) -> None:
        cm = hd.render_clickhouse_format_schema_configmap('syntax = "proto3";')
        self.assertIn(hd.CLICKHOUSE_FORMAT_SCHEMAS_CM, cm)
        self.assertIn('"metrics.proto":', cm)

        ch = hd.render_clickhouse_manifest(mount_format_schema=True)
        self.assertIn("/var/lib/clickhouse/format_schemas/metrics.proto", ch)
        self.assertIn(hd.CLICKHOUSE_FORMAT_SCHEMAS_CM, ch)

        rp = hd.render_redpanda_manifest()
        for tok in (hd.REDPANDA_IMAGE, hd.REDPANDA_BROKER_ADDR, "StatefulSet", "clusterIP: None"):
            self.assertIn(tok, rp)

        gw = hd.render_ingestion_gateway_manifest()
        for tok in (
            hd.INGESTION_GATEWAY_IMAGE,
            "imagePullPolicy: IfNotPresent",
            f"-redpanda_brokers={hd.REDPANDA_BROKER_ADDR}",
            f"-topic_name={hd.METRICS_TOPIC_NAME}",
            "-min_partitions=1",
            "ingestion-gateway-service",
        ):
            self.assertIn(tok, gw)

        reg = hd.render_trial_registry_manifest()
        for tok in (
            hd.TRIAL_REGISTRY_IMAGE,
            "NodePort",
            f"nodePort: {hd.TRIAL_REGISTRY_NODE_PORT}",
        ):
            self.assertIn(tok, reg)

    @patch("test.e2e.lib.hpo_deployer._wait_tcp_port")
    @patch("test.e2e.lib.hpo_deployer._pick_free_local_port", return_value=41234)
    @patch("test.e2e.lib.hpo_deployer.subprocess.Popen")
    @patch("test.e2e.lib.hpo_deployer.run_cmd")
    def test_deploy_with_metrics_pipeline_order(
        self,
        mock_run: unittest.mock.MagicMock,
        mock_popen: unittest.mock.MagicMock,
        _mock_port: unittest.mock.MagicMock,
        mock_wait: unittest.mock.MagicMock,
    ) -> None:
        self._write_schema("SELECT 1;")
        proto = os.path.join(self.tmp.name, hd.METRICS_PROTO_REL)
        os.makedirs(os.path.dirname(proto))
        with open(proto, "w", encoding="utf-8") as handle:
            handle.write('syntax = "proto3";\n')

        self.deployer.deploy(include_metrics_pipeline=True)

        cmds = [" ".join(c.args[0]) for c in mock_run.call_args_list]
        mock_popen.assert_called_once()
        mock_wait.assert_called_once_with(41234)
        self.assertTrue(any("clickhouse_format_schemas.yaml" in c for c in cmds))
        self.assertTrue(any("statefulset/redpanda" in c for c in cmds))
        self.assertTrue(any("rpk topic create xmc-metrics" in c for c in cmds))
        self.assertTrue(any("deployment/ingestion-gateway" in c for c in cmds))
        self.assertTrue(any("docker push 127.0.0.1:41234/xmc-hpo-trial:e2e" in c for c in cmds))
        # Redpanda topic creation runs before ClickHouse schema.sql so Kafka engine sees the topic.
        rp_idx = next(i for i, c in enumerate(cmds) if "rpk topic create" in c)
        ch_idx = next(i for i, c in enumerate(cmds) if "clickhouse-client" in c)
        gw_idx = next(i for i, c in enumerate(cmds) if "deployment/ingestion-gateway" in c)
        self.assertLess(rp_idx, ch_idx)
        self.assertLess(ch_idx, gw_idx)


if __name__ == "__main__":
    unittest.main()
