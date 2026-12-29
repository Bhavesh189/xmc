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

"""Unit tests for tools.pr_review.check_pr_screenshots."""

from __future__ import annotations

import argparse
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from tools.common.tool_utils import HandledError
from tools.pr_review import check_pr_screenshots as cli

_IMAGE = "![Study page](https://raw.githubusercontent.com/google/xmc/abc/page.png)"


def _body(section: str) -> str:
    """Builds a PR body whose Screenshots section holds the given text."""
    return f"## Summary\nA thing.\n\n## Screenshots\n{section}\n\n## Assumptions\n- a — b — c\n"


class VisualFilesTest(unittest.TestCase):
    """Classification of changed paths."""

    def test_keeps_only_files_that_can_change_the_ui(self) -> None:
        visual = [
            "cmd/ui/app/experiment_page/experiment_page.ng.html",
            "cmd/ui/app/experiment_page/experiment_page.scss",
            "cmd/ui/app/experiment_page/experiment_page.ts",
            "cmd/ui/index.html",
            "cmd/ui/styles.scss",
        ]
        other = [
            "cmd/ui/app/experiment_page/experiment_page_test.ts",
            "cmd/ui/app/experiment_page/testing/experiment_page_harness.ts",
            "cmd/ui/app/testing/mock_dashboards.ts",
            "cmd/ui/app/protos/dashboard_service.d.ts",
            "cmd/ui/screenshot_tests/admin_panel/admin_panel.screenshot.spec.ts",
            "cmd/ui/package-lock.json",
            "cmd/ui/README.md",
            "docs/cmd/ui/app/page.ts",
        ]
        self.assertEqual(cli.visual_files([*other, *visual]), visual)
        self.assertEqual(cli.visual_files([]), [])


class HasScreenshotsOrWaiverTest(unittest.TestCase):
    """Detection of images and waivers in the Screenshots section."""

    def test_accepts_images_and_reasoned_waivers(self) -> None:
        for section in (
            _IMAGE,
            f"Mocked data.\n\n{_IMAGE}",
            '<img width="900" alt="Page" src="https://example.com/a.png">',
            "<img\n  alt='Page'\n  src='https://example.com/a.png'\n>",
            "None — renames a private method",
            "- None — renames a private method",
        ):
            with self.subTest(section):
                self.assertTrue(cli.has_screenshots_or_waiver(_body(section)))
                crlf = _body(section).replace("\n", "\r\n")
                self.assertTrue(cli.has_screenshots_or_waiver(crlf))

    def test_rejects_sections_without_evidence(self) -> None:
        for section in (
            "",
            "Looks good.",
            "None",
            "None — ",
            "None - hyphen instead of a dash",
            "None of these pages changed — trust me",
            "![local](page.png)",
            "[link, not an image](https://example.com/a.png)",
            f"<!-- {_IMAGE} -->",
            "<!-- None — example reason -->",
            f"<!-- unclosed {_IMAGE}",
            f"`{_IMAGE}`",
            f"```\n{_IMAGE}\n```",
        ):
            with self.subTest(section):
                self.assertFalse(cli.has_screenshots_or_waiver(_body(section)))

    def test_ignores_images_outside_the_section(self) -> None:
        self.assertFalse(cli.has_screenshots_or_waiver(f"## Summary\n{_IMAGE}\n"))
        self.assertFalse(cli.has_screenshots_or_waiver(""))


class CheckPrScreenshotsTest(unittest.TestCase):
    """End-to-end check against a real git repository."""

    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.repo = Path(tmp.name) / "repo"
        self.body = Path(tmp.name) / "body.md"
        self.repo.mkdir()
        env = {
            "PATH": os.environ["PATH"],
            "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_CONFIG_SYSTEM": os.devnull,
        }
        for role in ("AUTHOR", "COMMITTER"):
            env |= {f"GIT_{role}_NAME": "t", f"GIT_{role}_EMAIL": "t@example.com"}
        for patcher in (
            mock.patch.dict(os.environ, env, clear=True),
            mock.patch.object(cli, "_REPO_ROOT", self.repo),
        ):
            patcher.start()
            self.addCleanup(patcher.stop)
        self._git("init", "-q", "-b", "main")
        self._commit("cmd/ui/app/old.ts")
        self._git("switch", "-q", "-c", "feature")

    def _git(self, *args: str) -> None:
        subprocess.run(["git", *args], cwd=self.repo, check=True, capture_output=True)

    def _commit(self, path: str) -> None:
        target = self.repo / path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text("content\n", encoding="utf-8")
        self._git("add", "-A")
        self._git("commit", "-q", "-m", path)

    def _check(self, body: str) -> dict:
        self.body.write_text(body, encoding="utf-8")
        args = cli.build_parser().parse_args(["--body-file", str(self.body), "--base-ref", "main"])
        return cli.check_pr_screenshots(args)

    def test_ui_change_needs_a_screenshot(self) -> None:
        self._commit("cmd/ui/app/página.ts")
        with self.assertRaisesRegex(HandledError, "1 production UI file") as ctx:
            self._check("## Summary\nText\n")
        self.assertEqual(ctx.exception.details, {"ui_files": ["cmd/ui/app/página.ts"]})

        result = self._check(_body(_IMAGE))
        self.assertEqual(result, {"required": True, "ui_files": ["cmd/ui/app/página.ts"]})

    def test_deleted_and_renamed_ui_files_count(self) -> None:
        self._git("mv", "cmd/ui/app/old.ts", "moved.ts")
        self._git("commit", "-q", "-m", "move")
        with self.assertRaises(HandledError):
            self._check("")

    def test_test_only_and_backend_changes_are_exempt(self) -> None:
        self._commit("cmd/ui/app/page_test.ts")
        self._commit("cmd/actuator/main.go")
        self.assertEqual(self._check(""), {"required": False, "ui_files": []})

    def test_ui_changes_on_the_base_branch_do_not_count(self) -> None:
        self._commit("docs/a.md")
        self._git("switch", "-q", "main")
        self._commit("cmd/ui/app/from_main.ts")
        self._git("switch", "-q", "feature")
        self.assertFalse(self._check("")["required"])

    def test_unreadable_inputs_are_handled_errors(self) -> None:
        with self.assertRaisesRegex(HandledError, "Cannot list files changed since missing"):
            cli.changed_files("missing")
        self._commit("cmd/ui/app/page.ts")
        args = argparse.Namespace(body_file=str(self.repo / "absent.md"), base_ref="main")
        with self.assertRaisesRegex(HandledError, "Cannot read PR body file"):
            cli.check_pr_screenshots(args)

    def test_missing_git_binary_is_a_handled_error(self) -> None:
        with (
            mock.patch.object(cli.subprocess, "run", side_effect=FileNotFoundError("git")),
            self.assertRaisesRegex(HandledError, "git"),
        ):
            cli.changed_files("main")


if __name__ == "__main__":
    unittest.main()
