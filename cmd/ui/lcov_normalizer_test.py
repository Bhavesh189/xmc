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
"""Unit tests for cmd/ui/lcov_normalizer.py and cmd/ui/angular.json LCOV config."""

import io
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

_DIR = os.path.dirname(os.path.abspath(__file__))
if _DIR not in sys.path:
    sys.path.insert(0, _DIR)

import lcov_normalizer  # noqa: E402


class NormalizeLcovPathsTest(unittest.TestCase):
    """Tests for lcov_normalizer.normalize_lcov_paths."""

    def test_prefixes_relative_sf_paths_and_preserves_other_records(self):
        raw = (
            "TN:\nSF:app/home/home.component.ts\nFN:10,render\nDA:10,1\nLF:1\nLH:1\nend_of_record\n"
        )
        expected = (
            "TN:\n"
            "SF:cmd/ui/app/home/home.component.ts\n"
            "FN:10,render\n"
            "DA:10,1\n"
            "LF:1\n"
            "LH:1\n"
            "end_of_record\n"
        )
        self.assertEqual(lcov_normalizer.normalize_lcov_paths(raw, "cmd/ui"), expected)

    def test_is_idempotent_for_already_prefixed_paths(self):
        already_prefixed = "TN:\nSF:cmd/ui/app/home/home.component.ts\nDA:1,1\nend_of_record\n"
        once = lcov_normalizer.normalize_lcov_paths(already_prefixed, "cmd/ui")
        twice = lcov_normalizer.normalize_lcov_paths(once, "cmd/ui")
        self.assertEqual(once, already_prefixed)
        self.assertEqual(twice, already_prefixed)

    def test_resolves_parent_and_sibling_paths_and_stays_idempotent(self):
        raw = "SF:../../shared/foo.ts\nSF:../other/bar.ts\nSF:app/home.ts\n"
        expected = "SF:shared/foo.ts\nSF:cmd/other/bar.ts\nSF:cmd/ui/app/home.ts\n"
        once = lcov_normalizer.normalize_lcov_paths(raw, "cmd/ui")
        twice = lcov_normalizer.normalize_lcov_paths(once, "cmd/ui")
        self.assertEqual(once, expected)
        self.assertEqual(twice, expected)

    def test_preserves_repo_root_sibling_paths_when_report_already_normalized(self):
        already_normalized = "SF:shared/foo.ts\nSF:cmd/ui/app/home.ts\n"
        self.assertEqual(
            lcov_normalizer.normalize_lcov_paths(already_normalized, "cmd/ui"),
            already_normalized,
        )

    def test_handles_dot_slash_prefix_and_windows_separators(self):
        cases = [
            ("SF:./app/a.ts\n", "cmd/ui", "SF:cmd/ui/app/a.ts\n"),
            ("SF:././app/a.ts\n", "./cmd/ui/", "SF:cmd/ui/app/a.ts\n"),
            ("SF:./cmd/ui/app/a.ts\n", "cmd/ui", "SF:cmd/ui/app/a.ts\n"),
            ("SF:cmd/ui\n", "cmd/ui", "SF:cmd/ui\n"),
            ("SF:app\\nested\\a.ts\n", "cmd\\ui\\", "SF:cmd/ui/app/nested/a.ts\n"),
            ("SF:cmd/ui_extra/a.ts\n", "cmd/ui", "SF:cmd/ui/cmd/ui_extra/a.ts\n"),
        ]
        for raw, prefix, expected in cases:
            with self.subTest(raw=raw, prefix=prefix):
                self.assertEqual(lcov_normalizer.normalize_lcov_paths(raw, prefix), expected)

    def test_leaves_absolute_sentinel_empty_and_malformed_lines_unchanged(self):
        cases = [
            "SF:/workspace/cmd/ui/app/a.ts\n",
            "SF:\\\\server\\share\\a.ts\n",
            "SF:C:\\work\\cmd\\ui\\app\\a.ts\n",
            "SF:C:/work/cmd/ui/app/a.ts\n",
            "SF:..\n",
            "SF:.\n",
            "SF:\n",
            "not-an-lcov-record\n",
            "",
        ]
        for raw in cases:
            with self.subTest(raw=raw):
                self.assertEqual(lcov_normalizer.normalize_lcov_paths(raw, "cmd/ui"), raw)

    def test_empty_or_dot_prefix_returns_input_unchanged(self):
        raw = "SF:app/a.ts\nDA:1,1\nend_of_record\n"
        for prefix in ("", ".", "./", "/"):
            with self.subTest(prefix=prefix):
                self.assertEqual(lcov_normalizer.normalize_lcov_paths(raw, prefix), raw)

    def test_preserves_crlf_missing_trailing_newline_and_multibyte_paths(self):
        crlf = "TN:\r\nSF:app/café/日本語.ts\r\nend_of_record\r\n"
        self.assertEqual(
            lcov_normalizer.normalize_lcov_paths(crlf, "cmd/ui"),
            "TN:\r\nSF:cmd/ui/app/café/日本語.ts\r\nend_of_record\r\n",
        )
        no_newline = "SF:app/main.ts"
        self.assertEqual(
            lcov_normalizer.normalize_lcov_paths(no_newline, "cmd/ui"),
            "SF:cmd/ui/app/main.ts",
        )


