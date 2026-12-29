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

"""Helm chart preparation, values configuration, and KinD stack deployment."""

from __future__ import annotations

import contextlib
import logging
import os
import re
import shutil
import subprocess
from collections.abc import Sequence
from pathlib import Path
from typing import TextIO

from test.e2e.lib.command import run_cmd
from test.e2e.lib.config import (
    DatabaseBackend,
    E2EConfig,
)
from test.e2e.lib.controller_installer import ControllerInstaller
from test.e2e.lib.hpo_deployer import CLICKHOUSE_SECRET_NAME

logger = logging.getLogger("xmc_e2e_runner")

# Namespaces whose pods, events, and logs are captured when the deployment or the tests fail.
_DIAGNOSTIC_NAMESPACES = (
    "xmc",
    "dex",
    "jobset-system",
    "kueue-system",
    "cpu-queue",
    "preemption-queue",
)
# Kueue queue of the preemption scenario, relative to the workspace root.
_PREEMPTION_QUEUE_MANIFEST = os.path.join("test", "e2e", "manifests", "preemption_queue.yaml")
_CORE_DEPLOYMENTS: tuple[str, ...] = (
    "xid-service-deployment",
    "experiment-state-server-deployment",
    "health-service-deployment",
    "dashboard-service-deployment",
    "rod-data-provider-deployment",
    "actuator-deployment",
    "reconciler-deployment",
    "xmc-bridge-deployment",
    "ui-deployment",
)
_PULL_POLICY_SUFFIXES: tuple[str, ...] = (".yaml", ".yml", ".tpl")
_PULL_POLICY_RE = re.compile(r'\bimagePullPolicy:\s*["\']?Always\b["\']?')


def make_tree_writable(dir_path: str | os.PathLike[str]) -> None:
    """Recursively adds owner write permissions to all directories and files in a tree."""
    root_path = Path(dir_path)
    if not root_path.exists():
        return
    with contextlib.suppress(OSError):
        root_path.chmod(root_path.stat().st_mode | 0o300)
    for root, dirs, files in os.walk(root_path):
        root_p = Path(root)
        for dirname in dirs:
            dir_entry = root_p / dirname
            with contextlib.suppress(OSError):
                dir_entry.chmod(dir_entry.stat().st_mode | 0o300)
        for filename in files:
            file_entry = root_p / filename
            with contextlib.suppress(OSError):
                file_entry.chmod(file_entry.stat().st_mode | 0o200)


def copy_helm_chart(
    source_chart: str | os.PathLike[str],
    target_dir: str | os.PathLike[str],
) -> Path:
    """Copies a Helm chart directory to a fresh writable target directory.

    Args:
        source_chart: Path to the source Helm chart directory.
        target_dir: Destination directory path (replaced if it already exists).

    Returns:
        Path to the newly copied writable Helm chart directory.

    Raises:
        FileNotFoundError: If ``source_chart`` does not exist or is not a directory.
    """
    src = Path(source_chart)
    dst = Path(target_dir)
    if dst.exists():
        make_tree_writable(dst)
        shutil.rmtree(dst)
    if not src.is_dir():
        raise FileNotFoundError(f"Source Helm chart directory not found at '{src}'")
    shutil.copytree(src, dst)
    make_tree_writable(dst)
    return dst


def patch_image_pull_policy(chart_dir: str | os.PathLike[str]) -> int:
    """Replaces ``imagePullPolicy: Always`` with ``IfNotPresent`` in chart files.

    Scans ``.yaml``, ``.yml``, and ``.tpl`` files recursively under ``chart_dir``.

    Args:
        chart_dir: Path to the copied Helm chart directory.

    Returns:
        Total number of ``imagePullPolicy`` replacements made.
    """
    total_patched = 0
    for path in Path(chart_dir).rglob("*"):
        if not path.is_file() or path.suffix not in _PULL_POLICY_SUFFIXES:
            continue
        try:
            content = path.read_text(encoding="utf-8")
            patched, count = _PULL_POLICY_RE.subn("imagePullPolicy: IfNotPresent", content)
            if count > 0:
                total_patched += count
                path.chmod(path.stat().st_mode | 0o200)
                path.write_text(patched, encoding="utf-8")
        except (OSError, ValueError) as exc:
            logger.warning("Failed to process or patch file %s: %s", path, exc)
    return total_patched


