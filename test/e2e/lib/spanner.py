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

"""Live Cloud Spanner database provisioning, schema migrations, and cleanup."""

from __future__ import annotations

import concurrent.futures
import contextlib
import dataclasses
import functools
import logging
import os
import re
import subprocess
import threading
import time
from collections.abc import Iterator, Sequence

from test.e2e.lib import cancellation
from test.e2e.lib.command import TEARDOWN_TIMEOUT_SECONDS, run_cmd
from test.e2e.lib.config import E2EConfig
from test.e2e.lib.spanner_retry import (
    RetryBudget,
    is_already_exists_error,
    run_with_transient_retry,
)

logger = logging.getLogger("xmc_e2e_runner")

# Database creation: 4 attempts with waits of 15, 30, and 60 s (each +-20%), every attempt
# bounded to 120 s and the whole loop to 240 s.
CREATE_DATABASE_RETRY = RetryBudget(
    max_attempts=4,
    base_delay_seconds=15,
    attempt_timeout_seconds=120,
    total_seconds=240,
    jitter_fraction=0.2,
)
# Migration version initialization: 3 attempts with waits of 5 and 10 s, every attempt bounded
# to 45 s and the whole loop to 90 s, so that a first attempt that times out still leaves 40 s
# for a retry, above the 30 s MIN_RETRY_ATTEMPT_SECONDS floor.
MIGRATION_INIT_RETRY = RetryBudget(
    max_attempts=3, base_delay_seconds=5, attempt_timeout_seconds=45, total_seconds=90
)
# How often a retried creation that found its database still being created polls its state.
_READY_POLL_SECONDS = 5

_SCHEMA_MIGRATIONS_DDL = (
    "\n\nCREATE TABLE SchemaMigrations (\n"
    "  Version INT64 NOT NULL,\n"
    "  Dirty BOOL NOT NULL,\n"
    ") PRIMARY KEY(Version);\n"
)

_PROTO_DESCRIPTOR_TARGETS: tuple[str, ...] = (
    "//api/protos/experiment:experiment_messages_descriptor",
    "//api/protos/xid:xid_messages_descriptor",
)
_MIGRATIONS_TARGET = "//internal/storage/spanner/migrations:migrations"
_BAZEL_RUN_LOCK = threading.Lock()


@dataclasses.dataclass(frozen=True)
class SpannerSchemaSpec:
    """Schema DDL, protobuf descriptor, and migrations metadata for a Spanner database."""

    ddl_file: str
    proto_pkg: str
    proto_descriptor: str
    migrations_dir: str

    @property
    def default_proto_path(self) -> str:
        """Returns the standard workspace-relative path to the compiled proto descriptor."""
        return os.path.join("bazel-bin", "api", "protos", self.proto_pkg, self.proto_descriptor)


SPANNER_SCHEMAS: dict[str, SpannerSchemaSpec] = {
    "ess": SpannerSchemaSpec(
        ddl_file="internal/storage/spanner/schema/ess-schema.sql",
        proto_pkg="experiment",
        proto_descriptor="experiment_messages_descriptor.pb",
        migrations_dir="ess",
    ),
    "xid": SpannerSchemaSpec(
        ddl_file="internal/storage/spanner/schema/xid-schema.sql",
        proto_pkg="xid",
        proto_descriptor="xid_messages_descriptor.pb",
        migrations_dir="xid",
    ),
}


@contextlib.contextmanager
def _hold_lock_within(lock: threading.Lock, timeout: float, cmd: list[str]) -> Iterator[float]:
    """Holds ``lock`` and yields the part of ``timeout`` left after waiting for it.

    Waiting for the lock counts against the timeout of the command that needs it, so that a
    command queued behind a concurrent one stays within its attempt and total time budgets.

    Args:
        lock: The lock to hold.
        timeout: Seconds for waiting for ``lock`` and running ``cmd`` together.
        cmd: The command that needs ``lock``, reported if the wait times out.

    Yields:
        The seconds left for running ``cmd``.

    Raises:
        subprocess.TimeoutExpired: If ``lock`` is not acquired within ``timeout``, which the
            retry loop treats as transient.
    """
    if timeout <= 0:
        raise subprocess.TimeoutExpired(
            cmd, timeout, stderr="Timeout budget exhausted before acquiring lock."
        )
    deadline = time.monotonic() + timeout
    if not lock.acquire(timeout=timeout):
        raise subprocess.TimeoutExpired(
            cmd, timeout, stderr="Timed out waiting for a lock held by a concurrent command."
        )
    try:
        yield deadline - time.monotonic()
    finally:
        lock.release()


