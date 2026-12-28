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

"""Unit tests for test_hpo_e2e.py helper logic."""

from __future__ import annotations

import subprocess
import types
import unittest
from unittest.mock import patch

from test.e2e import test_hpo_e2e as hpo
from test.e2e.lib.jobset_verifier import E2E_IMAGE


def _fake_study(
    *,
    exp_type: int = 2,
    budget: int = 1000,
    has_tpl: bool = True,
    args: list[str] | None = None,
    sev: int = 2,
    msg_text: str | None = None,
) -> types.SimpleNamespace:
    job_args = ["sh", "-c", "echo lr=${trial.lr}"] if args is None else args
    job = types.SimpleNamespace(spec=types.SimpleNamespace(image=E2E_IMAGE, args_list=job_args))
    exe = types.SimpleNamespace(jobset=types.SimpleNamespace(jobs=[job]))
    cfg = types.SimpleNamespace(
        max_trial_budget=budget,
        trial_template=types.SimpleNamespace(executable=exe),
        HasField=lambda f: f == "trial_template" and has_tpl,
    )
    default_msg = f"{hpo.CLAMP_WARNING_SUBSTRING}; uses experimental components: hpo, vizier"
    msg = types.SimpleNamespace(
        severity=sev, user_facing_text=default_msg if msg_text is None else msg_text
    )
    return types.SimpleNamespace(
        experiment_type=exp_type,
        study_config=cfg,
        status=types.SimpleNamespace(structured_status_message=msg),
    )


class TestHpoE2EHelpers(unittest.TestCase):
    """Tests for pure and mocked helper functions in test_hpo_e2e.py."""

    def test_sdk_env_conditions_and_cel_rejection(self) -> None:
        env = hpo.build_hpo_sdk_env("127.0.0.1:50051", "tok", base_env={"PATH": "/bin"})
        want = {
            "XMANAGER_ENDPOINT": "127.0.0.1:50051",
            "XMANAGER_INSECURE_GRPC": "true",
            "XMC_AUTH_TOKEN": "tok",
            "XMC_USER_EMAIL": "admin@xmc.local",
            "XMC_DOMAIN": "localhost:8080",
        }
        self.assertLessEqual(want.items(), env.items())

        conds = [
            {"type": "Ready", "status": "True"},
            {"type": "DependenciesReady", "status": "False"},
        ]
        comp = {"status": {"conditions": conds}}
        self.assertEqual(hpo.component_condition_status(comp, "Ready"), "True")
        self.assertEqual(hpo.component_condition_status(comp, "DependenciesReady"), "False")
        self.assertIsNone(hpo.component_condition_status(comp, "Missing"))

        manifest = hpo.unacknowledged_experimental_component_yaml()
        self.assertIn("stability: EXPERIMENTAL", manifest)
        self.assertNotIn("acknowledgeExperimental", manifest)

        rej = subprocess.CompletedProcess(["kubectl"], 1, "", "acknowledgeExperimental required")
        with patch.object(hpo, "_kubectl", return_value=rej) as mock_k:
            hpo.assert_cel_rejects_unacknowledged_experimental("kind-xmc-e2e")
        self.assertIn("--dry-run=server", mock_k.call_args.args)
        ok = subprocess.CompletedProcess(["kubectl"], 0, "", "")
        with patch.object(hpo, "_kubectl", return_value=ok):
            self.assertRaises(
                AssertionError, hpo.assert_cel_rejects_unacknowledged_experimental, "kind-xmc-e2e"
            )

    def test_assert_study_persisted_validates_all_invariants(self) -> None:
        hpo.assert_study_persisted(_fake_study())
        for name, bad in (
            ("type", _fake_study(exp_type=1)),
            ("budget", _fake_study(budget=5000)),
            ("template", _fake_study(has_tpl=False)),
            ("placeholder", _fake_study(args=["--lr=0.01"])),
            ("severity", _fake_study(sev=1)),
            ("clamp", _fake_study(msg_text="uses experimental components: hpo, vizier")),
            ("exp", _fake_study(msg_text=hpo.CLAMP_WARNING_SUBSTRING)),
        ):
            with self.subTest(case=name), self.assertRaises(AssertionError):
                hpo.assert_study_persisted(bad)

    def test_vizier_probe_reconcile_ticks_and_allowed_emails(self) -> None:
        raw = '[{"name": "owners/xmc/studies/study-7", "display_name": "study-7"}]\n'
        proc = subprocess.CompletedProcess(["kubectl"], 0, raw, "")
        with patch.object(hpo, "_kubectl", return_value=proc) as mock_k:
            studies = hpo.read_vizier_studies("kind-xmc-e2e")
        self.assertEqual(
            studies, [{"name": "owners/xmc/studies/study-7", "display_name": "study-7"}]
        )
        want = ("kind-xmc-e2e", "exec", "deploy/vizier", "-i", "--", "python", "-", "owners/xmc")
        self.assertEqual(mock_k.call_args.args, want)
        self.assertRaises(ValueError, hpo.parse_vizier_studies_json, '{"not": "a list"}')

        logs = (
            "INFO Registered active study in Vizier vizier_study=owners/xmc/studies/study-42\n"
            "INFO Registered active study in Vizier vizier_study=owners/xmc/studies/study-99\n"
            "INFO Registered active study in Vizier vizier_study=owners/xmc/studies/study-42\n"
        )
        self.assertEqual(hpo.count_study_reconcile_ticks(logs, 42), 2)
        self.assertEqual(hpo.count_study_reconcile_ticks(logs, 7), 0)

        env_item = {"name": "ALLOWED_EMAILS", "value": "admin@xmc.local, viewer@xmc.local"}
        deploy = {"spec": {"template": {"spec": {"containers": [{"env": [env_item]}]}}}}
        self.assertEqual(
            hpo.extract_allowed_emails_from_deployment(deploy),
            ["admin@xmc.local", "viewer@xmc.local"],
        )


if __name__ == "__main__":
    unittest.main()
