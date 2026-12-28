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

"""KinD cluster bootstrap, certificates, secrets, and lifecycle management."""

from __future__ import annotations

import logging
import os
import shutil
import string
from collections.abc import Sequence
from pathlib import Path

from test.e2e.lib.command import TEARDOWN_TIMEOUT_SECONDS, run_cmd
from test.e2e.lib.config import DatabaseBackend, E2EConfig

logger = logging.getLogger("xmc_e2e_runner")

DEFAULT_SUPPORT_MANIFESTS: tuple[str, ...] = (
    "redis.yaml",
    "dex.yaml",
    "gateway_proxy.yaml",
)
DEFAULT_JWT_SECRET = "e2e-development-secret-must-be-at-least-32-chars-long"
DEFAULT_OAUTH_CLIENT_SECRET = "xmc-client-secret"


def cluster_exists(cluster_name: str, *, kind_bin: str = "kind") -> bool:
    """Checks if a KinD cluster with the given name exists."""
    res = run_cmd(
        [kind_bin, "get", "clusters"],
        capture_output=True,
        check=False,
    )
    if res.returncode != 0:
        return False
    clusters = [line.strip() for line in (res.stdout or "").splitlines() if line.strip()]
    return cluster_name in clusters


def create_kind_cluster(
    cluster_name: str,
    kind_config: str | os.PathLike[str],
    *,
    kind_bin: str = "kind",
    node_image: str | None = None,
    ensure_namespace: bool = False,
) -> None:
    """Provisions a KinD cluster, selects its kube-context, and creates the 'xmc' namespace."""
    base_cmd = [
        kind_bin,
        "create",
        "cluster",
        "--name",
        cluster_name,
        f"--config={os.fspath(kind_config)}",
    ]
    if node_image:
        logger.info("Attempting cluster creation with custom KinD node image: %s", node_image)
        try:
            run_cmd([*base_cmd, f"--image={node_image}"])
        except Exception as exc:
            logger.warning(
                "Custom KinD node image %s failed to load (%s). Cleaning up stale cluster state "
                "and falling back to upstream default...",
                node_image,
                exc,
            )
            run_cmd([kind_bin, "delete", "cluster", "--name", cluster_name], check=False)
            run_cmd(base_cmd)
    else:
        run_cmd(base_cmd)

    context = f"kind-{cluster_name}"
    run_cmd(["kubectl", "config", "use-context", context])
    logger.info("Creating namespace 'xmc'...")
    if not ensure_namespace:
        run_cmd(["kubectl", "create", "namespace", "xmc"])
        return

    res = run_cmd(
        ["kubectl", "--context", context, "get", "namespace", "xmc"],
        check=False,
        capture_output=True,
    )
    if res.returncode != 0:
        run_cmd(["kubectl", "--context", context, "create", "namespace", "xmc"])


def resolve_adc_file(
    temp_dir: str | os.PathLike[str],
    *,
    allow_dummy: bool = False,
    temp_dir_mode: int | None = None,
) -> str:
    """Resolves and validates GCP Application Default Credentials (ADC) JSON path."""
    adc_file = os.environ.get("GOOGLE_APPLICATION_CREDENTIALS") or str(
        Path.home() / ".config" / "gcloud" / "application_default_credentials.json"
    )
    if os.path.isfile(adc_file):
        return adc_file

    if allow_dummy:
        temp_path = os.fspath(temp_dir)
        os.makedirs(temp_path, exist_ok=True)
        if temp_dir_mode is not None:
            os.chmod(temp_path, temp_dir_mode)
        dummy_path = os.path.join(temp_path, "dummy-credentials.json")
        if not os.path.exists(dummy_path):
            with open(dummy_path, "w", encoding="utf-8") as f:
                f.write('{"type": "service_account", "project_id": "dummy"}')
        return dummy_path

    raise FileNotFoundError(
        f"GCP credentials file not found at '{adc_file}'. "
        "A valid credentials file is required to create the 'gcp-sa-key' secret "
        "for Spanner access in the KinD cluster."
    )