def build_databases_cmd(project_id: str, instance: str, verb: str, *args: str) -> list[str]:
    """Builds a ``gcloud spanner databases <verb>`` command for ``project_id`` and ``instance``."""
    return [
        "gcloud",
        "spanner",
        "databases",
        verb,
        *args,
        f"--instance={instance}",
        f"--project={project_id}",
    ]


def list_databases(project_id: str, instance: str, *, log_cmd: bool = True) -> list[str]:
    """Lists database IDs on a Cloud Spanner instance (stripping resource path prefixes)."""
    cmd = [
        *build_databases_cmd(project_id, instance, "list"),
        "--format=value(NAME)",
    ]
    kwargs: dict[str, object] = {"capture_output": True, "check": True}
    if not log_cmd:
        kwargs["log_cmd"] = False
    res = run_cmd(cmd, **kwargs)  # type: ignore[arg-type]
    return [line.strip().split("/")[-1] for line in (res.stdout or "").splitlines() if line.strip()]


def resolve_bazel_bin(workspace_root: str) -> str:
    """Resolves the actual bazel-bin directory path dynamically."""
    try:
        res = run_cmd(["bazel", "info", "bazel-bin"], cwd=workspace_root, capture_output=True)
        return res.stdout.strip()
    except Exception:
        return os.path.join(workspace_root, "bazel-bin")


def resolve_proto_descriptor(
    workspace_root: str,
    pkg: str,
    filename: str,
    *,
    bazel_bin: str | None = None,
) -> str:
    """Resolves path to a compiled protobuf descriptor file."""
    resolved_bin = bazel_bin or resolve_bazel_bin(workspace_root)
    candidates = [
        os.path.join(workspace_root, "bazel-bin", "api", "protos", pkg, filename),
        os.path.join(resolved_bin, "api", "protos", pkg, filename),
    ]
    for candidate in candidates:
        if os.path.isfile(candidate) and os.path.getsize(candidate) > 0:
            return candidate
    return candidates[0]


def resolve_migration_binary(
    workspace_root: str,
    *,
    bazel_bin: str | None = None,
) -> str | None:
    """Resolves path to the compiled Go migrations binary under bazel-bin."""
    resolved_bin = bazel_bin or resolve_bazel_bin(workspace_root)
    binary_names = ("migrations.exe", "migrations") if os.name == "nt" else ("migrations",)
    search_dirs = [
        os.path.join(workspace_root, "bazel-bin", "internal", "storage", "spanner", "migrations"),
        os.path.join(resolved_bin, "internal", "storage", "spanner", "migrations"),
    ]
    for mig_dir in search_dirs:
        for name in binary_names:
            mig_binary = os.path.join(mig_dir, "migrations_", name)
            if os.path.isfile(mig_binary) and os.access(mig_binary, os.X_OK):
                return mig_binary
        if os.path.isdir(mig_dir):
            for root, _, files in os.walk(mig_dir):
                for filename in files:
                    if filename in binary_names:
                        candidate = os.path.join(root, filename)
                        if os.path.isfile(candidate) and os.access(candidate, os.X_OK):
                            return candidate
    return None


def build_spanner_prerequisites(
    workspace_root: str,
    *,
    bazel_bin: str | None = None,
    include_migrations: bool = True,
    mig_binary: str | None = None,
) -> None:
    """Builds missing protobuf descriptor sets and migration binary via Bazel."""
    resolved_bin = bazel_bin or resolve_bazel_bin(workspace_root)
    targets: list[str] = []
    descriptors_valid = all(
        os.path.isfile(path) and os.path.getsize(path) > 0
        for spec in SPANNER_SCHEMAS.values()
        for path in (
            resolve_proto_descriptor(
                workspace_root, spec.proto_pkg, spec.proto_descriptor, bazel_bin=resolved_bin
            ),
        )
    )
    if not descriptors_valid:
        targets.extend(_PROTO_DESCRIPTOR_TARGETS)
    if include_migrations and not (
        mig_binary or resolve_migration_binary(workspace_root, bazel_bin=resolved_bin)
    ):
        targets.append(_MIGRATIONS_TARGET)

    if not targets:
        logger.info(
            "Protobuf descriptor sets and migration binary already built; skipping Bazel build."
        )
        return

    logger.info("Building prerequisites %s with Bazel...", targets)
    run_cmd(["bazel", "build", *targets], cwd=workspace_root)


