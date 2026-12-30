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

"""Cloud Spanner database lifecycle and schema migration manager for local dev."""

from __future__ import annotations

import concurrent.futures
import logging
from pathlib import Path

from test.e2e.lib.spanner import (
    SPANNER_SCHEMAS,
    apply_database_migration,
    build_spanner_prerequisites,
    create_database,
    drop_databases as spanner_drop_databases,
    get_migration_version as spanner_get_migration_version,
    init_migration_version,
    list_databases as spanner_list_databases,
    resolve_bazel_bin,
    resolve_migration_binary,
    resolve_proto_descriptor,
)
from tools.common.tool_utils import log_info, log_success
from tools.dev_env.config import LocalDevConfig

_LOGGER = logging.getLogger("xmc.dev_env.spanner")

_REPO_ROOT = Path(__file__).resolve().parent.parent.parent


class SpannerManager:
    """Manages Cloud Spanner database provisioning, migrations, and teardown."""

    def __init__(self, config: LocalDevConfig, repo_root: Path | None = None) -> None:
        """Initializes SpannerManager with development configuration."""
        self.config = config
        self.repo_root = repo_root or _REPO_ROOT
        self._cached_bazel_bin: str | None = None
        self._cached_mig_binary: str | None = None

    def _get_bazel_bin(self) -> str:
        """Resolves and caches the Bazel output bin directory."""
        if self._cached_bazel_bin is None:
            self._cached_bazel_bin = resolve_bazel_bin(str(self.repo_root))
        return self._cached_bazel_bin

    def _resolve_migration_binary(self) -> str | None:
        """Resolves and caches the compiled migrations binary when available."""
        if self._cached_mig_binary is None:
            self._cached_mig_binary = resolve_migration_binary(
                str(self.repo_root), bazel_bin=self._get_bazel_bin()
            )
        return self._cached_mig_binary

    def list_databases(self, instance: str | None = None) -> list[str]:
        """Lists existing database names on the configured Spanner instance."""
        target_instance = instance or self.config.spanner_instance
        _LOGGER.debug(
            "Listing databases on Spanner instance '%s' (project: '%s')",
            target_instance,
            self.config.project_id,
        )
        dbs = spanner_list_databases(self.config.project_id, target_instance, log_cmd=False)
        _LOGGER.debug("Found Spanner databases on instance '%s': %s", target_instance, dbs)
        return dbs

    def _build_prerequisites(self, *, include_migrations: bool = True) -> None:
        """Builds missing protobuf descriptor sets and migrations binary with Bazel."""
        log_info("Building Spanner prerequisites with Bazel...")
        build_spanner_prerequisites(
            str(self.repo_root),
            bazel_bin=self._get_bazel_bin(),
            include_migrations=include_migrations,
            mig_binary=self._resolve_migration_binary(),
        )

    def _create_database(
        self,
        instance: str,
        db_name: str,
        ddl_file: str | None = None,
        proto_desc_file: str | None = None,
    ) -> None:
        """Creates a single Spanner database, applying schema DDL and descriptors if provided."""
        log_info(f"Creating Spanner database '{db_name}'...")
        create_database(
            self.config.project_id,
            instance,
            db_name,
            ddl_file=ddl_file,
            proto_desc_file=proto_desc_file,
            workspace_root=str(self.repo_root),
            require_files_exist=True,
        )

    def _init_migration_version(self, instance: str, db_name: str, mig_dir: str) -> None:
        """Initializes SchemaMigrations version tracking table for newly created database."""
        log_info(f"Initializing migration version tracking for '{db_name}' (dir: '{mig_dir}')...")
        init_migration_version(
            self.config.project_id,
            instance,
            db_name,
            mig_dir,
            str(self.repo_root),
            mig_binary=self._resolve_migration_binary(),
        )

    def _create_and_init_database(
        self,
        instance: str,
        db_name: str,
        ddl_file: str | None = None,
        proto_desc_file: str | None = None,
        mig_dir: str | None = None,
    ) -> None:
        """Creates a database and immediately stamps its schema migration version."""
        self._create_database(instance, db_name, ddl_file, proto_desc_file)
        if mig_dir:
            self._init_migration_version(instance, db_name, mig_dir)

    def ensure_databases_exist(
        self,
        instance: str | None = None,
        databases: list[tuple[str, str, str] | tuple[str, str, str, str]] | None = None,
    ) -> set[str]:
        """Ensures databases exist, provisioning missing ones with schema in a single batch."""
        target_instance = instance or self.config.spanner_instance
        existing_dbs = set(self.list_databases(instance=target_instance))

        db_targets = databases or [
            (
                getattr(self.config, f"{key}_database"),
                spec.ddl_file,
                resolve_proto_descriptor(
                    str(self.repo_root),
                    spec.proto_pkg,
                    spec.proto_descriptor,
                    bazel_bin=self._get_bazel_bin(),
                ),
                spec.migrations_dir,
            )
            for key, spec in SPANNER_SCHEMAS.items()
            if getattr(self.config, f"{key}_database", None)
        ]
        normalized_targets = [
            target if len(target) == 4 else (target[0], target[1], target[2], "")
            for target in db_targets
        ]
        missing_targets = [t for t in normalized_targets if t[0] not in existing_dbs]
        if not missing_targets:
            _LOGGER.debug("Required Spanner databases already exist: %s", existing_dbs)
            return set()

        missing_names = [t[0] for t in missing_targets]
        log_info(f"Provisioning missing Spanner databases: {', '.join(missing_names)}...")
        if any(t[2] or t[3] for t in missing_targets):
            self._build_prerequisites(include_migrations=any(t[3] for t in missing_targets))

        with concurrent.futures.ThreadPoolExecutor(max_workers=len(missing_targets)) as executor:
            futures = [
                executor.submit(
                    self._create_and_init_database, target_instance, db_name, ddl, proto, mig_dir
                )
                for db_name, ddl, proto, mig_dir in missing_targets
            ]
            for future in concurrent.futures.as_completed(futures):
                future.result()

        log_success(f"Spanner databases created: {', '.join(missing_names)}")
        return set(missing_names)

    def get_migration_version(
        self,
        instance: str | None = None,
        database: str = "",
        migrations_dir: str = "",
    ) -> tuple[int, bool]:
        """Inspects current database schema migration version."""
        target_instance = instance or self.config.spanner_instance
        return spanner_get_migration_version(
            self.config.project_id,
            target_instance,
            database,
            migrations_dir,
            str(self.repo_root),
            mig_binary=self._resolve_migration_binary(),
        )

    def apply_migrations(
        self,
        instance: str | None = None,
        database: str | None = None,
        migrations_dir: str | None = None,
        newly_created: set[str] | None = None,
        force: bool = False,
    ) -> None:
        """Executes database schema migrations for configured databases."""
        if database:
            if not migrations_dir:
                for key, spec in SPANNER_SCHEMAS.items():
                    if getattr(self.config, f"{key}_database", None) == database:
                        migrations_dir = spec.migrations_dir
                        break
            if not migrations_dir:
                raise ValueError(
                    f"Could not resolve migrations directory for database '{database}'"
                )
            targets = [(database, migrations_dir)]
        elif migrations_dir:
            raise ValueError("database must be specified if migrations_dir is specified")
        else:
            targets = [
                (getattr(self.config, f"{key}_database"), spec.migrations_dir)
                for key, spec in SPANNER_SCHEMAS.items()
                if getattr(self.config, f"{key}_database", None)
            ]

        if not force and not self.config.auto_migrate:
            _LOGGER.debug("Skipping schema migrations (auto_migrate is disabled).")
            return

        target_instance = instance or self.config.spanner_instance
        newly_created_set = newly_created or set()

        pending = [t for t in targets if t[0] and t[0] not in newly_created_set]
        if not pending:
            _LOGGER.debug("All Spanner databases are up to date (no pending migrations).")
            return

        log_info("Running Spanner schema migrations for existing databases...")
        mig_binary = self._resolve_migration_binary()
        for db_name, mig_dir in pending:
            log_info(f"Applying schema migrations for '{db_name}' (dir: '{mig_dir}')...")
            apply_database_migration(
                self.config.project_id,
                target_instance,
                db_name,
                mig_dir,
                str(self.repo_root),
                mig_binary=mig_binary,
            )
        log_success("All Spanner schema migrations applied successfully.")

    def setup(self) -> None:
        """Executes full Spanner setup: database creation and schema migrations."""
        log_info(
            f"=== [Spanner] Setting up databases on instance '{self.config.spanner_instance}' ==="
        )
        newly_created = self.ensure_databases_exist()
        self.apply_migrations(newly_created=newly_created)

    def drop_databases(
        self,
        instance: str | None = None,
        databases: list[str] | None = None,
    ) -> None:
        """Drops development databases in parallel."""
        target_instance = instance or self.config.spanner_instance
        target_dbs = databases or [
            db for db in [self.config.ess_database, self.config.xid_database] if db
        ]
        if not target_dbs:
            return

        log_info(
            f"=== [Spanner] Dropping databases on instance '{target_instance}': {', '.join(target_dbs)} ==="
        )
        spanner_drop_databases(
            self.config.project_id,
            target_instance,
            target_dbs,
            check=True,
            timeout=None,
            stoppable=True,
        )
        log_success(f"Spanner databases deleted: {', '.join(target_dbs)}")
