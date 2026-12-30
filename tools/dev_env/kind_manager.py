#!/usr/bin/env python3
# Copyright 2026 Google LLC
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#      http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

"""KinD (Kubernetes in Docker) Cluster Manager for Local Development.

Provides automated provisioning, host pre-flight verification, ADC credential
injection, self-signed TLS certificate generation, upstream JobSet/Kueue
controller installation, and lifecycle management for local XMC KinD clusters.
"""

import logging
import os
import re
import shutil
import subprocess
import urllib.error
import urllib.request
from pathlib import Path
from typing import Any

from test.e2e.lib.controller_installer import ControllerInstaller
from test.e2e.lib.kind import (
    DEFAULT_JWT_SECRET,
    DEFAULT_OAUTH_CLIENT_SECRET,
    DEFAULT_SUPPORT_MANIFESTS,
    apply_generic_secret,
    apply_manifests as apply_k8s_manifests,
    cluster_exists as kind_cluster_exists,
    create_kind_cluster,
    delete_kind_cluster,
    generate_self_signed_tls_cert,
    resolve_adc_file,
)
from tools.common.tool_utils import (
    kube_context_for_cluster,
    log_error,
    log_info,
    log_success,
    run_command,
)
from tools.dev_env.config import LocalDevConfig

_LOGGER = logging.getLogger("xmc.dev_env.kind")

_REPO_ROOT = Path(__file__).resolve().parent.parent.parent

_DEV_TEMP_DIR_MODE: int = 0o700
_DEV_TLS_KEY_MODE: int = 0o600
_DEV_TLS_SAN_EXT: str = "subjectAltName = DNS:localhost, DNS:dex, IP:127.0.0.1"

REQUIRED_PREFLIGHT_TOOLS: list[str] = [
    "docker",
    "kind",
    "kubectl",
    "helm",
    "openssl",
    "gcloud",
    "bazel",
]


def check_preflight_tools(required_tools: list[str] | None = None) -> None:
    """Verifies that all required host binaries and CLI tools are installed."""
    tools = required_tools or REQUIRED_PREFLIGHT_TOOLS
    missing = [tool for tool in tools if shutil.which(tool) is None]
    if missing:
        raise RuntimeError(
            f"Missing required pre-flight tool(s): {', '.join(missing)}. "
            f"Please ensure the required tools ({', '.join(tools)}) "
            "are installed and available in your PATH."
        )
    _LOGGER.debug("Pre-flight check passed: %s", tools)
    log_success("Pre-flight check passed: all required developer tools are installed.")


