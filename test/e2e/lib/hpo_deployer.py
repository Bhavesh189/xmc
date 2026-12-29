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

"""Opt-in HPO KinD provisioning: ClickHouse, Vizier fixture, OIDC Secret, and stable-2026b."""

from __future__ import annotations

import json
import os
import subprocess

from test.e2e.lib import cancellation
from test.e2e.lib.command import run_cmd
from test.e2e.lib.config import (
    DEFAULT_STUDY_CONTROLLER_PASSWORD,
    DEFAULT_STUDY_CONTROLLER_USER,
    HPO_PREVIEW_PROFILE,
    E2EConfig,
)

XMC_NAMESPACE = "xmc"
PROFILE_RELEASE_NAME = "xmc-profile"
CLICKHOUSE_IMAGE = "clickhouse/clickhouse-server:24.3-alpine"
CLICKHOUSE_SECRET_NAME = "clickhouse-secret"
CLICKHOUSE_SECRET_PASSWORD_KEY = "clickhouse-password"
CLICKHOUSE_PASSWORD = "xmc-clickhouse-e2e-pass"
CLICKHOUSE_SERVICE_HOST = "clickhouse.xmc.svc.cluster.local"
CLICKHOUSE_SCHEMA_REL = os.path.join("deploy", "clickhouse", "schema.sql")
CLICKHOUSE_SCHEMA_TIMEOUT_SECONDS = 60.0
STUDY_CONTROLLER_OIDC_SECRET = "study-controller-oidc"
VIZIER_MANIFEST_REL = os.path.join("test", "e2e", "testdata", "vizier", "vizier.yaml")


def render_clickhouse_manifest(
    password: str = CLICKHOUSE_PASSWORD, namespace: str = XMC_NAMESPACE
) -> str:
    """Renders the lightweight in-KinD ClickHouse Secret, Deployment, and Service YAML."""
    pw_ref = f"{{name: {CLICKHOUSE_SECRET_NAME}, key: {CLICKHOUSE_SECRET_PASSWORD_KEY}}}"
    ports = "[{name: http, containerPort: 8123}, {name: tcp, containerPort: 9000}]"
    svc = "[{name: http, port: 8123, targetPort: 8123}, {name: tcp, port: 9000, targetPort: 9000}]"
    probe = "{httpGet: {path: /ping, port: 8123}, initialDelaySeconds: 1, periodSeconds: 2}"
    return (
        f"apiVersion: v1\nkind: Secret\n"
        f"metadata: {{name: {CLICKHOUSE_SECRET_NAME}, namespace: {namespace}}}\n"
        f"type: Opaque\nstringData: {json.dumps({CLICKHOUSE_SECRET_PASSWORD_KEY: password})}\n---\n"
        f"apiVersion: apps/v1\nkind: Deployment\n"
        f"metadata: {{name: clickhouse, namespace: {namespace}, labels: {{app: clickhouse}}}}\n"
        f"spec:\n  replicas: 1\n  selector: {{matchLabels: {{app: clickhouse}}}}\n"
        f"  template:\n    metadata: {{labels: {{app: clickhouse}}}}\n"
        f"    spec:\n      containers:\n        - name: clickhouse\n"
        f"          image: {CLICKHOUSE_IMAGE}\n          imagePullPolicy: IfNotPresent\n"
        f"          env: [{{name: CLICKHOUSE_PASSWORD, valueFrom: {{secretKeyRef: {pw_ref}}}}}]\n"
        f"          ports: {ports}\n          readinessProbe: {probe}\n---\n"
        f"apiVersion: v1\nkind: Service\nmetadata: {{name: clickhouse, namespace: {namespace}}}\n"
        f"spec:\n  selector: {{app: clickhouse}}\n  ports: {svc}\n"
    )


def render_study_controller_oidc_secret(
    username: str = DEFAULT_STUDY_CONTROLLER_USER,
    password: str = DEFAULT_STUDY_CONTROLLER_PASSWORD,
    namespace: str = XMC_NAMESPACE,
) -> str:
    """Renders the dedicated study-controller-oidc Secret YAML for non-prod Dex auth."""
    return (
        f"apiVersion: v1\nkind: Secret\n"
        f"metadata: {{name: {STUDY_CONTROLLER_OIDC_SECRET}, namespace: {namespace}}}\n"
        f"type: Opaque\nstringData: {json.dumps({'username': username, 'password': password})}\n"
    )