def prepare_ddl_file(db_name: str, ddl_path: str, temp_dir: str) -> str:
    """Creates a temporary DDL file appending SchemaMigrations for fast single-batch init."""
    try:
        with open(ddl_path, encoding="utf-8") as handle:
            schema_sql = handle.read()
    except OSError:
        return ddl_path

    if "CREATE TABLE SchemaMigrations" in schema_sql:
        return ddl_path

    os.makedirs(temp_dir, exist_ok=True)
    combined_ddl_path = os.path.join(temp_dir, f"{db_name}-schema.sql")
    with open(combined_ddl_path, "w", encoding="utf-8") as handle:
        handle.write(schema_sql + _SCHEMA_MIGRATIONS_DDL)
    return combined_ddl_path


def _resolve_path(
    file_path: str,
    workspace_root: str,
    *,
    require_exists: bool = False,
    label: str = "File",
) -> str:
    """Resolves a workspace-relative path and optionally verifies it exists on disk."""
    resolved = (
        file_path
        if os.path.isabs(file_path) or not workspace_root
        else os.path.join(workspace_root, file_path)
    )
    if require_exists and not os.path.exists(resolved):
        raise FileNotFoundError(f"{label} not found: {resolved}")
    return resolved


def wait_until_database_ready(
    project_id: str,
    instance: str,
    db_name: str,
    timeout: float,
) -> None:
    """Polls the state of the database until it is READY, for at most ``timeout`` seconds.

    Raises:
        subprocess.TimeoutExpired: If the database is not READY in time, which the retry
            loop treats as transient.
        HarnessStoppedError: If the harness halts while polling.
    """
    describe_cmd = [
        *build_databases_cmd(project_id, instance, "describe", db_name),
        "--format=value(state)",
    ]
    deadline = time.monotonic() + timeout
    state = "unknown"
    while (remaining := deadline - time.monotonic()) > 0:
        res = run_cmd(describe_cmd, capture_output=True, check=False, timeout=remaining)
        state = res.stdout.strip() if res.returncode == 0 else "unknown"
        if state == "READY":
            return
        poll_seconds = min(_READY_POLL_SECONDS, max(0.0, deadline - time.monotonic()))
        cancellation.CONTROLLER.wait(poll_seconds)
    raise subprocess.TimeoutExpired(
        describe_cmd, timeout, stderr=f"Spanner database {db_name} is {state}, not READY."
    )


def _create_database_once(
    project_id: str,
    instance: str,
    create_cmd: list[str],
    db_name: str,
    attempt: int,
    timeout: float,
) -> None:
    """Runs one create attempt; a retried create succeeds once the database is READY.

    An earlier attempt that timed out or failed transiently may still have created the
    database, in which case the retried create fails with ALREADY_EXISTS while the
    database is often still CREATING. Its state is then polled for the rest of the
    attempt.
    """
    started = time.monotonic()
    try:
        run_cmd(create_cmd, capture_output=True, timeout=timeout)
    except subprocess.CalledProcessError as exc:
        if attempt == 1 or not is_already_exists_error(exc):
            raise
        wait_until_database_ready(
            project_id, instance, db_name, timeout - (time.monotonic() - started)
        )
        logger.info("Spanner database %s already exists and is READY.", db_name)