class NormalizeLcovCliTest(unittest.TestCase):
    """Tests for lcov_normalizer.normalize_lcov_file and CLI main()."""

    def test_cli_writes_output_file_without_mutating_input(self):
        with tempfile.TemporaryDirectory() as tmp_dir:
            src = Path(tmp_dir) / "lcov.info"
            dst = Path(tmp_dir) / "nested" / "normalized.info"
            raw = "SF:app/foo.ts\nDA:1,1\nend_of_record\n"
            src.write_text(raw, encoding="utf-8")

            rc = lcov_normalizer.main(["--prefix", "cmd/ui", "--output", str(dst), str(src)])

            self.assertEqual(rc, 0)
            self.assertEqual(src.read_text(encoding="utf-8"), raw)
            self.assertEqual(
                dst.read_text(encoding="utf-8"),
                "SF:cmd/ui/app/foo.ts\nDA:1,1\nend_of_record\n",
            )

    def test_cli_in_place_overwrites_file_idempotently(self):
        with tempfile.TemporaryDirectory() as tmp_dir:
            src = Path(tmp_dir) / "lcov.info"
            src.write_text("SF:app/foo.ts\nDA:1,1\nend_of_record\n", encoding="utf-8")

            self.assertEqual(lcov_normalizer.main(["--in-place", str(src)]), 0)
            first = src.read_text(encoding="utf-8")
            self.assertEqual(first, "SF:cmd/ui/app/foo.ts\nDA:1,1\nend_of_record\n")

            self.assertEqual(lcov_normalizer.main(["--in-place", str(src)]), 0)
            self.assertEqual(src.read_text(encoding="utf-8"), first)

    def test_cli_defaults_to_stdout(self):
        with tempfile.TemporaryDirectory() as tmp_dir:
            src = Path(tmp_dir) / "lcov.info"
            src.write_text("SF:app/foo.ts\n", encoding="utf-8")
            stdout = io.StringIO()

            with mock.patch.object(sys, "stdout", stdout):
                rc = lcov_normalizer.main([str(src)])

            self.assertEqual(rc, 0)
            self.assertEqual(stdout.getvalue(), "SF:cmd/ui/app/foo.ts\n")

    def test_cli_returns_nonzero_on_missing_input_file(self):
        with tempfile.TemporaryDirectory() as tmp_dir:
            missing = Path(tmp_dir) / "does-not-exist.info"
            stderr = io.StringIO()

            with mock.patch.object(sys, "stderr", stderr):
                rc = lcov_normalizer.main([str(missing)])

            self.assertEqual(rc, 1)
            self.assertIn("Failed to normalize LCOV report", stderr.getvalue())


class AngularJsonLcovConfigTest(unittest.TestCase):
    """Regression guard ensuring cmd/ui/angular.json emits repo-root-relative LCOV paths."""

    def test_angular_json_configures_lcovonly_project_root_at_repo_root(self):
        angular_json = Path(_DIR) / "angular.json"
        config = json.loads(angular_json.read_text(encoding="utf-8"))
        reporters = config["projects"]["xmc-ui"]["architect"]["test"]["options"][
            "coverageReporters"
        ]
        self.assertIn(["lcovonly", {"projectRoot": "../.."}], reporters)


if __name__ == "__main__":
    unittest.main()