class KindManager:
    """Manages local Kubernetes in Docker (KinD) cluster lifecycle and secrets."""

    def __init__(
        self,
        config: LocalDevConfig,
        repo_root: Path | None = None,
        temp_dir: Path | None = None,
    ) -> None:
        """Initializes KindManager with configuration and directory paths."""
        cluster_name = config.cluster_name
        if isinstance(cluster_name, str) and not re.match(r"^[a-zA-Z0-9_-]+$", cluster_name):
            raise ValueError(
                f"Invalid cluster name '{cluster_name}'. "
                "Only alphanumeric characters, hyphens, and underscores are allowed."
            )
        self.config = config
        self.repo_root = repo_root or _REPO_ROOT
        self.temp_dir = temp_dir or Path.home() / ".xmc" / "dev" / (
            cluster_name if isinstance(cluster_name, str) else "default"
        )

    @property
    def kube_context(self) -> str:
        """Returns the kubectl context name for this KinD cluster."""
        return kube_context_for_cluster(self.config.cluster_name)

    def check_prerequisites(self, required_tools: list[str] | None = None) -> None:
        """Validates host tools necessary to provision and manage KinD clusters."""
        check_preflight_tools(required_tools)

    def exists(self) -> bool:
        """Checks if the configured KinD cluster exists."""
        return self.cluster_exists(self.config.cluster_name)

    def cluster_exists(self, cluster_name: str | None = None) -> bool:
        """Checks if a specified KinD cluster exists."""
        target_name = cluster_name or self.config.cluster_name
        exists = kind_cluster_exists(target_name)
        _LOGGER.debug("Checked KinD cluster '%s' existence: %s", target_name, exists)
        return exists

    @property
    def manifest_candidate_dirs(self) -> list[Path]:
        """Returns candidate directories containing local manifests in priority order."""
        return [
            self.repo_root / "test" / "e2e" / "manifests",
            self.repo_root / "deploy" / "local" / "manifests",
        ]

    def _resolve_manifests_dir(self) -> Path:
        """Locates the test/e2e manifests directory containing KinD configs."""
        for candidate in self.manifest_candidate_dirs:
            if candidate.is_dir():
                _LOGGER.debug("Resolved manifests dir: %s", candidate)
                return candidate
        fallback = self.manifest_candidate_dirs[0]
        _LOGGER.debug("Defaulted manifests dir: %s", fallback)
        return fallback

    def create_cluster(self, cluster_name: str | None = None, recreate: bool = False) -> None:
        """Creates the local KinD cluster with NodePort port-mappings if not already running.

        Loads `kind_config.yaml` to configure control-plane port mappings for local
        ingress (e.g. 8080 -> 30080 for UI Gateway, 5556 -> 30556 for Dex OIDC),
        creates the cluster via the `kind` CLI, sets the active kubectl context,
        and initializes the default 'xmc' namespace.

        Args:
            cluster_name: Optional KinD cluster name; defaults to config.cluster_name.
            recreate: If True, deletes any existing cluster with the same name before creation.

        Raises:
            FileNotFoundError: If kind_config.yaml cannot be located in candidate manifest paths.
        """
        name = cluster_name or self.config.cluster_name
        if self.cluster_exists(name):
            if recreate:
                log_info(f"Cluster '{name}' already exists, deleting for recreate...")
                self.delete_cluster(name)
            else:
                _LOGGER.debug("KinD cluster '%s' already exists. Reusing cluster context.", name)
                log_info(f"KinD cluster '{name}' already exists. Reusing cluster.")
                run_command(["kubectl", "config", "use-context", f"kind-{name}"])
                return

        kind_config = self._resolve_manifests_dir() / "kind_config.yaml"
        if not kind_config.is_file():
            raise FileNotFoundError(f"KinD cluster config not found at '{kind_config}'")

        log_info(f"=== [KinD] Provisioning cluster '{name}' using config '{kind_config}' ===")
        create_kind_cluster(name, kind_config)
        log_success(f"KinD cluster '{name}' is ready.")

    def _resolve_adc_file(self) -> Path:
        """Resolves the path to a valid Google Application Default Credentials (ADC) JSON file.

        Attempts resolution in the following order:
        1. Explicit GOOGLE_APPLICATION_CREDENTIALS environment variable.
        2. Standard gcloud ADC path (~/.config/gcloud/application_default_credentials.json).
        3. Ephemeral mock credentials file when SPANNER_EMULATOR_HOST is set.

        Returns:
            Absolute Path to the resolved credentials JSON file.

        Raises:
            FileNotFoundError: If no valid ADC file can be found and no emulator is active.
        """
        resolved = resolve_adc_file(
            self.temp_dir,
            allow_dummy="SPANNER_EMULATOR_HOST" in os.environ,
            temp_dir_mode=_DEV_TEMP_DIR_MODE,
        )
        return Path(resolved).resolve()

    def _ensure_gcp_sa_secret(self, ctx: str, adc_file: Path) -> None:
        """Creates GCP SA credentials secret 'gcp-sa-key'."""
        log_info("Creating GCP SA credentials secret 'gcp-sa-key'...")
        self._apply_secret_generic("gcp-sa-key", ["xmc"], files=[f"key.json={adc_file}"], ctx=ctx)

    def _ensure_backend_oauth_secrets(self, ctx: str) -> None:
        """Creates backend OAuth secrets 'backend-oauth-secrets'."""
        log_info("Creating backend OAuth secrets 'backend-oauth-secrets'...")
        self._apply_secret_generic(
            "backend-oauth-secrets",
            ["xmc"],
            literals=[
                f"jwt-secret={DEFAULT_JWT_SECRET}",
                f"client-secret={DEFAULT_OAUTH_CLIENT_SECRET}",
            ],
            ctx=ctx,
        )

    def _ensure_validation_tls_secret(self, ctx: str) -> None:
        """Generates self-signed TLS certificates for 'validation-secret'."""
        log_info("Generating self-signed TLS certificates for 'validation-secret'...")
        tls_key, tls_crt = generate_self_signed_tls_cert(
            self.temp_dir,
            key_name="dev-validation.key",
            crt_name="dev-validation.crt",
            subject="/CN=xmc-dev-signer",
            san_ext=_DEV_TLS_SAN_EXT,
            key_mode=_DEV_TLS_KEY_MODE,
        )
        self._apply_secret_generic(
            "validation-secret",
            ["xmc"],
            files=[f"tls.key={tls_key}", f"tls.crt={tls_crt}"],
            ctx=ctx,
        )

    def ensure_secrets(self, cluster_name: str | None = None) -> None:
        """Provisions required Kubernetes secrets in the local KinD cluster.

        Injects:
        - gcp-sa-key: Host ADC credentials for Cloud Spanner access.
        - backend-oauth-secrets: Development JWT signing secret and OAuth client secret.
        - validation-secret: Self-signed TLS private key and certificate for admission webhooks.

        Secret/redis-secret is owned and provisioned by Helm (deploy/helm/templates/ess/redis.yaml)
        rather than pre-created here.

        Args:
            cluster_name: Optional KinD cluster name; defaults to config.cluster_name.
        """
        name = cluster_name or self.config.cluster_name
        ctx = f"kind-{name}"
        log_info("=== [KinD] Configuring Kubernetes secrets in 'xmc' namespace ===")
        self.temp_dir.mkdir(parents=True, exist_ok=True)
        self.temp_dir.chmod(_DEV_TEMP_DIR_MODE)
        adc_file = self._resolve_adc_file()

        self._ensure_gcp_sa_secret(ctx, adc_file)
        self._ensure_backend_oauth_secrets(ctx)
        self._ensure_validation_tls_secret(ctx)
        if self.config.remote_k8s_context:
            self._ensure_remote_k8s_secret(ctx)
        log_success("Kubernetes secrets successfully configured.")

    def _ensure_remote_k8s_secret(self, ctx: str) -> None:
        """Configures remote Kubernetes cluster credentials secret in KinD."""
        from tools.dev_env.remote_k8s_manager import setup_remote_k8s_secret

        setup_remote_k8s_secret(
            kind_context=ctx,
            remote_context=self.config.remote_k8s_context,
            remote_namespace=self.config.remote_k8s_namespace,
            target_namespace="xmc",
            service_account=self.config.remote_k8s_service_account,
            secret_name="remote-k8s-config",
        )

    def create_secrets(self, cluster_name: str | None = None) -> None:
        """Alias for ensure_secrets."""
        self.ensure_secrets(cluster_name)

    def _apply_secret_generic(
        self,
        name: str,
        namespaces: list[str],
        files: list[str] | None = None,
        literals: list[str] | None = None,
        ctx: str | None = None,
    ) -> None:
        """Applies a generic Kubernetes secret across specified namespaces idempotently.

        Deletes any pre-existing secret with the same name before recreating it
        to guarantee clean, idempotent state across multiple bootstrap invocations.

        Args:
            name: Secret resource name in Kubernetes.
            namespaces: Target Kubernetes namespaces where the secret should be created.
            files: Optional key=path file mappings for secret data (--from-file).
            literals: Optional key=value literal pairs for secret data (--from-literal).
            ctx: Optional kubectl context override; defaults to self.kube_context.

        Raises:
            RuntimeError: If secret creation fails in any specified namespace.
        """
        target_ctx = ctx or self.kube_context
        for ns in namespaces:
            try:
                apply_generic_secret(
                    name,
                    ns,
                    files=files or (),
                    literals=literals or (),
                    context=target_ctx,
                    replace=True,
                )
            except subprocess.CalledProcessError:
                raise RuntimeError(
                    f"Failed to create secret '{name}' in namespace '{ns}'"
                ) from None

    def apply_manifests(self, cluster_name: str | None = None) -> None:
        """Applies supporting infrastructure manifests and installs upstream controllers.

        Discovers and applies local infrastructure definitions:
        - redis.yaml: Local Redis cache instance.
        - dex.yaml: Local Dex OIDC authentication provider.
        - gateway_proxy.yaml: Local NGINX reverse-proxy routing UI and API traffic.

        Then installs the pinned upstream JobSet and Kueue controllers (with full CRDs
        and webhook CA bundles) via ControllerInstaller.

        Args:
            cluster_name: Optional KinD cluster name; defaults to config.cluster_name.

        Raises:
            FileNotFoundError: If any required manifest is missing from candidate dirs.
            ValueError: If kubectl apply fails during manifest installation.
        """
        name = cluster_name or self.config.cluster_name
        ctx = f"kind-{name}"
        log_info("=== [KinD] Applying supporting infrastructure manifests ===")
        manifests_dir = self._resolve_manifests_dir()
        candidate_dirs = list(dict.fromkeys([manifests_dir, *self.manifest_candidate_dirs]))
        resolved_paths: list[Path] = []
        for mf in DEFAULT_SUPPORT_MANIFESTS:
            file_path = next((d / mf for d in candidate_dirs if (d / mf).is_file()), None)
            if file_path is None:
                raise FileNotFoundError(
                    f"Required manifest '{mf}' not found in any candidate directories: "
                    f"{candidate_dirs}"
                )
            resolved_paths.append(file_path)

        _LOGGER.debug("Applying support manifests: %s", DEFAULT_SUPPORT_MANIFESTS)
        try:
            apply_k8s_manifests(resolved_paths, context=ctx)
        except subprocess.CalledProcessError as e:
            raise ValueError(f"Failed to apply supporting manifests: {e}") from None

        log_info("=== [KinD] Installing pinned upstream JobSet and Kueue controllers ===")
        ControllerInstaller.for_cluster(name, self.repo_root).install_all()
        log_success("Supporting manifests and upstream controllers applied.")

    def check_endpoint_health(self, url: str) -> bool:
        """Performs an HTTP GET probe against a local service endpoint.

        Sends a lightweight HTTP GET request with a short 3-second timeout and
        a custom User-Agent header to verify service responsiveness.

        Args:
            url: The HTTP/HTTPS endpoint URL to probe.

        Returns:
            True if the endpoint returns an HTTP 2xx status code; False otherwise.
        """
        try:
            req = urllib.request.Request(url, headers={"User-Agent": "XMC-DevEnv"})
            with urllib.request.urlopen(req, timeout=3) as resp:
                is_healthy = bool(200 <= resp.status < 300)
                _LOGGER.debug("Pinging health endpoint '%s' -> %s", url, is_healthy)
                return is_healthy
        except (urllib.error.URLError, TimeoutError, OSError) as e:
            _LOGGER.debug("Health endpoint '%s' check failed: %s", url, e)
            return False

    def get_status(self, cluster_name: str | None = None) -> dict[str, Any]:
        """Inspects and returns the operational status of the KinD development cluster.

        Checks cluster existence, fetches wide pod tables across 'xmc' and 'dex'
        namespaces, probes local Gateway Proxy and Dex health endpoints, and
        prints human-readable summary diagnostics to stdout.

        Args:
            cluster_name: Optional KinD cluster name; defaults to config.cluster_name.

        Returns:
            Dictionary containing 'cluster_name', 'running' boolean, 'pods' mapping
            by namespace, and 'health' endpoint status mapping.
        """
        name = cluster_name or self.config.cluster_name
        ctx = f"kind-{name}"
        cluster_exists = self.cluster_exists(name)
        log_info(f"=== [Status] KinD Cluster: '{name}' ===")
        if not cluster_exists:
            log_info(f"Cluster Status: NOT RUNNING (cluster '{name}' not found)")
            return {"cluster_name": name, "running": False, "pods": {}, "health": {}}

        log_info("Cluster Status: RUNNING")
        if self.config.remote_k8s_context:
            log_info(
                f"Mode: HYBRID (Workload Cluster: {self.config.remote_k8s_context}, "
                f"Namespace: {self.config.remote_k8s_namespace})"
            )
        pods_info: dict[str, str] = {}
        for ns in ["xmc", "dex"]:
            log_info(f"--- Pods in namespace '{ns}' ---")
            res = run_command(
                ["kubectl", "--context", ctx, "get", "pods", "-n", ns, "-o", "wide"],
                capture_output=True,
                check=False,
                log_cmd=False,
            )
            output = (
                res.stdout
                if res.returncode == 0 and res.stdout.strip()
                else (res.stderr or "No pods found.")
            )
            print(output)
            pods_info[ns] = output

        ui_health = self.check_endpoint_health("http://localhost:8080/healthz")
        dex_health = self.check_endpoint_health("http://localhost:5556/dex/healthz")
        log_info("--- Local Endpoint Health ---")
        log_info(
            f"  • Gateway / UI (http://localhost:8080): {'HEALTHY' if ui_health else 'UNREACHABLE'}"
        )
        log_info(
            f"  • Dex OIDC (http://localhost:5556):     {'HEALTHY' if dex_health else 'UNREACHABLE'}"
        )

        return {
            "cluster_name": name,
            "running": True,
            "pods": pods_info,
            "health": {"ui": ui_health, "dex": dex_health},
        }

    def stream_logs(
        self,
        service_name: str | None = None,
        cluster_name: str | None = None,
        lines: int | None = None,
        follow: bool = False,
        namespace: str = "xmc",
    ) -> None:
        """Streams or tails container stdout/stderr logs from the local KinD cluster.

        Resolves service aliases (e.g. 'ess' -> 'experiment-state-server',
        'xid' -> 'xid-service') to match Kubernetes app labels, applies line limits
        or live streaming (-f), and handles user interrupts gracefully.

        Args:
            service_name: Optional target service name or alias (e.g. 'ess', 'ui').
                If omitted, logs across all services with an 'app' label are streamed.
            cluster_name: Optional KinD cluster name; defaults to config.cluster_name.
            lines: Optional number of historical log lines to tail (defaults to 100).
            follow: When True, streams logs continuously in real time.
            namespace: Target Kubernetes namespace (default: 'xmc').
        """
        name = cluster_name or self.config.cluster_name
        if not self.cluster_exists(name):
            log_error(f"Cluster '{name}' is not running.")
            return

        ctx = f"kind-{name}"
        cmd = ["kubectl", "--context", ctx, "logs", "-n", namespace]
        if service_name:
            svc_label = service_name.replace("_", "-")
            if svc_label == "ess":
                svc_label = "experiment-state-server"
            elif svc_label == "xid":
                svc_label = "xid-service"
            cmd.extend(["-l", f"app={svc_label}", "--all-containers=true"])
        else:
            cmd.extend(["--all-containers=true", "-l", "app"])

        if lines is not None:
            cmd.append(f"--tail={lines}")
        elif not follow:
            cmd.append("--tail=100")

        if follow:
            cmd.append("-f")

        log_info(
            f"Streaming logs {'for ' + service_name if service_name else 'all services'} (namespace: '{namespace}')..."
        )
        try:
            run_command(cmd, check=False)
        except KeyboardInterrupt:
            log_info("Log streaming stopped by user.")

    def delete_cluster(self, cluster_name: str | None = None) -> None:
        """Deletes the local KinD development cluster."""
        name = cluster_name or self.config.cluster_name
        if not self.cluster_exists(name):
            log_info(f"KinD cluster '{name}' does not exist.")
            return

        log_info(f"=== [KinD] Deleting cluster '{name}' ===")
        delete_kind_cluster(name, temp_dir=self.temp_dir, check=True, timeout=None)
        log_success(f"KinD cluster '{name}' deleted.")