def render_hpo_profile_values(
    clickhouse_host: str = CLICKHOUSE_SERVICE_HOST,
    study_controller_sa: str = DEFAULT_STUDY_CONTROLLER_USER,
) -> str:
    """Renders Helm values enabling ClickHouse, Vizier, and HPO on stable-2026b."""
    return (
        f"components:\n"
        f'  clickhouse: {{enabled: true, parameters: {{host: "{clickhouse_host}"}}}}\n'
        f"  vizier: {{enabled: true, acknowledgeExperimental: true}}\n"
        f"  hpo: {{enabled: true, acknowledgeExperimental: true, "
        f'parameters: {{studyControllerServiceAccount: "{study_controller_sa}"}}}}\n'
    )


class HpoDeployer:
    """Provisions opt-in HPO dependencies and the stable-2026b component profile in KinD.

    Standalone methods allow future scenarios (such as seeded charts) to reuse
    ClickHouse + ``stable-2026b`` without Redpanda or ingestion-gateway.
    """

    def __init__(self, config: E2EConfig) -> None:
        self.cfg = config

    def _write_temp_file(self, filename: str, content: str) -> str:
        os.makedirs(self.cfg.temp_dir, exist_ok=True)
        path = os.path.join(self.cfg.temp_dir, filename)
        with open(path, "w", encoding="utf-8") as handle:
            handle.write(content)
        return path

    def _kubectl(self, *args: str) -> None:
        run_cmd(["kubectl", "--context", self.cfg.kube_context, "-n", XMC_NAMESPACE, *args])

    def deploy_clickhouse(self) -> None:
        """Deploys the lightweight in-KinD ClickHouse instance and waits for readiness."""
        path = self._write_temp_file("clickhouse.yaml", render_clickhouse_manifest())
        self._kubectl("apply", "-f", path)
        self._kubectl("rollout", "status", "deployment/clickhouse", "--timeout=180s")

    def apply_clickhouse_schema(self) -> None:
        """Applies ``deploy/clickhouse/schema.sql`` so ``xmc_metrics`` exists for objective queries.

        Raises:
            RuntimeError: If ``clickhouse-client`` rejects the schema.
        """
        path = os.path.join(self.cfg.workspace_root, CLICKHOUSE_SCHEMA_REL)
        with open(path, encoding="utf-8") as handle:
            schema = handle.read()
        cancellation.CONTROLLER.raise_if_halted()
        # The container's own CLICKHOUSE_PASSWORD keeps the credential out of the kubectl argv.
        client = 'clickhouse-client --password "$CLICKHOUSE_PASSWORD" --multiquery'
        cmd = ["kubectl", "--context", self.cfg.kube_context, "-n", XMC_NAMESPACE]
        proc = subprocess.run(
            [*cmd, "exec", "-i", "deployment/clickhouse", "--", "sh", "-c", client],
            input=schema,
            capture_output=True,
            text=True,
            timeout=CLICKHOUSE_SCHEMA_TIMEOUT_SECONDS,
            check=False,
        )
        if proc.returncode:
            raise RuntimeError(
                f"Applying {CLICKHOUSE_SCHEMA_REL} failed (exit {proc.returncode}): {proc.stderr}"
            )

    def deploy_vizier_fixture(self) -> None:
        """Deploys the dev-only Vizier fixture in namespace ``xmc`` and waits for rollout."""
        self._kubectl("apply", "-f", os.path.join(self.cfg.workspace_root, VIZIER_MANIFEST_REL))
        self._kubectl("rollout", "status", "deployment/vizier", "--timeout=180s")

    def create_study_controller_oidc_secret(self) -> None:
        """Creates the dedicated study-controller-oidc Secret in namespace ``xmc``."""
        path = self._write_temp_file(
            "study_controller_oidc_secret.yaml", render_study_controller_oidc_secret()
        )
        self._kubectl("apply", "-f", path)

    def install_profile(self, values_yaml: str | None = None) -> None:
        """Installs the ``xmc-profile`` Helm release from ``deploy/profiles/stable-2026b``."""
        content = render_hpo_profile_values() if values_yaml is None else values_yaml
        vals = self._write_temp_file("xmc_profile_values.yaml", content)
        chart = os.path.join(self.cfg.workspace_root, "deploy", "profiles", HPO_PREVIEW_PROFILE)
        cmd = f"helm upgrade --install {PROFILE_RELEASE_NAME} {chart}".split()
        run_cmd([*cmd, "--kube-context", self.cfg.kube_context, "-n", XMC_NAMESPACE, "-f", vals])

    def deploy(self) -> None:
        """Provisions ClickHouse, Vizier, the controller OIDC Secret, and ``stable-2026b``."""
        self.deploy_clickhouse()
        self.apply_clickhouse_schema()
        self.deploy_vizier_fixture()
        self.create_study_controller_oidc_secret()
        self.install_profile()
