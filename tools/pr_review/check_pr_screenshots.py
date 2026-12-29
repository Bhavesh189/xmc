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

"""Requires screenshots in the PR body when a PR changes production UI files.

The `## Screenshots` section must contain an image, or `None — <reason>` when the change
cannot affect what users see. PRs that change only UI tests are exempt.
"""

from __future__ import annotations

import argparse
import re
import sys
from collections.abc import Iterable
from pathlib import Path
from typing import Any

_REPO_ROOT = Path(__file__).resolve().parents[2]
if str(_REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(_REPO_ROOT))

from tools.common.tool_utils import HandledError, run_command, run_tool  # noqa: E402
from tools.pr_review.check_pr_body import CODE_SPAN_RE, parse_body, read_body  # noqa: E402

SECTION = "Screenshots"
_UI_DIR = "cmd/ui/"
# Files directly in cmd/ui/ that ship to the browser; the rest is build and server tooling.
_UI_ROOT_SUFFIXES = (".html", ".scss", ".svg")
_UI_ENTRYPOINT = "main.ts"
_UI_SOURCE_DIRS = frozenset({"app", "static"})
_UI_IMAGE_SUFFIXES = (".png", ".jpg", ".jpeg", ".gif", ".ico", ".webp")
_UI_SOURCE_SUFFIXES = (*_UI_ROOT_SUFFIXES, *_UI_IMAGE_SUFFIXES, ".css", ".ts")
_TEST_ONLY_SUFFIXES = ("_test.ts", "_harness.ts", ".d.ts", "/mock_data.ts")
_GIT_TIMEOUT_SECONDS = 60.0
_REF_RE = re.compile(r"[A-Za-z0-9][\w./^~@{}+-]*")

# The PR body is untrusted, so every repetition below is bounded or cannot backtrack.
_COMMENT_RE = re.compile(r"<!--.*?(?:-->|\Z)", re.DOTALL)
_IMAGE_RE = re.compile(
    r"!\[[^\[\]\n]{0,500}\]\([ \t]{0,10}<?https://[^\s<>()]{1,2000}>?[^()\n]{0,500}\)"
    r"|<img\s[^<>]{0,2000}?(?<=\s)src=([\"'])https://[^\s\"'<>]{1,2000}\1[^<>]{0,2000}>",
    re.IGNORECASE,
)
_WAIVER_RE = re.compile(r"^(?:[-*+][ \t]+)?None[ \t]+—[ \t]+\S", re.MULTILINE)


def _is_visual(path: str) -> bool:
    """Reports whether a repo-relative path can alter what users see in the UI."""
    if not path.startswith(_UI_DIR) or path.endswith(_TEST_ONLY_SUFFIXES):
        return False
    *folders, name = path.removeprefix(_UI_DIR).split("/")
    if not folders:
        return name == _UI_ENTRYPOINT or name.endswith(_UI_ROOT_SUFFIXES)
    return (
        folders[0] in _UI_SOURCE_DIRS
        and "testing" not in folders
        and name.endswith(_UI_SOURCE_SUFFIXES)
    )


def visual_files(paths: Iterable[str]) -> list[str]:
    """Returns the changed paths that can alter what users see in the UI.

    Args:
        paths: Repo-relative POSIX paths.

    Returns:
        Sorted production UI files, without tests, harnesses, mocks and type declarations.
    """
    return sorted(path for path in paths if _is_visual(path))


def has_screenshots_or_waiver(body_text: str) -> bool:
    """Reports whether the `## Screenshots` section has an image or a reasoned waiver.

    Args:
        body_text: PR body markdown. Fences, code spans and HTML comments are ignored.

    Returns:
        True when the section satisfies the requirement.
    """
    # Comments are removed only within the section: a `<!--` in an earlier code sample must
    # not hide it.
    text = "\n".join(line for _, line in parse_body(body_text).sections.get(SECTION, []))
    text = _COMMENT_RE.sub("", CODE_SPAN_RE.sub("code", text))
    return bool(_WAIVER_RE.search(text) or _IMAGE_RE.search(text))


def changed_files(base_ref: str) -> list[str]:
    """Lists the files changed on HEAD since it diverged from base_ref.

    Args:
        base_ref: Git ref the PR targets.

    Returns:
        Repo-relative paths, including deleted files and both sides of a rename.

    Raises:
        HandledError: If base_ref is not a plain ref or git cannot compute the diff.
    """
    instruction = "Fetch the base branch (`git fetch origin main`) and pass it via --base-ref."
    if not _REF_RE.fullmatch(base_ref):
        raise HandledError(f"Invalid base ref {base_ref!r}.", instruction)
    proc = run_command(
        ["git", "diff", "--name-only", "--no-renames", "-z", f"{base_ref}...HEAD", "--"],
        cwd=_REPO_ROOT,
        capture_output=True,
        log_cmd=False,
        log_on_error=False,
        timeout=_GIT_TIMEOUT_SECONDS,
        errors="replace",
        handled_instruction=instruction,
    )
    return [path for path in proc.stdout.split("\0") if path]


def check_pr_screenshots(args: argparse.Namespace) -> dict[str, Any]:
    """Runs the screenshot check for the CLI.

    Args:
        args: Parsed CLI namespace containing body_file and base_ref.

    Returns:
        Whether screenshots were required and the UI files that required them.

    Raises:
        HandledError: If screenshots are required but missing, or an input is unreadable.
    """
    body = read_body(args.body_file)
    files = visual_files(changed_files(args.base_ref))
    if files and not has_screenshots_or_waiver(body):
        raise HandledError(
            f"{len(files)} production UI file(s) changed, but the PR body has no screenshots.",
            f"Add a '## {SECTION}' section with an https image of each affected page (mocked "
            "data is fine; say so), or 'None — <reason>' if nothing visible changes. See "
            ".agents/skills/xmc_create_pr/SKILL.md §3 step 6.",
            details={"ui_files": files},
        )
    return {"required": bool(files), "ui_files": files}


def build_parser() -> argparse.ArgumentParser:
    """Builds the CLI argument parser.

    Returns:
        Configured ArgumentParser instance.
    """
    parser = argparse.ArgumentParser(
        description="Require screenshots in the PR body when production UI files change."
    )
    parser.add_argument(
        "--body-file", required=True, help="PR body markdown file, or '-' for stdin."
    )
    parser.add_argument(
        "--base-ref", default="origin/main", help="Ref the PR targets (default: origin/main)."
    )
    return parser


def main() -> None:
    """Runs the PR screenshot checker CLI."""
    run_tool(build_parser(), check_pr_screenshots)


if __name__ == "__main__":
    main()