def generate_self_signed_tls_cert(
    temp_dir: str | os.PathLike[str],
    *,
    key_name: str,
    crt_name: str,
    subject: str,
    san_ext: str | None = None,
    key_mode: int | None = None,
) -> tuple[str, str]:
    """Generates a 2048-bit RSA self-signed TLS key and certificate if absent."""
    temp_path = os.fspath(temp_dir)
    os.makedirs(temp_path, exist_ok=True)
    tls_key_path = os.path.join(temp_path, key_name)
    tls_crt_path = os.path.join(temp_path, crt_name)
    if not os.path.exists(tls_key_path) or not os.path.exists(tls_crt_path):
        run_cmd(
            [
                "openssl",
                "genpkey",
                "-algorithm",
                "RSA",
                "-out",
                tls_key_path,
                "-pkeyopt",
                "rsa_keygen_bits:2048",
            ]
        )
        if key_mode is not None and os.path.exists(tls_key_path):
            os.chmod(tls_key_path, key_mode)
        req_cmd = [
            "openssl",
            "req",
            "-new",
            "-x509",
            "-key",
            tls_key_path,
            "-out",
            tls_crt_path,
            "-days",
            "365",
            "-subj",
            subject,
        ]
        if san_ext:
            req_cmd.extend(["-addext", san_ext])
        run_cmd(req_cmd)
    return tls_key_path, tls_crt_path


def apply_generic_secret(
    name: str,
    namespace: str,
    *,
    files: Sequence[str] = (),
    literals: Sequence[str] = (),
    context: str | None = None,
    replace: bool = False,
) -> None:
    """Creates (or idempotently replaces) a generic Kubernetes Secret."""
    ctx_args = ["--context", context] if context else []
    if replace:
        run_cmd(
            ["kubectl", *ctx_args, "delete", "secret", name, "-n", namespace, "--ignore-not-found"],
            check=False,
        )
    create_cmd = ["kubectl", *ctx_args, "create", "secret", "generic", name, "-n", namespace]
    create_cmd.extend(f"--from-file={item}" for item in files)
    create_cmd.extend(f"--from-literal={item}" for item in literals)
    run_cmd(create_cmd)


def apply_manifests(
    manifest_paths: Sequence[str | os.PathLike[str]],
    *,
    context: str | None = None,
) -> None:
    """Applies Kubernetes manifest files in a single batched kubectl apply invocation."""
    ctx_args = ["--context", context] if context else []
    cmd = ["kubectl", *ctx_args, "apply"]
    for path in manifest_paths:
        cmd.extend(["-f", os.fspath(path)])
    run_cmd(cmd)


def load_docker_images(
    cluster_name: str,
    images: Sequence[str],
    *,
    kind_bin: str = "kind",
    timeout: float | None = 300.0,
) -> None:
    """Loads Docker images into KinD nodes in a single batch."""
    if not images:
        return
    logger.info(
        "=== [KinD] Loading %d container images into cluster in a single batch ===",
        len(images),
    )
    run_cmd(
        [kind_bin, "load", "docker-image", *images, "--name", cluster_name],
        timeout=timeout,
    )


def delete_kind_cluster(
    cluster_name: str,
    *,
    kind_bin: str = "kind",
    temp_dir: str | os.PathLike[str] | None = None,
    check: bool = False,
    timeout: float | None = TEARDOWN_TIMEOUT_SECONDS,
    stoppable: bool = True,
) -> None:
    """Deletes a KinD cluster and cleans up its temporary directory."""
    try:
        logger.info("=== [KinD] Deleting cluster %s ===", cluster_name)
        run_cmd(
            [kind_bin, "delete", "cluster", "--name", cluster_name],
            check=check,
            timeout=timeout,
            stoppable=stoppable,
        )
    finally:
        if temp_dir is not None:
            shutil.rmtree(os.fspath(temp_dir), ignore_errors=True)


