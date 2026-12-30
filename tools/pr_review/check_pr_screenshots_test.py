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
import io
import json
import os
import subprocess
import tempfile
import time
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
            "cmd/ui/consts.scss",
            "cmd/ui/custom_colors.scss",
            "cmd/ui/index.html",
            "cmd/ui/logo.svg",
            "cmd/ui/main.ts",
            "cmd/ui/static/demo.gif",
            "cmd/ui/static/empty_star.svg",
            "cmd/ui/static/photo.jpeg",
            "cmd/ui/styles.scss",
        ]
        other = [
            "cmd/ui/app/experiment_page/experiment_page_test.ts",
            "cmd/ui/app/experiment_page/testing/experiment_page_harness.ts",
            "cmd/ui/app/pages/dashboards/dashboards_page_harness.ts",
            "cmd/ui/app/common/mock_data.ts",
            "cmd/ui/app/testing/mock_dashboards.ts",
            "cmd/ui/app/protos/dashboard_service.d.ts",
            "cmd/ui/screenshot_tests/admin_panel/admin_panel.screenshot.spec.ts",
            "cmd/ui/screenshot_tests/admin_panel/page-chromium-linux.png",
            "cmd/ui/playwright.config.ts",
            "cmd/ui/server.py",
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
            "None  —\t renames a private method",
            "None — renames `foo` to `bar`",
            "![Page](<https://example.com/a.png>)",
            '![Page](https://example.com/a.png "title")',
            f"One stray ` backtick.\n\n{_IMAGE}\n\nAnother ` one.",
            f"```html\n<!-- unclosed\n```\n{_IMAGE}",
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
            f"````\n```\n{_IMAGE}\n```\n````",
            "```\nNone — example reason\n```",
            "`None — example reason`",
            "![Page](http://example.com/a.png)",
            '<img src="http://example.com/a.png">',
            '<img data-src="https://example.com/a.png">',
            "![Page](https://example.com/a.png",
            '<img src="https://example.com/a.png"',
            "<img src=\"https://example.com/a.png'>",
        ):
            with self.subTest(section):
                self.assertFalse(cli.has_screenshots_or_waiver(_body(section)))

    def test_ignores_images_outside_the_section(self) -> None:
        self.assertFalse(cli.has_screenshots_or_waiver(f"## Summary\n{_IMAGE}\n"))
        self.assertFalse(cli.has_screenshots_or_waiver(""))

    def test_comment_markers_in_earlier_sections_do_not_hide_the_section(self) -> None:
        for earlier in (
            "```html\n<!-- unclosed\n```",
            "Strips `<!--` markers.",
            "An unclosed <!-- comment.",
        ):
            with self.subTest(earlier):
                body = _body(_IMAGE).replace("A thing.", earlier)
                self.assertTrue(cli.has_screenshots_or_waiver(body))

    def test_hostile_text_is_scanned_in_bounded_time(self) -> None:
        size = 65_536  # GitHub's limit for a PR description.
        units = ("<img ", "![", "`", "` ", "<!--", '<img src="https://a" ', "![a](https://")
        texts = [unit * (size // len(unit)) for unit in units]
        texts += [f"## {'#' * size}x", f"## a{' ' * size}x"]
        for text in texts:
            with self.subTest(text[:20]):
                start = time.monotonic()
                cli.has_screenshots_or_waiver(_body(text))
                self.assertLess(time.monotonic() - start, 5.0)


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
            "XMC_BYPASS_VENV": "1",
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
        old, new = "cmd/ui/app/old.ts", "cmd/ui/app/new.ts"
        for label, command, want in (
            ("delete", ("rm", "-q", old), [old]),
            ("move out", ("mv", old, "moved.ts"), [old]),
            ("rename", ("mv", old, new), [new, old]),
        ):
            with self.subTest(label):
                self._git("switch", "-q", "-C", "feature", "main")
                self._git(*command)
                self._git("commit", "-q", "-m", label)
                with self.assertRaisesRegex(HandledError, "production UI file") as ctx:
                    self._check("")
                self.assertEqual(ctx.exception.details, {"ui_files": want})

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
        with self.assertRaisesRegex(HandledError, "bad revision"):
            cli.changed_files("missing")
        args = argparse.Namespace(body_file=str(self.repo / "absent.md"), base_ref="main")
        for path in ("docs/a.md", "cmd/ui/app/page.ts"):
            self._commit(path)
            with (
                self.subTest(path),
                self.assertRaisesRegex(HandledError, "Cannot read PR body file"),
            ):
                cli.check_pr_screenshots(args)

    def test_rejects_refs_that_git_could_read_as_options(self) -> None:
        for ref in (f"--output={self.repo}/pwned", "-z", "", "a\0b", "main\n", "a b"):
            with self.subTest(ref), self.assertRaisesRegex(HandledError, "Invalid base ref"):
                cli.changed_files(ref)
        self.assertEqual(list(self.repo.glob("pwned*")), [])
        self._commit("docs/a.md")
        self.assertEqual(cli.changed_files("HEAD^1"), ["docs/a.md"])

    def test_undecodable_file_names_do_not_crash(self) -> None:
        with open(os.fsencode(self.repo) + b"/\xff.ts", "wb"):
            pass
        self._git("add", "-A")
        self._git("commit", "-q", "-m", "odd name")
        self.assertEqual(cli.changed_files("main"), ["\ufffd.ts"])

    def _run_main(self, stdin: str) -> tuple[int, dict]:
        out, err = io.StringIO(), io.StringIO()
        argv = ["check_pr_screenshots.py", "--body-file", "-", "--base-ref", "main"]
        with (
            mock.patch("sys.argv", argv),
            mock.patch("sys.stdin", io.StringIO(stdin)),
            mock.patch("sys.stdout", out),
            mock.patch("sys.stderr", err),
            self.assertRaises(SystemExit) as exit_ctx,
        ):
            cli.main()
        code = int(exit_ctx.exception.code or 0)
        used, unused = (err, out) if code else (out, err)
        self.assertEqual(unused.getvalue(), "")
        return code, json.loads(used.getvalue())

    def test_main_reports_exit_code_and_json(self) -> None:
        self._commit("cmd/ui/app/page.ts")

        code, payload = self._run_main("## Summary\nText\n")
        self.assertEqual((code, payload["error_type"]), (1, "handled"))
        self.assertEqual(payload["details"], {"ui_files": ["cmd/ui/app/page.ts"]})
        self.assertIn("None — <reason>", payload["instruction"])

        code, payload = self._run_main(_body(_IMAGE))
        self.assertEqual((code, payload["status"]), (0, "success"))
        self.assertTrue(payload["result"]["required"])

    def test_missing_git_binary_is_a_handled_error(self) -> None:
        with (
            mock.patch.dict(os.environ, {"PATH": ""}),
            self.assertRaisesRegex(HandledError, "Cannot run git"),
        ):
            cli.changed_files("main")


if __name__ == "__main__":
    unittest.main()
