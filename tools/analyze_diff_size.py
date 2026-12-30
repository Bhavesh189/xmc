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

"""Tool for analyzing git diff size against repository PR thresholds."""

import argparse
import io
import re
import subprocess
import sys
from dataclasses import dataclass
from pathlib import Path
from typing import Any, BinaryIO

_REPO_ROOT = Path(__file__).resolve().parent.parent
if str(_REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(_REPO_ROOT))

from tools.common.changed_files import list_untracked_files  # noqa: E402
from tools.common.tool_utils import HandledError, run_tool  # noqa: E402

# Mandatory sizing thresholds (lines added / modified)
PROD_THRESHOLD = 400
TOTAL_CODE_THRESHOLD = 1000
DOC_THRESHOLD = 1000

# Non-blocking per-file length warning limits (lines) and growth threshold.
FILE_LENGTH_WARNING_LIMITS: dict[str, int] = {
    "prod": 400,
    "test": 800,
}
FILE_LENGTH_GROWTH_THRESHOLD = 25

# Prefix git inspects for NUL bytes when deciding whether a file is binary.
_BINARY_SNIFF_BYTES = 8000

# Read size used when streaming a file to count its lines.
_LINE_COUNT_CHUNK_BYTES = 64 * 1024

GENERATED_PATTERNS = (
    r".*\.pb(\.gw)?\.go$",
    r".*_pb2(_grpc)?\.py$",
    r".*(package-lock\.json|pnpm-lock\.yaml|yarn\.lock|Cargo\.lock|MODULE\.bazel\.lock|go\.sum)$",
    r".*\.min\.(js|css)$",
)

TEST_PATTERNS = (
    r".*(_test|\.spec|\.test)\.(go|py|ts|js)$",
    r"(^|.*/)(test|tests|testing|testdouble)/.*",
    r".*(fixture|fake|mock).*\.(go|py|ts|js)$",
)

DOC_PATTERNS = (
    r".*\.(md|markdown|rst)$",
    r"(^|.*/)docs/.*",
)


def classify_file(file_path: str) -> str:
    """Classifies a relative path as 'generated', 'test', 'doc', or 'prod'."""
    normalized = file_path.replace("\\", "/").strip()
    if any(re.match(p, normalized, re.IGNORECASE) for p in GENERATED_PATTERNS):
        return "generated"
    if any(re.match(p, normalized, re.IGNORECASE) for p in DOC_PATTERNS):
        return "doc"
    if any(re.match(p, normalized, re.IGNORECASE) for p in TEST_PATTERNS):
        return "test"
    return "prod"


def count_added_lines(file_path: Path) -> int:
    """Returns the lines git numstat would report as added for a new file.

    Mirrors git's binary heuristic (a NUL byte in the first 8000 bytes): binary or
    unreadable files count 0, like numstat's '-'. A final line without a newline counts.
    The file is streamed in fixed-size chunks, so memory use stays bounded. A symlink
    counts 1 (git diffs its target string), and other non-regular files (FIFOs,
    devices) count 0 so reading them can never block.
    """
    if file_path.is_symlink():
        return 1
    if not file_path.is_file():
        return 0
    try:
        with file_path.open("rb") as stream:
            return _count_stream_lines(stream)
    except OSError:
        return 0


def _count_stream_lines(stream: BinaryIO) -> int:
    """Returns the newline-terminated (plus trailing partial) lines in a binary stream.

    Returns 0 when a NUL byte appears within the first _BINARY_SNIFF_BYTES bytes.
    """
    head = stream.read(_BINARY_SNIFF_BYTES)
    if b"\0" in head:
        return 0
    lines = head.count(b"\n")
    last_byte = head[-1:]
    while chunk := stream.read(_LINE_COUNT_CHUNK_BYTES):
        lines += chunk.count(b"\n")
        last_byte = chunk[-1:]
    if last_byte and last_byte != b"\n":
        lines += 1
    return lines


