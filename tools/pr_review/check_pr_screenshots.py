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
import subprocess
import sys
from collections.abc import Iterable
from pathlib import Path
from typing import Any

_REPO_ROOT = Path(__file__).resolve().parents[2]
if str(_REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(_REPO_ROOT))

from tools.common.tool_utils import HandledError, run_tool  # noqa: E402
from tools.pr_review.check_pr_body import parse_body, read_body  # noqa: E402

SECTION = "Screenshots"
_UI_APP_DIR = "cmd/ui/app/"
_UI_SHELL_FILES = frozenset({"cmd/ui/index.html", "cmd/ui/styles.scss"})
_NON_VISUAL_SUFFIXES = ("_test.ts", ".d.ts")
_COMMENT_RE = re.compile(r"<!--.*?(?:-->|\Z)", re.DOTALL)
_CODE_SPAN_RE = re.compile(r"(`+)(.+?)\1", re.DOTALL)
_IMAGE_RE = re.compile(
    r"!\[[^\]]*\]\(\s*<?https://[^\s)]+|<img\b[^>]*\bsrc\s*=\s*[\"']https://[^\"']+[\"']",
    re.IGNORECASE,
)
_WAIVER_RE = re.compile(r"^(?:[-*+][ \t]+)?None — \S.*$", re.MULTILINE)


def visual_files(paths: Iterable[str]) -> list[str]:
    """Returns the changed paths that can alter what users see in the UI.

    Args:
        paths: Repo-relative POSIX paths.

    Returns:
        Sorted production UI files, without tests, test harnesses and type declarations.
    """
    return sorted(
        path
        for path in paths
        if path in _UI_SHELL_FILES
        or (
            path.startswith(_UI_APP_DIR)
            and not path.endswith(_NON_VISUAL_SUFFIXES)
            and "testing" not in path.split("/")[:-1]
        )
    )


def has_screenshots_or_waiver(body_text: str) -> bool:
    """Reports whether the `## Screenshots` section has an image or a reasoned waiver.

    Args:
        body_text: PR body markdown. HTML comments, code spans and fences are ignored.

    Returns:
        True when the section satisfies the requirement.
    """
    lines = parse_body(_COMMENT_RE.sub("", body_text)).sections.get(SECTION, [])
    text = "\n".join(line for _, line in lines)
    return bool(_WAIVER_RE.search(text) or _IMAGE_RE.search(_CODE_SPAN_RE.sub("", text)))


def changed_files(base_ref: str) -> list[str]:
    """Lists the files changed on HEAD since it diverged from base_ref.

    Args:
        base_ref: Git ref the PR targets.

    Returns:
        Repo-relative paths, including deleted files and both sides of a rename.

    Raises:
        HandledError: If git cannot compute the diff.
    """
    cmd = ["git", "diff", "--name-only", "--no-renames", "-z", f"{base_ref}...HEAD", "--"]
    try:
        proc = subprocess.run(cmd, cwd=_REPO_ROOT, capture_output=True, text=True, check=True)
    except (OSError, subprocess.CalledProcessError) as e:
        detail = (getattr(e, "stderr", None) or str(e)).strip()
        raise HandledError(
            f"Cannot list files changed since {base_ref}: {detail}",
            "Fetch the base branch (`git fetch origin main`) and pass it via --base-ref.",
        ) from e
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
    files = visual_files(changed_files(args.base_ref))
    if files and not has_screenshots_or_waiver(read_body(args.body_file)):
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