def run_helm_upgrade(
    release_name: str,
    chart_dir: str | os.PathLike[str],
    *,
    context: str,
    namespace: str = "xmc",
    values_files: Sequence[str | os.PathLike[str]] = (),
    create_namespace: bool = False,
) -> None:
    """Executes ``helm upgrade --install`` against the specified kube-context."""
    cmd = [
        "helm",
        "upgrade",
        "--install",
        release_name,
        os.fspath(chart_dir),
        "--kube-context",
        context,
    ]
    if create_namespace:
        cmd.append("--create-namespace")
    cmd.extend(["-n", namespace])
    for values_file in values_files:
        cmd.extend(["-f", os.fspath(values_file)])
    run_cmd(cmd)


def wait_for_deployment_rollouts(
    context: str,
    namespace: str,
    deployments: Sequence[str],
    *,
    timeout_seconds: int = 180,
) -> None:
    """Waits sequentially for each Deployment rollout in ``namespace`` to complete."""
    timeout_flag = f"--timeout={timeout_seconds}s"
    for deploy in deployments:
        run_cmd(
            [
                "kubectl",
                "--context",
                context,
                "rollout",
                "status",
                f"deployment/{deploy}",
                "-n",
                namespace,
                timeout_flag,
            ]
        )


def restart_gateway_proxy(
    context: str,
    *,
    namespace: str = "xmc",
    wait: bool = False,
    timeout_seconds: int = 180,
) -> None:
    """Restarts ``deployment/gateway-proxy`` and optionally waits for its rollout."""
    run_cmd(
        [
            "kubectl",
            "--context",
            context,
            "rollout",
            "restart",
            "deployment/gateway-proxy",
            "-n",
            namespace,
        ],
        check=False,
    )
    if wait:
        wait_for_deployment_rollouts(
            context,
            namespace,
            ("gateway-proxy",),
            timeout_seconds=timeout_seconds,
        )


