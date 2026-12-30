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

"""Holds the chart's Workload Identity annotations and the blueprint's bindings in step.

Annotating a Kubernetes service account with iam.gke.io/gcp-service-account only declares which
Google service account its pods want to act as. The pods can actually mint tokens for it once the
blueprint also grants roles/iam.workloadIdentityUser on that Google account, and the two live in
different files. The dashboard service shipped with the annotation and without the binding, so its
calls reached Google with no identity attached and came back PermissionDenied at runtime. Nothing
in either file makes that omission visible, which is what this suite is for.
"""

import os
import re
import unittest

from chart_test_lib import (
    BLUEPRINT_PATH,
    extract_module_block,
    find_repo_file,
    render_chart,
    require_helm,
)

# Every deployment the chart gates behind a toggle, turned on together: a service account that only
# renders for one release still needs its binding, so the suite has to see all of them at once. The
# Google service account emails are placeholders; only the presence of the annotation matters here.
ALL_SERVICES_ENABLED = {
    "gcpServiceAccount": "xmc-wl-sa@example.iam.gserviceaccount.com",
    "dashboardServiceDeployment.enabled": "true",
    "dashboardService.gcpServiceAccount": "xmc-wl-sa@example.iam.gserviceaccount.com",
    "healthServiceDeployment.enabled": "true",
    "healthService.gcpServiceAccount": "xmc-hs-sa@example.iam.gserviceaccount.com",
    "logMonitorDeployment.enabled": "true",
    "logMonitor.gcpServiceAccount": "xmc-lm-sa@example.iam.gserviceaccount.com",
    "rodDeployment.enabled": "true",
    "ui.enabled": "true",
}

HPO_COMPONENT_CHART_PATH = os.path.join("deploy", "profiles", "stable-2026b", "components", "hpo")
HPO_COMPONENT_VALUES = {
    "hpoDeployment.enabled": "true",
    "hpoDeployment.redisAddr": "redis-service.xmc.svc.cluster.local:6379",
    "hpoDeployment.essAddr": "grpc-service:50051",
    "hpoDeployment.essAudience": "test-ess-audience",
    "hpoDeployment.studyControllerServiceAccount": "xmc-sc-sa@example.iam.gserviceaccount.com",
}
INGESTION_GATEWAY_COMPONENT_CHART_PATH = os.path.join(
    "deploy", "profiles", "stable-2026b", "components", "ingestion-gateway"
)
INGESTION_GATEWAY_COMPONENT_VALUES = {
    "ingestionGatewayDeployment.enabled": "true",
    "ingestionGatewayDeployment.requireAuth": "true",
    "ingestionGatewayDeployment.secretsCsiEnabled": "true",
    "ingestionGatewayDeployment.gcpServiceAccount": "xmc-wl-sa@example.iam.gserviceaccount.com",
}

# Manifests are matched with regexes rather than parsed, because the chart suites run under the
# host interpreter in CI and a YAML parser is not among the dependencies that guarantees.
_SERVICE_ACCOUNT_KIND = re.compile(r"^kind:\s*ServiceAccount\s*$", re.MULTILINE)
_WORKLOAD_IDENTITY_ANNOTATION = re.compile(
    r"^\s+iam\.gke\.io/gcp-service-account:\s*\S", re.MULTILINE
)
# Stopping at the first space or '#' rather than anchoring to end-of-line: a trailing inline
# comment would make an anchored pattern fail the whole line, dropping that account from the set
# and turning a real gap into a vacuous pass. The blueprint the bound names come from is
# hand-written, so a comment beside a value is entirely plausible there.
_METADATA_NAME = re.compile(r"^\s{2}name:\s*([^\s#]+)", re.MULTILINE)
_BOUND_NAME = re.compile(r"^\s*k8s_service_account_name:\s*([^\s#]+)", re.MULTILINE)


def annotated_service_accounts(manifests: str) -> set[str]:
    """Returns the names of the rendered service accounts that ask to act as a Google account."""
    names = set()
    # Trailing whitespace after a separator is legal YAML and would silently merge two documents
    # into one, which would then be searched for a name that belongs to the wrong resource.
    for document in re.split(r"^---\s*$", manifests, flags=re.MULTILINE):
        if not _SERVICE_ACCOUNT_KIND.search(document):
            continue
        if not _WORKLOAD_IDENTITY_ANNOTATION.search(document):
            continue
        name = _METADATA_NAME.search(document)
        if name:
            names.add(name.group(1).strip("\"'"))
    return names


def bound_service_accounts(blueprint: str) -> set[str]:
    """Returns the Kubernetes service account names the blueprint declares bindings for."""
    return {match.strip("\"'") for match in _BOUND_NAME.findall(blueprint)}