def get_untracked_entries(excluded_paths: set[str], repo_root: Path) -> list[tuple[int, str]]:
    """Returns (added lines, path) for untracked, non-ignored files not in excluded_paths.

    Raises:
        HandledError: If git cannot list the untracked files.
    """
    return [
        (count_added_lines(repo_root / path), path)
        for path in list_untracked_files(repo_root)
        if path not in excluded_paths
    ]


def _find_repo_root() -> Path:
    """Returns the top-level directory of the git checkout containing the working directory.

    Raises:
        HandledError: If the working directory is not inside a git checkout.
    """
    cmd = ["git", "rev-parse", "--show-toplevel"]
    try:
        res = subprocess.run(cmd, capture_output=True, text=True, check=True)
    except subprocess.CalledProcessError as e:
        raise HandledError(
            f"Failed to find the git repository root: {e.stderr.strip()}",
            "Verify that you are inside a valid git workspace.",
        ) from e
    return Path(res.stdout.strip())


def _run_numstat(diff_spec: str | None, repo_root: Path) -> str:
    """Returns the stdout of `git diff --numstat [diff_spec]` run in repo_root.

    core.quotePath=false keeps non-ASCII paths unescaped, matching `git ls-files -z`.
    """
    cmd = ["git", "-c", "core.quotePath=false", "diff", "--numstat"]
    if diff_spec:
        cmd.append(diff_spec)

    try:
        res = subprocess.run(cmd, capture_output=True, text=True, check=True, cwd=repo_root)
    except subprocess.CalledProcessError as e:
        raise HandledError(
            f"Failed to execute git diff: {e.stderr.strip()}",
            "Verify that you are inside a valid git workspace and base ref exists.",
        ) from e
    return res.stdout


def get_diff_entries(diff_spec: str | None = None) -> list[tuple[int, str]]:
    """Extracts added line counts and filepaths from git diff plus untracked files.

    Untracked files that git does not ignore count every line as added, so the size gate
    holds before new files are committed. Paths already in the diff are not counted twice.
    Both listings run from the root of the checkout containing the working directory, so
    their repository-relative paths match.
    """
    repo_root = _find_repo_root()
    entries: list[tuple[int, str]] = []
    diff_paths: set[str] = set()
    for line in _run_numstat(diff_spec, repo_root).splitlines():
        parts = line.strip().split("\t")
        if len(parts) < 3:
            continue
        diff_paths.add(parts[2])
        if parts[0].isdigit():
            entries.append((int(parts[0]), parts[2]))

    return entries + get_untracked_entries(diff_paths, repo_root)


@dataclass(frozen=True)
class ChangedFile:
    """A non-deleted changed file with its pre-PR path (None for new/copied files)."""

    new_path: str
    old_path: str | None


@dataclass(frozen=True)
class FileLengthWarning:
    """A non-blocking warning for a file exceeding its length threshold."""

    path: str
    category: str
    limit: int
    before_lines: int
    current_lines: int
    growth: int

    @property
    def message(self) -> str:
        """Returns the human-readable warning message for CI annotations."""
        return (
            f"{self.path} is {self.current_lines} lines "
            f"(+{self.growth}; {self.category} warning limit: {self.limit}). "
            "Large files often hide SRP or DRY problems: check this one for mixed "
            "responsibilities and duplicated logic. Don't split it just to reduce "
            "the line count. See .agents/rules/core_engineering.md."
        )

    def to_dict(self) -> dict[str, Any]:
        """Serializes the warning into a JSON-compatible dictionary."""
        return {
            "path": self.path,
            "category": self.category,
            "limit": self.limit,
            "before_lines": self.before_lines,
            "current_lines": self.current_lines,
            "growth": self.growth,
            "message": self.message,
        }


