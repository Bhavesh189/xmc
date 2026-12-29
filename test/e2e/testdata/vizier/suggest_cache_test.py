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

"""Tests for suggest_cache."""

import unittest

import suggest_cache


class InstallSuggestCacheClearTest(unittest.TestCase):
    def test_clears_caches_after_each_suggestion_and_preserves_return_value(self):
        events: list[str] = []

        class FakeServicer:
            def SuggestTrials(
                self, request: str, context: str | None = None
            ) -> tuple[str, str | None]:
                events.append(f"suggest:{request}:{context}")
                return (request, context)

        def clear_caches() -> None:
            events.append("clear")

        suggest_cache.install_suggest_cache_clear(FakeServicer, clear_caches)
        servicer = FakeServicer()

        first = servicer.SuggestTrials("req-1", "ctx-1")
        second = servicer.SuggestTrials("req-2")

        self.assertEqual(first, ("req-1", "ctx-1"))
        self.assertEqual(second, ("req-2", None))
        self.assertEqual(
            events,
            ["suggest:req-1:ctx-1", "clear", "suggest:req-2:None", "clear"],
        )

    def test_clears_caches_when_suggest_trials_raises(self):
        cleared = 0

        class FailingServicer:
            def SuggestTrials(self, _request: str, _context: object = None) -> object:
                raise RuntimeError("designer failure")

        def clear_caches() -> None:
            nonlocal cleared
            cleared += 1

        suggest_cache.install_suggest_cache_clear(FailingServicer, clear_caches)
        servicer = FailingServicer()

        with self.assertRaisesRegex(RuntimeError, "designer failure"):
            servicer.SuggestTrials("req-fail")

        self.assertEqual(cleared, 1)

    def test_clear_caches_failure_logs_warning_and_preserves_result_or_error(self):
        class FakeServicer:
            def SuggestTrials(self, request: str, _context: object = None) -> str:
                if request == "fail":
                    raise RuntimeError("designer failure")
                return f"ok:{request}"

        def failing_clear_caches() -> None:
            raise OSError("cache clear failed")

        suggest_cache.install_suggest_cache_clear(FakeServicer, failing_clear_caches)
        servicer = FakeServicer()

        with self.assertLogs(suggest_cache.__name__, level="WARNING") as logs:
            self.assertEqual(servicer.SuggestTrials("req-1"), "ok:req-1")
        self.assertTrue(any("Failed to clear caches" in line for line in logs.output))

        with (
            self.assertLogs(suggest_cache.__name__, level="WARNING") as err_logs,
            self.assertRaisesRegex(RuntimeError, "designer failure"),
        ):
            servicer.SuggestTrials("fail")
        self.assertTrue(any("Failed to clear caches" in line for line in err_logs.output))


if __name__ == "__main__":
    unittest.main()