def create_database(
    project_id: str,
    instance: str,
    db_name: str,
    *,
    ddl_file: str | None = None,
    proto_desc_file: str | None = None,
    workspace_root: str = "",
    temp_dir: str | None = None,
    retry_budget: RetryBudget = CREATE_DATABASE_RETRY,
    require_files_exist: bool = False,
) -> None:
    """Creates a single Spanner database, retrying transient errors with bounded backoff."""
    extra_flags: list[str] = []
    if ddl_file:
        ddl_path = _resolve_path(
            ddl_file, workspace_root, require_exists=require_files_exist, label="DDL schema file"
        )
        effective_ddl_path = prepare_ddl_file(db_name, ddl_path, temp_dir) if temp_dir else ddl_path
        extra_flags.append(f"--ddl-file={effective_ddl_path}")
    if proto_desc_file:
        proto_desc_path = _resolve_path(
            proto_desc_file,
            workspace_root,
            require_exists=require_files_exist,
            label="Protobuf descriptor file",
        )
        extra_flags.append(f"--proto-descriptors-file={proto_desc_path}")

    logger.info(
        "Creating Spanner database %s with schema from %s and descriptors from %s...",
        db_name,
        ddl_file,
        proto_desc_file,
    )
    create_cmd = [
        *build_databases_cmd(project_id, instance, "create", db_name),
        *extra_flags,
    ]
    run_with_transient_retry(
        functools.partial(_create_database_once, project_id, instance, create_cmd, db_name),
        f"Creating Spanner database {db_name}",
        retry_budget,
    )


def _migration_command_and_lock(
    project_id: str,
    instance: str,
    db_name: str,
    mig_dir: str,
    command: str,
    *,
    mig_binary: str | None = None,
    bazel_lock: threading.Lock | None = None,
) -> tuple[list[str], threading.Lock]:
    """Builds the migrations CLI command and selects the Bazel lock if falling back to bazel run."""
    if not mig_binary:
        lock = bazel_lock or _BAZEL_RUN_LOCK
        mig_cmd = ["bazel", "run", _MIGRATIONS_TARGET, "--"]
    else:
        lock = threading.Lock()  # Unshared, so that both databases run concurrently.
        mig_cmd = [mig_binary]
    full_cmd = [
        *mig_cmd,
        f"-project={project_id}",
        f"-instance={instance}",
        f"-database={db_name}",
        f"-migrations_dir={mig_dir}",
        f"-command={command}",
    ]
    return full_cmd, lock


def init_migration_version(
    project_id: str,
    instance: str,
    db_name: str,
    mig_dir: str,
    workspace_root: str,
    *,
    mig_binary: str | None = None,
    retry_budget: RetryBudget = MIGRATION_INIT_RETRY,
    bazel_lock: threading.Lock | None = None,
) -> None:
    """Initializes SchemaMigrations version tracking table without re-running DDLs."""
    logger.info("Initializing migration version for %s (%s)...", db_name, mig_dir)
    init_cmd, lock = _migration_command_and_lock(
        project_id,
        instance,
        db_name,
        mig_dir,
        "init",
        mig_binary=mig_binary,
        bazel_lock=bazel_lock,
    )

    def _init_once(_attempt: int, timeout: float) -> None:
        with _hold_lock_within(lock, timeout, init_cmd) as remaining:
            run_cmd(init_cmd, cwd=workspace_root, capture_output=True, timeout=remaining)

    run_with_transient_retry(
        _init_once, f"Initializing migration version for {db_name}", retry_budget
    )


def apply_database_migration(
    project_id: str,
    instance: str,
    db_name: str,
    mig_dir: str,
    workspace_root: str,
    *,
    mig_binary: str | None = None,
    bazel_lock: threading.Lock | None = None,
) -> None:
    """Applies pending schema migrations (``-command=up``) for a single database."""
    mig_cmd, lock = _migration_command_and_lock(
        project_id,
        instance,
        db_name,
        mig_dir,
        "up",
        mig_binary=mig_binary,
        bazel_lock=bazel_lock,
    )
    with lock:
        run_cmd(mig_cmd, cwd=workspace_root)


