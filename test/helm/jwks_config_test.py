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

"""Verifies dashboard-config and health-config render JWKS URLs matching ESS/XID."""

import unittest

from chart_test_lib import render_template, require_helm

SERVICE_CONFIGMAPS: tuple[tuple[str, str, dict[str, str]], ...] = (
    (
        "templates/dashboard-service/configmap.yaml",
        "dashboard_jwks_url",
        {"dashboardServiceDeployment.enabled": "true"},
    ),
    (
        "templates/health-service/configmap.yaml",
        "health_jwks_url",
        {"healthServiceDeployment.enabled": "true"},
    ),
)


class JwksConfigTest(unittest.TestCase):
    """Asserts dashboard-config and health-config render JWKS URLs in non-dev deployments."""

    @classmethod
    def setUpClass(cls) -> None:
        require_helm()

    def test_jwks_url_resolution_matrix(self) -> None:
        """Explicit auth.jwksUrl overrides auth.issuerUrl; unset values render empty strings."""
        cases: tuple[tuple[str, dict[str, str], str], ...] = (
            (
                "explicit-jwks-overrides-issuer",
                {
                    "isDevEnvironment": "false",
                    "auth.jwksUrl": "https://auth.example.com/.well-known/jwks.json",
                    "auth.issuerUrl": "https://auth.example.com/dex",
                },
                "https://auth.example.com/.well-known/jwks.json",
            ),
            (
                "issuer-fallback-non-dev-trims-slash",
                {
                    "isDevEnvironment": "false",
                    "auth.issuerUrl": "https://auth.example.com/dex/",
                },
                "https://auth.example.com/dex/keys",
            ),
            (
                "unset-renders-empty",
                {"isDevEnvironment": "false"},
                "",
            ),
        )
        for template, key, enable_values in SERVICE_CONFIGMAPS:
            for case_name, auth_values, want in cases:
                with self.subTest(key=key, case=case_name):
                    manifest = render_template(template, {**enable_values, **auth_values})
                    self.assertIn(f'{key}: "{want}"', manifest)


if __name__ == "__main__":
    unittest.main()
