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

"""Verifies cpu-queue LimitRange defaults in production vs local KinD values."""

import os
import re
import subprocess
import unittest

from chart_test_lib import find_chart_dir, render_template, require_helm

_CPU_QUEUE_TEMPLATE = "templates/kueue-dev/cpu-queue.yaml"


def _render_cpu_queue_with_values_file(values_file: str) -> str:
    """Renders cpu-queue.yaml with an explicit values overlay file."""
    command = [
        "helm",
        "template",
        "xmc",
        find_chart_dir(),
        "-f",
        values_file,
        "--show-only",
        _CPU_QUEUE_TEMPLATE,
    ]
    try:
        result = subprocess.run(command, capture_output=True, text=True, check=True)
    except subprocess.CalledProcessError as error:
        raise RuntimeError(
            f"`{' '.join(command)}` failed:\nstdout: {error.stdout}\nstderr: {error.stderr}"
        ) from error
    return result.stdout


class LocalLimitRangeTest(unittest.TestCase):
    """Checks that values-local.yaml lowers cpu-queue defaultRequest without altering prod."""

    @classmethod
    def setUpClass(cls) -> None:
        require_helm()

    def test_production_defaults_preserved(self) -> None:
        manifest = render_template(_CPU_QUEUE_TEMPLATE, {})

        self.assertRegex(
            manifest,
            r'defaultRequest:\s*\n\s+cpu: "500m"\s*\n\s+memory: "2Gi"',
        )
        self.assertRegex(
            manifest,
            r'max:\s*\n\s+cpu: "4"\s*\n\s+memory: "16Gi"',
        )

    def test_local_values_lower_cpu_queue_default_request(self) -> None:
        local_values = os.path.join(find_chart_dir(), "values-local.yaml")
        manifest = _render_cpu_queue_with_values_file(local_values)

        self.assertRegex(
            manifest,
            r'defaultRequest:\s*\n\s+cpu: "50m"\s*\n\s+memory: "64Mi"',
        )
        self.assertRegex(
            manifest,
            r'max:\s*\n\s+cpu: "4"\s*\n\s+memory: "16Gi"',
        )
        self.assertIsNotNone(re.search(r"name:\s+cpu-flavor\b", manifest))


if __name__ == "__main__":
    unittest.main()