def _run_name_status_z(diff_spec: str | None, repo_root: Path) -> str:
    """Returns NUL-separated stdout of `git diff --name-status -M -z [diff_spec]`."""
    cmd = ["git", "-c", "core.quotePath=false", "diff", "--name-status", "-M", "-z"]
    if diff_spec:
        cmd.append(diff_spec)
    try:
        res = subprocess.run(cmd, capture_output=True, text=True, check=True, cwd=repo_root)
    except subprocess.CalledProcessError as e:
        raise HandledError(
            f"Failed to list changed files: {e.stderr.strip()}",
            "Verify that you are inside a valid git workspace and base ref exists.",
        ) from e
    return res.stdout


def _parse_name_status_z(output: str) -> tuple[list[ChangedFile], set[str]]:
    """Parses NUL-separated `git diff --name-status -M -z` output.

    Returns non-deleted ChangedFile entries and all destination paths seen in the diff
    (including deleted paths) so untracked files are not duplicated.
    """
    tokens = [tok for tok in output.split("\0") if tok]
    changed: list[ChangedFile] = []
    seen_paths: set[str] = set()
    idx = 0
    while idx < len(tokens):
        code = tokens[idx][:1]
        if code in ("R", "C"):
            if idx + 2 >= len(tokens):
                break
            old_path, new_path = tokens[idx + 1], tokens[idx + 2]
            idx += 3
            seen_paths.add(new_path)
            changed.append(
                ChangedFile(new_path=new_path, old_path=old_path if code == "R" else None)
            )
            continue
        if idx + 1 >= len(tokens):
            break
        path = tokens[idx + 1]
        idx += 2
        seen_paths.add(path)
        if code == "D":
            continue
        changed.append(ChangedFile(new_path=path, old_path=None if code == "A" else path))
    return changed, seen_paths


def _resolve_base_revision(diff_spec: str | None, repo_root: Path) -> str:
    """Resolves the git revision representing pre-PR file contents for diff_spec."""
    if not diff_spec:
        return ""
    if "..." in diff_spec:
        left, right = diff_spec.split("...", 1)
        cmd = ["git", "merge-base", left or "HEAD", right or "HEAD"]
        try:
            res = subprocess.run(cmd, capture_output=True, text=True, check=True, cwd=repo_root)
        except subprocess.CalledProcessError as e:
            raise HandledError(
                f"Failed to resolve merge-base for '{diff_spec}': {e.stderr.strip()}",
                "Verify that you are inside a valid git workspace and base ref exists.",
            ) from e
        return res.stdout.strip()
    if ".." in diff_spec:
        left, _ = diff_spec.split("..", 1)
        return left or "HEAD"
    return diff_spec


def _count_base_lines(base_rev: str, old_path: str, repo_root: Path) -> int:
    """Returns the line count of old_path at base_rev (or the index if base_rev is empty)."""
    spec = f"{base_rev}:{old_path}"
    try:
        res = subprocess.run(["git", "show", spec], capture_output=True, check=True, cwd=repo_root)
    except subprocess.CalledProcessError as e:
        stderr = e.stderr.decode("utf-8", errors="replace").strip() if e.stderr else ""
        raise HandledError(
            f"Failed to read base file '{spec}': {stderr}",
            "Verify that the base revision exists locally (e.g. run `git fetch origin`).",
        ) from e
    return _count_stream_lines(io.BytesIO(res.stdout))


def evaluate_file_length_warning(
    path: str,
    category: str,
    before_lines: int,
    current_lines: int,
) -> FileLengthWarning | None:
    """Evaluates whether a changed file triggers a non-blocking file-length warning."""
    limit = FILE_LENGTH_WARNING_LIMITS.get(category)
    if limit is None or current_lines <= limit:
        return None
    growth = current_lines - before_lines
    if before_lines > limit and growth <= FILE_LENGTH_GROWTH_THRESHOLD:
        return None
    return FileLengthWarning(
        path=path,
        category=category,
        limit=limit,
        before_lines=before_lines,
        current_lines=current_lines,
        growth=growth,
    )