class KindClusterManager:
    """Manages ephemeral Kubernetes in Docker (KinD) cluster."""

    def __init__(self, config: E2EConfig) -> None:
        self.cfg = config

    def exists(self) -> bool:
        """Checks if the configured KinD cluster exists."""
        return cluster_exists(self.cfg.cluster_name, kind_bin=self.cfg.kind_bin)

    def setup(self) -> None:
        """Creates KinD cluster and applies manifests.

        Raises:
            FileNotFoundError: If GOOGLE_APPLICATION_CREDENTIALS or default ADC file is missing.
        """
        logger.info("=== [KinD] Provisioning cluster %s ===", self.cfg.cluster_name)
        if self.exists():
            logger.info(
                "Cluster %s already exists, deleting first...",
                self.cfg.cluster_name,
            )
            run_cmd(
                [self.cfg.kind_bin, "delete", "cluster", "--name", self.cfg.cluster_name],
                check=False,
            )

        self._create_cluster()
        os.makedirs(self.cfg.temp_dir, exist_ok=True)
        adc_file = self._resolve_adc_file()
        self._create_secrets(adc_file)
        self._generate_tls_secret()
        self._apply_manifests()

    def _create_cluster(self) -> None:
        """Provisions KinD cluster and configures kubectl context."""
        kind_config = os.path.join(
            self.cfg.workspace_root, "test", "e2e", "manifests", "kind_config.yaml"
        )
        create_kind_cluster(
            self.cfg.cluster_name,
            kind_config,
            kind_bin=self.cfg.kind_bin,
            node_image=self.cfg.kind_node_image,
        )

    def _resolve_adc_file(self) -> str:
        """Resolves and validates GCP application default credentials path."""
        return resolve_adc_file(
            self.cfg.temp_dir,
            allow_dummy=(
                "SPANNER_EMULATOR_HOST" in os.environ
                or self.cfg.db_backend == DatabaseBackend.POSTGRES
            ),
        )

    def _create_secrets(self, adc_file: str) -> None:
        """Creates GCP service account and backend OAuth secrets in Kubernetes."""
        logger.info("Creating GCP service account and backend secrets...")
        apply_generic_secret("gcp-sa-key", "xmc", files=[f"key.json={adc_file}"])
        apply_generic_secret(
            "backend-oauth-secrets",
            "xmc",
            files=[f"key.json={adc_file}"],
            literals=[
                f"jwt-secret={DEFAULT_JWT_SECRET}",
                f"client-secret={DEFAULT_OAUTH_CLIENT_SECRET}",
            ],
        )

    def _generate_tls_secret(self) -> None:
        """Generates self-signed TLS certificates and creates validation-secret."""
        tls_key_path, tls_crt_path = generate_self_signed_tls_cert(
            self.cfg.temp_dir,
            key_name="e2e-validation.key",
            crt_name="e2e-validation.crt",
            subject="/CN=xmc-e2e-signer",
        )
        apply_generic_secret(
            "validation-secret",
            "xmc",
            files=[f"tls.key={tls_key_path}", f"tls.crt={tls_crt_path}"],
        )

    def _render_postgres_manifest(self, manifests_dir: str) -> str:
        """Renders postgres.yaml with the configured PostgreSQL settings into temp_dir."""
        template_path = os.path.join(manifests_dir, "postgres.yaml")
        with open(template_path, encoding="utf-8") as f:
            rendered = string.Template(f.read()).substitute(
                POSTGRES_PORT=str(self.cfg.postgres.port),
                POSTGRES_USER=self.cfg.postgres.user,
                POSTGRES_PASSWORD=self.cfg.postgres.password,
                POSTGRES_ESS_DATABASE=self.cfg.ess_db,
                POSTGRES_XID_DATABASE=self.cfg.xid_db,
            )
        os.makedirs(self.cfg.temp_dir, exist_ok=True)
        output_path = os.path.join(self.cfg.temp_dir, "postgres.yaml")
        with open(output_path, "w", encoding="utf-8") as f:
            f.write(rendered)
        return output_path

    def _apply_manifests(self) -> None:
        """Applies Redis, Dex OIDC, Gateway Proxy, and optional Postgres manifests."""
        manifests_dir = os.path.join(self.cfg.workspace_root, "test", "e2e", "manifests")
        manifest_paths = [os.path.join(manifests_dir, name) for name in DEFAULT_SUPPORT_MANIFESTS]
        if self.cfg.db_backend == DatabaseBackend.POSTGRES:
            manifest_paths.append(self._render_postgres_manifest(manifests_dir))
        logger.info(
            "Applying manifests: %s...", ", ".join(os.path.basename(p) for p in manifest_paths)
        )
        apply_manifests(manifest_paths)

    def wait_for_postgres(self) -> None:
        """Waits for the in-KinD PostgreSQL deployment to finish rolling out."""
        logger.info("=== [Postgres] Waiting for in-KinD PostgreSQL to become Ready ===")
        run_cmd(
            [
                "kubectl",
                "--context",
                self.cfg.kube_context,
                "rollout",
                "status",
                "deployment/postgres",
                "-n",
                "xmc",
                "--timeout=180s",
            ]
        )

    def load_images(self, images: list[str]) -> None:
        """Loads Docker images into KinD nodes in a single batch."""
        load_docker_images(self.cfg.cluster_name, images, kind_bin=self.cfg.kind_bin)

    def teardown(self) -> None:
        """Deletes the KinD cluster and the temporary directory, best effort.

        The delete runs without first checking whether the cluster exists: ``kind delete
        cluster`` succeeds for a missing cluster, whereas a check that flakes or times out
        would skip the cleanup.
        """
        if self.cfg.keep_cluster:
            return
        try:
            delete_kind_cluster(
                self.cfg.cluster_name,
                kind_bin=self.cfg.kind_bin,
                temp_dir=self.cfg.temp_dir,
                check=False,
                timeout=TEARDOWN_TIMEOUT_SECONDS,
                stoppable=False,
            )
        except Exception as e:
            logger.warning("Failed to safely teardown KinD cluster: %s", e)
