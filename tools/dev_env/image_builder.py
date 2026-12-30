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

"""Parallel container image building via Bazel and Docker/KinD loading.

Note on OCI Image Build Architecture:
- `tools/common/build_oci.py`: Low-level tool invoked inside Bazel genrules (`//:oci.bzl`)
  to package a single cross-compiled Go binary into an OCI container `.tar` archive.
- `tools/dev_env/image_builder.py`: High-level dev orchestrator that executes a single
  concurrent `bazel build` across multiple service targets in parallel (which triggers
  `build_oci.py` under the hood), discovers output tarballs in `bazel-bin/`, loads them into
  the host Docker daemon, and injects them concurrently into KinD cluster nodes.
"""

from __future__ import annotations

import logging
from pathlib import Path

from test.e2e.lib.image_builder import (
    build_and_load_service_images,
    resolve_service_specs,
    resolve_tarball_path,
)
from test.e2e.lib.kind import load_docker_images
from tools.common.tool_utils import log_info, log_success
from tools.dev_env.config import LocalDevConfig

_LOGGER = logging.getLogger("xmc.dev_env.image_builder")

_REPO_ROOT = Path(__file__).resolve().parent.parent.parent
_POSTGRES_MIGRATOR_PACKAGE = "internal/storage/postgres/migrations"


def discover_buildable_services(repo_root: Path | None = None) -> list[str]:
    """Discovers all buildable services with OCI tarball targets in cmd/*/BUILD.bazel.

    Scans the `cmd/` directory tree for subpackages containing a `BUILD.bazel` or `BUILD`
    file that defines an OCI image target via `oci_image_for_service` or `_image_tarball`.

    Args:
        repo_root: Optional repository root path. Defaults to repository root.

    Returns:
        Sorted list of buildable service names (e.g. ['actuator', 'reconciler', 'ui', ...]).
    """
    root = repo_root or _REPO_ROOT
    cmd_dir = root / "cmd"
    if not cmd_dir.is_dir():
        return []

    services: list[str] = []
    for entry in sorted(cmd_dir.iterdir()):
        if not entry.is_dir():
            continue
        build_file = entry / "BUILD.bazel"
        if not build_file.is_file():
            build_file = entry / "BUILD"
        if not build_file.is_file():
            continue
        try:
            content = build_file.read_text(encoding="utf-8")
        except OSError as e:
            _LOGGER.debug("Could not read build file %s: %s", build_file, e)
            continue

        if "oci_image_for_service" in content or "_image_tarball" in content:
            services.append(entry.name)

    migrator_build = root / _POSTGRES_MIGRATOR_PACKAGE / "BUILD.bazel"
    if migrator_build.is_file():
        services.append("postgres_migrator")
    return sorted(services)


class ImageBuilder:
    """Builds OCI container images with Bazel and loads them into Docker and KinD."""

    def __init__(self, config: LocalDevConfig, repo_root: Path | None = None) -> None:
        """Initializes ImageBuilder with local dev environment configuration.

        Args:
            config: Local development environment configuration settings.
            repo_root: Optional repository root path for executing Bazel commands.
        """
        self.config = config
        self.repo_root = repo_root or _REPO_ROOT

    def get_service_specs(
        self,
        services: list[str] | None = None,
    ) -> list[tuple[str, str, str]]:
        """Resolves Bazel package, tarball target, and image tag specifications.

        Derives build parameters using the standard repository convention:
        - Bazel package: `cmd/{service}` (or `internal/storage/postgres/migrations` for `postgres_migrator`)
        - Bazel target: `{service}_image_tarball`
        - Docker tag: `ui-image:latest` for `ui`, otherwise `{service.lower()}_image:latest`

        Deduplicates service names while preserving order and validates that
        service names contain only safe alphanumeric and dash/underscore characters.

        Args:
            services: Optional list of service names. If None, defaults to
                self.config.enabled_services. If `["all"]`, discovers all
                buildable services in the repository.

        Returns:
            List of tuples: (bazel_package, bazel_target, docker_image_tag).

        Raises:
            ValueError: If any service name contains invalid characters.
        """
        if services == ["all"]:
            active_services = discover_buildable_services(self.repo_root)
        elif services is None:
            active_services = self.config.enabled_services
        else:
            active_services = services
        return resolve_service_specs(active_services)

    def _resolve_tarball_path(self, bazel_bin: Path, pkg: str, target: str) -> Path:
        """Resolves path to the built image tarball under bazel-bin or bazel-out fallback.

        Args:
            bazel_bin: Path to resolved bazel-bin directory.
            pkg: Bazel package path relative to repo root (e.g. 'cmd/ui').
            target: Bazel tarball target name (e.g. 'ui_image_tarball').

        Returns:
            Path to the existing tarball file.

        Raises:
            FileNotFoundError: If the tarball cannot be found under bazel-bin or bazel-out.
        """
        return resolve_tarball_path(bazel_bin, pkg, target, workspace_root=self.repo_root)

    def build_images(
        self,
        services: list[str] | None = None,
        skip_build: bool = False,
    ) -> list[str]:
        """Builds container image tarballs in parallel via Bazel and loads them into Docker.

        Executes `bazel build //pkg:target` across all resolved targets in a single
        concurrent invocation to leverage Bazel's multi-core dependency graph.
        Locates generated `.tar` artifacts in the `bazel-bin` output tree and loads
        each into the local Docker daemon.

        Args:
            services: Optional list of specific services to build.
            skip_build: If True, bypasses Bazel compilation and returns expected image tags.

        Returns:
            List of Docker image tags built and loaded into the Docker daemon.

        Raises:
            RuntimeError: If bazel-bin directory resolution fails.
        """
        specs = self.get_service_specs(services)
        if not specs:
            log_info("No service images specified or enabled to build.")
            return []

        image_tags = [tag for _, _, tag in specs]
        if skip_build:
            log_info("Skipping container image build (--skip-build specified).")
            return image_tags

        log_info(f"=== [Bazel] Building {len(specs)} container images in parallel ===")
        built_tags = build_and_load_service_images(
            specs,
            self.repo_root,
            parallel_load=True,
        )
        log_success(f"Successfully built and loaded {len(built_tags)} container images.")
        return built_tags

    def load_images_into_kind(self, image_tags: list[str]) -> None:
        """Loads container images from the host Docker daemon directly into KinD cluster nodes.

        Uses `kind load docker-image` to transfer image layers into the containerd
        runtime of the KinD node containers, eliminating the need for an external OCI registry.

        Args:
            image_tags: List of Docker image tags to import into the KinD cluster.
        """
        if not image_tags:
            _LOGGER.debug("No container image tags provided to load into KinD.")
            return

        _LOGGER.debug(
            "Loading %d images into KinD cluster '%s': %s",
            len(image_tags),
            self.config.cluster_name,
            image_tags,
        )

        log_info(
            f"=== [KinD] Loading {len(image_tags)} container images into cluster "
            f"'{self.config.cluster_name}' ==="
        )
        load_docker_images(self.config.cluster_name, image_tags)
        log_success("Container images loaded into KinD cluster.")

    def build_and_load_into_kind(
        self,
        services: list[str] | None = None,
        skip_build: bool = False,
    ) -> list[str]:
        """Builds container images in parallel and loads them into KinD cluster nodes.

        Args:
            services: Optional list of specific services to build.
            skip_build: If True, skips compiling and only loads existing images.

        Returns:
            List of Docker image tags built and loaded.
        """
        image_tags = self.build_images(services=services, skip_build=skip_build)
        self.load_images_into_kind(image_tags)
        return image_tags