class WorkloadIdentityBindingTest(unittest.TestCase):
    """Covers the chart-to-blueprint agreement that gives annotated pods a usable identity."""

    blueprint_text: str
    bound: set[str]
    annotated: set[str]

    @classmethod
    def setUpClass(cls) -> None:
        require_helm()
        with open(find_repo_file(BLUEPRINT_PATH), encoding="utf-8") as blueprint:
            cls.blueprint_text = blueprint.read()
        cls.bound = bound_service_accounts(cls.blueprint_text)
        cls.annotated = (
            annotated_service_accounts(render_chart(ALL_SERVICES_ENABLED))
            | annotated_service_accounts(
                render_chart(
                    HPO_COMPONENT_VALUES,
                    chart_dir=HPO_COMPONENT_CHART_PATH,
                    release_name="xmc-cmp-hpo",
                )
            )
            | annotated_service_accounts(
                render_chart(
                    INGESTION_GATEWAY_COMPONENT_VALUES,
                    chart_dir=INGESTION_GATEWAY_COMPONENT_CHART_PATH,
                    release_name="xmc-cmp-ingestion-gateway",
                )
            )
        )

    def test_the_chart_annotates_service_accounts(self) -> None:
        """Guards the two set comparisons below from passing on an empty rendering."""
        self.assertIn("experiment-server", self.annotated)
        self.assertIn("rod-data-provider-service-account", self.annotated)
        self.assertIn("dashboard-service-account", self.annotated)
        self.assertIn("xmc-bridge-sa", self.annotated)
        self.assertIn("xmc-study-controller", self.annotated)
        self.assertIn("ingestion-gateway-service-account", self.annotated)

    def test_rod_binding_targets_spanner_workload_service_account(self) -> None:
        """Verifies ROD binds to workload_service_account, which holds Spanner databaseUser."""
        rod_block = extract_module_block(self.blueprint_text, "xmc_wi_binding_rod")
        self.assertRegex(
            rod_block,
            re.compile(
                r"^\s+k8s_service_account_name:\s*rod-data-provider-service-account\s*$",
                re.MULTILINE,
            ),
        )
        self.assertRegex(
            rod_block,
            re.compile(
                r"^\s+service_account_email:\s*\$\(workload_service_account\.service_account_email\)\s*$",
                re.MULTILINE,
            ),
        )
        spanner_block = extract_module_block(self.blueprint_text, "db_spanner")
        ess_match = re.search(
            r"(?ms)^(?P<indent>[ \t]+)ess:\s*\n(?P<body>.*?)(?=^(?P=indent)\S|\Z)",
            spanner_block,
        )
        self.assertIsNotNone(ess_match, "ess database block not found in db_spanner")
        assert ess_match is not None
        ess_block = ess_match.group("body")
        self.assertNotIn("xids-db-", ess_block)
        self.assertRegex(
            ess_block,
            re.compile(
                r'role:\s*roles/spanner\.databaseUser\s*\n\s+member:\s*"serviceAccount:\$\(workload_service_account\.service_account_email\)"',
                re.MULTILINE,
            ),
        )

    def test_every_annotated_service_account_is_bound(self) -> None:
        """An annotation without a binding is what made the dashboard service unauthenticated."""
        self.assertEqual(
            set(),
            self.annotated - self.bound,
            f"these service accounts are annotated in deploy/helm or {HPO_COMPONENT_CHART_PATH} "
            f"but have no workload_identity_binding in {BLUEPRINT_PATH}",
        )

    def test_every_binding_names_an_annotated_service_account(self) -> None:
        """A binding whose service account no longer exists is dead IAM grant on the project."""
        self.assertEqual(
            set(),
            self.bound - self.annotated,
            f"{BLUEPRINT_PATH} binds these service accounts, but no template in deploy/helm or "
            f"{HPO_COMPONENT_CHART_PATH} renders a service account by that name carrying the "
            "annotation",
        )

    def test_ingestion_gateway_binding_does_not_use_workload_service_account(self) -> None:
        """Verifies ingestion-gateway binds to its dedicated least-privilege GSA, not xmc-wl-sa."""
        ig_block = extract_module_block(self.blueprint_text, "xmc_wi_binding_ingestion_gateway")
        self.assertNotIn("workload_service_account", ig_block)
        self.assertIn("ingestion_gateway_service_account.service_account_email", ig_block)
        sa_block = extract_module_block(self.blueprint_text, "ingestion_gateway_service_account")
        self.assertRegex(
            sa_block,
            re.compile(r"^\s+project_roles:\s*\[\]\s*$", re.MULTILINE),
        )


if __name__ == "__main__":
    unittest.main()