class HelmDeployer:
    """Manages Helm release installation on the KinD cluster."""

    def __init__(self, config: E2EConfig) -> None:
        self.cfg = config
        self.helm_dir = os.path.join(self.cfg.temp_dir, "helm")
        self.values_file = os.path.join(self.cfg.temp_dir, "values.yaml")

    def _prepare_helm_chart(self) -> None:
        """Copies the chart into temp_dir and prunes templates that conflict with KinD setup."""
        copy_helm_chart(
            os.path.join(self.cfg.workspace_root, "deploy", "helm"),
            self.helm_dir,
        )

        # Value-gated templates (certs, gateway, VPA, log-monitor) are controlled via Helm values.
        # Keep ess/secretproviderclass.yaml pruned because its non-CSI fallback unconditionally
        # renders Secret/backend-oauth-secrets without key.json, colliding with the secret
        # pre-created by KindClusterManager._create_secrets (which xid-service mounts for ADC).
        secret_provider_template = os.path.join(
            self.helm_dir, "templates", "ess", "secretproviderclass.yaml"
        )
        if os.path.isfile(secret_provider_template):
            os.remove(secret_provider_template)

    def _patch_image_pull_policy(self) -> None:
        """Replaces imagePullPolicy: Always with IfNotPresent so KinD uses local images."""
        patch_image_pull_policy(self.helm_dir)

    def _database_values_block(self) -> str:
        """Returns the Helm values YAML snippet for the configured database backend."""
        if self.cfg.db_backend == DatabaseBackend.POSTGRES:
            pg = self.cfg.postgres
            return f"""
database:
  backend: "postgres"
  postgres:
    host: "{pg.host}"
    port: {pg.port}
    user: "{pg.user}"
    password: "{pg.password}"
    essDatabase: "{self.cfg.ess_db}"
    xidDatabase: "{self.cfg.xid_db}"
    sslMode: "{pg.ssl_mode}"
    runMigrations: true

xidService:
  hpa:
    minReplicas: 1
    maxReplicas: 1"""

        return f"""
experimentStateServer:
  spannerDatabaseName: "projects/{self.cfg.project_id}/instances/{self.cfg.spanner_instance}/databases/{self.cfg.ess_db}"

xidService:
  spannerDatabaseName: "projects/{self.cfg.project_id}/instances/{self.cfg.spanner_instance}/databases/{self.cfg.xid_db}"
  hpa:
    minReplicas: 1
    maxReplicas: 1"""

    def _metrics_values_block(self) -> str:
        """Returns the Helm metrics values block when HPO ClickHouse manages clickhouse-secret."""
        if not self.cfg.hpo_enabled:
            return ""
        return f'\nmetrics:\n  clickhouse:\n    existingSecret: "{CLICKHOUSE_SECRET_NAME}"\n'

    def _generate_values_file(self) -> None:
        """Generates dynamic Helm values connecting to local Dex and the selected DB backend."""
        database_values = self._database_values_block()
        metrics_values = self._metrics_values_block()
        values_content = f"""
projectId: "{self.cfg.project_id}"
environment: "dev"
domainSuffix: "e2e.xmc.local"
isDevEnvironment: true
imageTag: latest
gcpServiceAccount: "admin@xmc.local"
taskSignatureTtlSeconds: 300
redisAddr: "redis-service.xmc.svc.cluster.local:6379"

xid_custom_image: "xid_service_image:latest"
actuator_custom_image: "actuator_image:latest"
reconciler_custom_image: "reconciler_image:latest"
ess_custom_image: "experiment_state_server_image:latest"
health_service_custom_image: "health_service_image:latest"
dashboard_service_custom_image: "dashboard_service_image:latest"
rod_custom_image: "rod_data_provider_image:latest"
hpo_custom_image: "study_controller_image:latest"
xmc_bridge_custom_image: "xmc_bridge_image:latest"
postgres_migrator_custom_image: "postgres_migrator_image:latest"

componentsDeployment:
  probeInterval: "2s"
  probeTimeout: "2s"
  defaultImagePullPolicy: "IfNotPresent"
{database_values}

essDeployment:
  enabled: true
  hpa:
    minReplicas: 1
    maxReplicas: 1

healthServiceDeployment:
  enabled: true

dashboardServiceDeployment:
  enabled: true
{metrics_values}
rodDeployment:
  enabled: true

logMonitorDeployment:
  enabled: false

gateway:
  enabled: false
  gke:
    enabled: false

vpa:
  enabled: false

certs:
  validator:
    existingSecret: "validation-secret"

auth:
  disableAuthentication: false
  isNonProdAuth: true
  allowedEmails: "admin@xmc.local,viewer@xmc.local"
  clientId: "xmc-client"
  iap:
    clientId: "xmc-client"
    iapIssuer: "http://localhost:5556/dex"
  googleApplicationCredentials: "/etc/gcp-secrets/key.json"
  redirectUrl: "http://localhost:8080/api/callback"
  frontendUrl: "http://localhost:8080"
  authUrl: "http://localhost:5556/dex/auth"
  tokenUrl: "http://dex.dex.svc.cluster.local:5556/dex/token"
  apiUrl: "http://dex.dex.svc.cluster.local:5556/dex/userinfo"
  jwksUrl: "http://dex.dex.svc.cluster.local:5556/dex/keys"
  secureCookie: false
  issuerUrl: "http://localhost:5556/dex"
  username: "admin@xmc.local"
  password: "password123"

secrets:
  csi:
    enabled: false
  development:
    jwtSecret: "e2e-development-secret-must-be-at-least-32-chars-long"
    clientSecret: "xmc-client-secret"

ui:
  enabled: true
  image: "ui-image:latest"
  apiUrl: "http://localhost:8080/v1"

queues:
  cpu:
    limits:
      defaultRequest:
        cpu: "50m"
        memory: "64Mi"
"""
        os.makedirs(self.cfg.temp_dir, exist_ok=True)
        with open(self.values_file, "w", encoding="utf-8") as vf:
            vf.write(values_content)

    def capture_diagnostics(self) -> None:
        """Captures pod status, cluster events, and container logs after a failure.

        Best effort: capture failures are logged and never mask the failure being diagnosed.
        """
        logger.error("Capturing cluster diagnostics after failure...")
        diag_file = os.path.join(self.cfg.screenshots_dir, "k8s_diagnostics.log")
        try:
            os.makedirs(self.cfg.screenshots_dir, exist_ok=True)
            with open(diag_file, "w", encoding="utf-8") as df:
                for ns in _DIAGNOSTIC_NAMESPACES:
                    self._write_namespace_diagnostics(df, ns)
            logger.info("Diagnostics saved to %s", diag_file)
        except Exception as e:
            logger.warning("Failed to capture cluster diagnostics: %s", e)

    def _write_namespace_diagnostics(self, df: TextIO, ns: str) -> None:
        """Writes the pods, jobs, events, and recent container logs of a namespace to df."""
        df.write(f"=== PODS (ns: {ns}) ===\n")
        df.write(self._kubectl_report("get", "pods", "-n", ns, "-o", "wide"))
        if ns == "xmc":
            df.write(f"=== JOBS (ns: {ns}) ===\n")
            df.write(self._kubectl_report("get", "jobs", "-n", ns, "-o", "wide"))
            df.write(f"=== COMPONENTS (ns: {ns}) ===\n")
            df.write(self._kubectl_report("get", "components.xmc.dev", "-n", ns, "-o", "wide"))
        df.write(f"=== EVENTS (ns: {ns}) ===\n")
        df.write(
            self._kubectl_report("get", "events", "-n", ns, "--sort-by=.metadata.creationTimestamp")
        )
        df.write(f"=== ALL LOGS (ns: {ns}) ===\n")
        pods_list_res = self._run_kubectl_best_effort(
            "get", "pods", "-n", ns, "-o", "jsonpath={.items[*].metadata.name}"
        )
        for pod_name in pods_list_res.stdout.strip().split():
            df.write(f"--- Logs for pod: {pod_name} ---\n")
            df.write(
                self._kubectl_report(
                    "logs", "-n", ns, pod_name, "--all-containers=true", "--tail=100"
                )
            )

    def _kubectl_report(self, *args: str) -> str:
        """Returns the stdout and stderr of a best-effort kubectl command as a report block."""
        result = self._run_kubectl_best_effort(*args)
        return result.stdout + "\n" + result.stderr + "\n"

    def _run_kubectl_best_effort(self, *args: str) -> subprocess.CompletedProcess[str]:
        """Runs a kubectl command against the KinD cluster without raising on failure."""
        context = f"kind-{self.cfg.cluster_name}"
        return run_cmd(["kubectl", "--context", context, *args], check=False, capture_output=True)

    def _wait_for_postgres_migrations(self, context: str) -> None:
        """Waits for the Helm PostgreSQL schema migrations Job to complete."""
        logger.info("Waiting for PostgreSQL schema migrations Job to complete...")
        run_cmd(
            [
                "kubectl",
                "--context",
                context,
                "wait",
                "--for=condition=complete",
                "job",
                "-l",
                "app=postgres-migrations",
                "-n",
                "xmc",
                "--timeout=180s",
            ]
        )

    def _wait_for_rollouts(self) -> None:
        """Waits for migrations (on Postgres) and deployments across namespaces to complete."""
        logger.info("Waiting for core pods to reach Ready status...")
        context = f"kind-{self.cfg.cluster_name}"
        try:
            if self.cfg.db_backend == DatabaseBackend.POSTGRES:
                self._wait_for_postgres_migrations(context)
            wait_for_deployment_rollouts(context, "dex", ("dex",))
            wait_for_deployment_rollouts(context, "xmc", _CORE_DEPLOYMENTS)
            # Restart gateway-proxy now that all backend services and UI are fully ready
            restart_gateway_proxy(context, namespace="xmc", wait=True)
        except Exception:
            self.capture_diagnostics()
            raise

    def _install_controllers(self) -> None:
        """Installs the JobSet and Kueue controllers, capturing diagnostics on failure.

        Kueue's webhooks fail closed for pods and deployments in the XMC namespaces, so the
        controllers must serve before the Helm release creates any workloads.
        """
        try:
            ControllerInstaller(self.cfg).install_all()
        except Exception:
            self.capture_diagnostics()
            raise

    def _apply_preemption_queue(self) -> None:
        """Applies the preemption scenario's queue, capturing diagnostics on failure.

        The queue uses the chart's cpu-flavor. Kueue's webhooks must admit its ClusterQueue.
        """
        manifest = os.path.join(self.cfg.workspace_root, _PREEMPTION_QUEUE_MANIFEST)
        context = f"kind-{self.cfg.cluster_name}"
        try:
            run_cmd(["kubectl", "--context", context, "apply", "-f", manifest])
        except Exception:
            self.capture_diagnostics()
            raise

    def deploy(self) -> None:
        """Copies chart, generates values, installs controllers, and runs helm upgrade --install.

        The preemption scenario's queue is applied after the release, which creates its flavor.
        """
        logger.info("=== [Helm] Deploying XMC Stack ===")
        self._prepare_helm_chart()
        self._patch_image_pull_policy()
        self._generate_values_file()
        self._install_controllers()

        context = f"kind-{self.cfg.cluster_name}"
        run_helm_upgrade(
            "xmc",
            self.helm_dir,
            context=context,
            namespace="xmc",
            values_files=(self.values_file,),
        )
        self._apply_preemption_queue()
        self._wait_for_rollouts()
