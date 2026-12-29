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
"""Idempotently normalizes LCOV SF: source-file paths to repo-root-relative paths."""

import argparse
import posixpath
import re
import sys
from collections.abc import Sequence
from pathlib import Path

DEFAULT_PATH_PREFIX = "cmd/ui"
_SF_PREFIX = "SF:"
_WINDOWS_DRIVE_RE = re.compile(r"^[A-Za-z]:[\\/]")


def _strip_dot_slash(unix_path: str) -> str:
    """Removes leading `./` segments from a POSIX-formatted path."""
    while unix_path.startswith("./"):
        unix_path = unix_path[2:]
    return unix_path


def _normalize_prefix(path_prefix: str) -> str:
    """Strips redundant leading `./` segments and boundary slashes from a prefix."""
    normalized = _strip_dot_slash(path_prefix.replace("\\", "/").strip()).strip("/")
    return "" if normalized == "." else normalized


def _has_prefixed_sf_entry(lcov_text: str, prefix: str) -> bool:
    """Returns True when any `SF:` record already starts with `prefix`."""
    prefix_dir = f"{prefix}/"
    for line in lcov_text.splitlines():
        if not line.startswith(_SF_PREFIX):
            continue
        unix_path = _strip_dot_slash(line[len(_SF_PREFIX) :].replace("\\", "/"))
        if unix_path == prefix or unix_path.startswith(prefix_dir):
            return True
    return False


def _normalize_source_path(
    source_path: str,
    prefix: str,
    *,
    already_normalized: bool,
) -> str:
    """Resolves a relative LCOV SF path against `prefix` unless already repo-relative."""
    if not source_path or not prefix:
        return source_path
    if source_path.startswith(("/", "\\")) or _WINDOWS_DRIVE_RE.match(source_path):
        return source_path
    unix_path = _strip_dot_slash(source_path.replace("\\", "/"))
    if not unix_path or unix_path in {".", ".."}:
        return source_path
    if already_normalized or unix_path == prefix or unix_path.startswith(f"{prefix}/"):
        return unix_path
    return posixpath.normpath(posixpath.join(prefix, unix_path))


def _normalize_lcov_line(line: str, prefix: str, *, already_normalized: bool) -> str:
    """Normalizes a single LCOV line if it is an `SF:` record, preserving line endings."""
    if not line.startswith(_SF_PREFIX):
        return line
    if line.endswith("\r\n"):
        body, ending = line[:-2], "\r\n"
    elif line.endswith(("\n", "\r")):
        body, ending = line[:-1], line[-1]
    else:
        body, ending = line, ""
    normalized_path = _normalize_source_path(
        body[len(_SF_PREFIX) :], prefix, already_normalized=already_normalized
    )
    return f"{_SF_PREFIX}{normalized_path}{ending}"


def normalize_lcov_paths(lcov_text: str, path_prefix: str = DEFAULT_PATH_PREFIX) -> str:
    """Idempotently normalizes relative `SF:` paths in an LCOV report to repo-root-relative paths.

    Args:
        lcov_text: Raw LCOV report text.
        path_prefix: Repo-root-relative directory prefix (e.g. `cmd/ui`).

    Returns:
        LCOV report text with repo-root-relative `SF:` source paths.
    """
    prefix = _normalize_prefix(path_prefix)
    if not lcov_text or not prefix:
        return lcov_text
    already_normalized = _has_prefixed_sf_entry(lcov_text, prefix)
    return "".join(
        _normalize_lcov_line(line, prefix, already_normalized=already_normalized)
        for line in lcov_text.splitlines(keepends=True)
    )


def normalize_lcov_file(
    input_path: Path,
    path_prefix: str = DEFAULT_PATH_PREFIX,
    output_path: Path | None = None,
) -> Path:
    """Reads an LCOV file, normalizes `SF:` paths, and writes the normalized report.

    Args:
        input_path: Source LCOV file path.
        path_prefix: Repo-root-relative directory prefix (e.g. `cmd/ui`).
        output_path: Destination file path, or None to overwrite `input_path` in place.

    Returns:
        Destination path written.
    """
    content = input_path.read_text(encoding="utf-8")
    normalized = normalize_lcov_paths(content, path_prefix)
    target_path = input_path if output_path is None else output_path
    target_path.parent.mkdir(parents=True, exist_ok=True)
    target_path.write_text(normalized, encoding="utf-8")
    return target_path


def build_parser() -> argparse.ArgumentParser:
    """Builds the CLI argument parser for the LCOV path normalizer."""
    parser = argparse.ArgumentParser(
        description="Idempotently normalize LCOV SF: source paths to repo-root-relative paths."
    )
    parser.add_argument("input_file", type=Path, help="Path to the input LCOV report file.")
    parser.add_argument(
        "--prefix",
        default=DEFAULT_PATH_PREFIX,
        help=f"Repo-root-relative directory prefix for SF: paths (default: {DEFAULT_PATH_PREFIX}).",
    )
    destination = parser.add_mutually_exclusive_group()
    destination.add_argument(
        "--output",
        type=Path,
        help="Write normalized LCOV output to this file path (defaults to stdout).",
    )
    destination.add_argument(
        "--in-place",
        action="store_true",
        help="Overwrite the input LCOV file in place with normalized paths.",
    )
    return parser


def main(argv: Sequence[str] | None = None) -> int:
    """CLI entry point for normalizing an LCOV coverage report.

    Args:
        argv: Optional command-line arguments (defaults to `sys.argv[1:]`).

    Returns:
        Process exit code (`0` on success, `1` on I/O errors).
    """
    args = build_parser().parse_args(argv)
    try:
        if args.in_place:
            normalize_lcov_file(args.input_file, args.prefix, output_path=None)
            return 0
        if args.output is not None:
            normalize_lcov_file(args.input_file, args.prefix, output_path=args.output)
            return 0
        content = args.input_file.read_text(encoding="utf-8")
    except OSError as exc:
        print(f"Failed to normalize LCOV report {args.input_file}: {exc}", file=sys.stderr)
        return 1
    sys.stdout.write(normalize_lcov_paths(content, args.prefix))
    return 0


if __name__ == "__main__":
    sys.exit(main())