def get_migration_version(
    project_id: str,
    instance: str,
    db_name: str,
    mig_dir: str,
    workspace_root: str,
    *,
    mig_binary: str | None = None,
    bazel_lock: threading.Lock | None = None,
) -> tuple[int, bool]:
    """Inspects current database schema migration version and dirty flag."""
    if not db_name:
        raise ValueError("database must be specified")
    if not mig_dir:
        raise ValueError("migrations_dir must be specified")

    ver_cmd, lock = _migration_command_and_lock(
        project_id,
        instance,
        db_name,
        mig_dir,
        "version",
        mig_binary=mig_binary,
        bazel_lock=bazel_lock,
    )
    with lock:
        res = run_cmd(ver_cmd, cwd=workspace_root, capture_output=True, check=False)

    output = (res.stdout or "") + (res.stderr or "")
    if res.returncode != 0:
        raise ValueError(
            f"Failed to get migration version for database '{db_name}': {output.strip()}"
        )

    stdout_str = res.stdout or ""
    ver_match = re.search(r"Version:\s*([0-9]+)", stdout_str, re.IGNORECASE)
    current_version = int(ver_match.group(1)) if ver_match else 0
    dirty_match = re.search(r"Dirty:\s*(true|false)", stdout_str, re.IGNORECASE)
    is_dirty = dirty_match.group(1).lower() == "true" if dirty_match else False
    return current_version, is_dirty


def drop_database(
    project_id: str,
    instance: str,
    db_name: str,
    *,
    check: bool = False,
    timeout: float | None = TEARDOWN_TIMEOUT_SECONDS,
    stoppable: bool = False,
) -> None:
    """Drops a single Cloud Spanner database."""
    logger.info("Dropping Spanner database %s...", db_name)
    cmd = [*build_databases_cmd(project_id, instance, "delete", db_name), "--quiet"]
    if check:
        run_cmd(cmd, check=True, timeout=timeout, stoppable=stoppable)
        return
    try:
        run_cmd(cmd, check=False, timeout=timeout, stoppable=stoppable)
    except Exception as exc:
        logger.warning("Failed to delete database %s: %s", db_name, exc)


def drop_databases(
    project_id: str,
    instance: str,
    db_names: Sequence[str],
    *,
    check: bool = False,
    timeout: float | None = TEARDOWN_TIMEOUT_SECONDS,
    stoppable: bool = False,
) -> None:
    """Drops multiple Cloud Spanner databases safely in parallel."""
    if not db_names:
        return
    with concurrent.futures.ThreadPoolExecutor(max_workers=len(db_names)) as executor:
        futures = [
            executor.submit(
                drop_database,
                project_id,
                instance,
                db_name,
                check=check,
                timeout=timeout,
                stoppable=stoppable,
            )
            for db_name in db_names
        ]
        try:
            for future in concurrent.futures.as_completed(futures):
                future.result()
        except BaseException:
            for future in futures:
                future.cancel()
            raise