def collect_file_length_warnings(diff_spec: str | None, repo_root: Path) -> list[dict[str, Any]]:
    """Collects non-blocking file-length warnings for changed and untracked files."""
    changed, seen_paths = _parse_name_status_z(_run_name_status_z(diff_spec, repo_root))
    for path in list_untracked_files(repo_root):
        if path not in seen_paths:
            changed.append(ChangedFile(new_path=path, old_path=None))

    base_rev: str | None = None
    warnings: list[FileLengthWarning] = []
    for entry in sorted(changed, key=lambda item: item.new_path):
        category = classify_file(entry.new_path)
        limit = FILE_LENGTH_WARNING_LIMITS.get(category)
        if limit is None:
            continue
        current_lines = count_added_lines(repo_root / entry.new_path)
        if current_lines <= limit:
            continue
        if entry.old_path is None:
            before_lines = 0
        else:
            if base_rev is None:
                base_rev = _resolve_base_revision(diff_spec, repo_root)
            before_lines = _count_base_lines(base_rev, entry.old_path, repo_root)
        warning = evaluate_file_length_warning(
            entry.new_path, category, before_lines, current_lines
        )
        if warning is not None:
            warnings.append(warning)
    return [warning.to_dict() for warning in warnings]


def analyze_diff_size(args: argparse.Namespace) -> dict[str, Any]:
    """Evaluates diff size against mandatory PR sizing thresholds."""
    entries = get_diff_entries(args.base_ref)
    file_length_warnings = collect_file_length_warnings(args.base_ref, _find_repo_root())

    prod, test, doc, gen = 0, 0, 0, 0
    for added, path in entries:
        category = classify_file(path)
        if category == "prod":
            prod += added
        elif category == "test":
            test += added
        elif category == "doc":
            doc += added
        elif category == "generated":
            gen += added

    total_code = prod + test
    exceeded_reasons: list[str] = []
    if prod >= PROD_THRESHOLD:
        exceeded_reasons.append(
            f"Production code ({prod} lines) exceeds threshold ({PROD_THRESHOLD} lines)."
        )
    if total_code >= TOTAL_CODE_THRESHOLD:
        exceeded_reasons.append(
            f"Total code (prod + tests = {total_code} lines) exceeds threshold ({TOTAL_CODE_THRESHOLD} lines)."
        )
    if doc >= DOC_THRESHOLD:
        exceeded_reasons.append(
            f"Documentation diff ({doc} lines) exceeds threshold ({DOC_THRESHOLD} lines)."
        )

    should_split = len(exceeded_reasons) > 0
    return {
        "thresholds": {
            "prod_code": PROD_THRESHOLD,
            "total_code": TOTAL_CODE_THRESHOLD,
            "docs": DOC_THRESHOLD,
        },
        "metrics": {
            "prod_code_lines": prod,
            "test_code_lines": test,
            "total_code_lines": total_code,
            "doc_lines": doc,
            "generated_lines": gen,
        },
        "threshold_exceeded": should_split,
        "exceeded_reasons": exceeded_reasons,
        "should_trigger_split_verifier": should_split,
        "file_length_thresholds": {
            "prod_lines": FILE_LENGTH_WARNING_LIMITS["prod"],
            "test_lines": FILE_LENGTH_WARNING_LIMITS["test"],
            "growth_lines": FILE_LENGTH_GROWTH_THRESHOLD,
        },
        "file_length_warnings": file_length_warnings,
    }


def main() -> None:
    """Main entrypoint for analyze_diff_size tool."""
    parser = argparse.ArgumentParser(
        description="Analyze git diff size against production, total code, and doc thresholds."
    )
    parser.add_argument(
        "--base-ref",
        default="origin/main...",
        help="Git diff base reference (default: 'origin/main...').",
    )
    run_tool(parser, analyze_diff_size)


if __name__ == "__main__":
    main()