class SpannerManager:
    """Manages ephemeral Cloud Spanner databases and schema provisioning."""

    _bazel_run_lock = _BAZEL_RUN_LOCK

    def __init__(self, config: E2EConfig) -> None:
        self.cfg = config
        self._cached_bazel_bin: str | None = None
        self._cached_mig_binary: str | None = None

    def _cleanup_stale_databases(self) -> None:
        """Deletes stale ephemeral test databases to stay under quota limits."""
        logger.info(
            "Checking for stale ephemeral databases on instance %s...",
            self.cfg.spanner_instance,
        )
        try:
            db_ids = list_databases(self.cfg.project_id, self.cfg.spanner_instance)
            current_ts = int(time.time())  # noqa: TID251
            for db_id in db_ids:
                if not db_id.startswith(("e2e-ess-", "e2e-xid-")):
                    continue
                try:
                    parts = db_id.split("-")
                    if len(parts) < 3:
                        continue
                    ts_part = int(parts[2])
                    # If older than 1 hour (3600s), remove it
                    if current_ts - ts_part > 3600:
                        logger.info("Cleaning up stale database: %s", db_id)
                        run_cmd(
                            [
                                *build_databases_cmd(
                                    self.cfg.project_id,
                                    self.cfg.spanner_instance,
                                    "delete",
                                    db_id,
                                ),
                                "--quiet",
                            ],
                            check=False,
                        )
                except ValueError:
                    continue
        except Exception as e:
            logger.warning("Stale database cleanup failed: %s", e)

    def _get_bazel_bin(self) -> str:
        """Resolves the actual bazel-bin directory path dynamically."""
        if self._cached_bazel_bin is None:
            self._cached_bazel_bin = resolve_bazel_bin(self.cfg.workspace_root)
        return self._cached_bazel_bin

    def _resolve_migration_binary(self) -> str | None:
        """Resolves path to compiled migrations binary under bazel-bin."""
        if self._cached_mig_binary is None:
            self._cached_mig_binary = resolve_migration_binary(
                self.cfg.workspace_root, bazel_bin=self._get_bazel_bin()
            )
        return self._cached_mig_binary

    def _resolve_descriptor(self, pkg: str, filename: str) -> str:
        """Resolves path to compiled proto descriptor file."""
        return resolve_proto_descriptor(
            self.cfg.workspace_root, pkg, filename, bazel_bin=self._get_bazel_bin()
        )

    def _build_prerequisites(self) -> None:
        """Builds protobuf descriptor sets and migration binary required for Spanner if not already present."""
        build_spanner_prerequisites(
            self.cfg.workspace_root,
            bazel_bin=self._get_bazel_bin(),
            include_migrations=True,
            mig_binary=self._resolve_migration_binary(),
        )

    def _prepare_e2e_ddl_file(self, db_name: str, ddl_path: str) -> str:
        """Creates a temporary DDL file appending SchemaMigrations for fast single-batch init."""
        return prepare_ddl_file(db_name, ddl_path, self.cfg.temp_dir)

    def _create_database(self, db_name: str, ddl_file: str, proto_desc_file: str) -> None:
        """Creates a single Spanner database, retrying transient errors with backoff."""
        create_database(
            self.cfg.project_id,
            self.cfg.spanner_instance,
            db_name,
            ddl_file=ddl_file,
            proto_desc_file=proto_desc_file,
            workspace_root=self.cfg.workspace_root,
            temp_dir=self.cfg.temp_dir,
        )

    def _init_migration_version(self, db_name: str, mig_dir: str) -> None:
        """Initializes SchemaMigrations version tracking table without re-running DDLs."""
        init_migration_version(
            self.cfg.project_id,
            self.cfg.spanner_instance,
            db_name,
            mig_dir,
            self.cfg.workspace_root,
            mig_binary=self._resolve_migration_binary(),
            bazel_lock=self._bazel_run_lock,
        )

    def setup(self) -> None:
        """Creates ephemeral databases and initializes schemas concurrently."""
        logger.info("=== [Spanner] Setting up ephemeral databases ===")
        self._cleanup_stale_databases()
        self._build_prerequisites()
        ess_spec, xid_spec = SPANNER_SCHEMAS["ess"], SPANNER_SCHEMAS["xid"]
        targets = [
            (
                self.cfg.ess_db,
                ess_spec.ddl_file,
                self._resolve_descriptor(ess_spec.proto_pkg, ess_spec.proto_descriptor),
                ess_spec.migrations_dir,
            ),
            (
                self.cfg.xid_db,
                xid_spec.ddl_file,
                self._resolve_descriptor(xid_spec.proto_pkg, xid_spec.proto_descriptor),
                xid_spec.migrations_dir,
            ),
        ]
        # Provision both databases concurrently with full schema DDL in a single batch
        with concurrent.futures.ThreadPoolExecutor(max_workers=len(targets)) as executor1:
            futures = [
                executor1.submit(self._create_database, db_name, ddl_file, proto_file)
                for db_name, ddl_file, proto_file, _ in targets
            ]
            try:
                for future in concurrent.futures.as_completed(futures):
                    future.result()
            except BaseException:
                for future in futures:
                    future.cancel()
                raise

        # Initialize SchemaMigrations version tracking table concurrently for both databases
        with concurrent.futures.ThreadPoolExecutor(max_workers=len(targets)) as executor2:
            futures = [
                executor2.submit(self._init_migration_version, db_name, mig_dir)
                for db_name, _, _, mig_dir in targets
            ]
            try:
                for future in concurrent.futures.as_completed(futures):
                    future.result()
            except BaseException:
                for future in futures:
                    future.cancel()
                raise

    def teardown(self) -> None:
        """Drops ephemeral databases safely in parallel."""
        logger.info("=== [Spanner] Cleaning up ephemeral databases ===")
        drop_databases(
            self.cfg.project_id,
            self.cfg.spanner_instance,
            [self.cfg.ess_db, self.cfg.xid_db],
            check=False,
            timeout=TEARDOWN_TIMEOUT_SECONDS,
            stoppable=False,
        )
