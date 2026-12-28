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

"""Unit tests for S1.3 walking-skeleton HPO KinD E2E validators and probes."""

from __future__ import annotations

import json
import subprocess
import types
import unittest
from typing import Any
from unittest.mock import patch

from test.e2e.lib import hpo_s1_3 as s13


def _fake_wu(
    wid: int,
    trial_id: str,
    state: int = 10,
    params: dict[str, Any] | None = None,
    xid: int = 7,
) -> types.SimpleNamespace:
    ns = types.SimpleNamespace
    return ns(
        name=f"experiments/{xid}/workUnits/{wid}",
        trial_id=trial_id,
        parameters=params or {},
        current_work_unit_execution=ns(status=ns(state=state)),
    )


def _fake_exp(
    *,
    launch: int = s13.LAUNCH_STATE_COMPLETED,
    active: int = s13.ACTIVE_STATE_INACTIVE,
    pending: bool = False,
) -> types.SimpleNamespace:
    ns = types.SimpleNamespace
    return ns(
        status=ns(launch_state=launch, active_state=active, study_finalization_pending=pending)
    )


def _fake_jobset(
    name: str,
    replicated_jobs: list[dict[str, Any]],
    wid: str = "1",
) -> dict[str, Any]:
    return {
        "metadata": {"name": name, "labels": {"xmc.google.com/work-unit-id": wid}},
        "spec": {
            "replicatedJobs": [
                {"template": {"spec": {"template": {"spec": pod_spec}}}}
                for pod_spec in replicated_jobs
            ]
        },
    }


class TestHpoS13Validators(unittest.TestCase):
    """Tests for pure S1.3 assertion and parsing helpers."""

    def test_format_trial_param_value_and_extract_params(self) -> None:
        self.assertEqual(s13.format_trial_param_value(16.0), "16")
        self.assertEqual(s13.format_trial_param_value(-0.0), "0")
        self.assertEqual(s13.format_trial_param_value(32), "32")
        self.assertEqual(s13.format_trial_param_value(0.01), "0.01")
        self.assertEqual(s13.format_trial_param_value("adam"), "adam")
        for bad in (True, None, float("nan"), float("inf")):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                s13.format_trial_param_value(bad)

        wu = _fake_wu(1, "1", params={"bs": 16.0, "opt": "adam"})
        self.assertEqual(s13.extract_work_unit_params(wu), {"bs": "16", "opt": "adam"})

        # Protobuf-like Struct.fields extraction.
        ns = types.SimpleNamespace
        num_val = ns(WhichOneof=lambda _: "number_value", number_value=32.0)
        str_val = ns(WhichOneof=lambda _: "string_value", string_value="sgd")
        proto_wu = ns(parameters=ns(fields={"bs": num_val, "opt": str_val}))
        self.assertEqual(s13.extract_work_unit_params(proto_wu), {"bs": "32", "opt": "sgd"})

    def test_concurrency_bound_pass_and_fail(self) -> None:
        two_active = [
            _fake_wu(1, "1", state=4),  # RUNNING
            _fake_wu(2, "2", state=2),  # SCHEDULING
            _fake_wu(3, "3", state=10),  # COMPLETED
            _fake_wu(4, "4", state=11),  # FAILED
            _fake_wu(5, "5", state=8),  # STOPPED
        ]
        self.assertEqual(s13.count_active_work_units(two_active), 2)
        s13.assert_trial_concurrency_bound(two_active, max_parallel=2)

        three_active = [*two_active, _fake_wu(6, "6", state=1)]  # INITIALIZING
        self.assertEqual(s13.count_active_work_units(three_active), 3)
        with self.assertRaises(AssertionError):
            s13.assert_trial_concurrency_bound(three_active, max_parallel=2)

    def test_distinct_trials_and_jobsets(self) -> None:
        wus = [_fake_wu(i, str(i)) for i in range(1, 6)]
        jss = [_fake_jobset(f"js-{i}", [{"containers": []}], str(i)) for i in range(1, 6)]
        s13.assert_distinct_trials_and_jobsets(wus, jss, expected_count=5)

        dup_trial = [*wus[:4], _fake_wu(5, "1")]
        with self.assertRaises(AssertionError):
            s13.assert_distinct_trials_and_jobsets(dup_trial, jss, expected_count=5)

        dup_wu = [*wus[:4], _fake_wu(1, "5")]
        with self.assertRaises(AssertionError):
            s13.assert_distinct_trials_and_jobsets(dup_wu, jss, expected_count=5)

        dup_js = [*jss[:4], _fake_jobset("js-1", [{"containers": []}], "5")]
        with self.assertRaises(AssertionError):
            s13.assert_distinct_trials_and_jobsets(wus, dup_js, expected_count=5)

        with self.assertRaises(ValueError):
            s13.work_unit_id_from_name("invalid/name")

    def test_study_finalization_state_helpers(self) -> None:
        finalized = _fake_exp(
            launch=s13.LAUNCH_STATE_COMPLETED, active=s13.ACTIVE_STATE_INACTIVE, pending=False
        )
        self.assertTrue(s13.is_study_finalized(finalized))
        self.assertFalse(s13.is_study_inactive_pending_finalization(finalized))
        s13.assert_study_finalized(finalized)

        pending = _fake_exp(
            launch=s13.LAUNCH_STATE_COMPLETED, active=s13.ACTIVE_STATE_INACTIVE, pending=True
        )
        self.assertFalse(s13.is_study_finalized(pending))
        self.assertTrue(s13.is_study_inactive_pending_finalization(pending))
        with self.assertRaises(AssertionError):
            s13.assert_study_finalized(pending)

        active = _fake_exp(
            launch=s13.LAUNCH_STATE_LAUNCHING, active=s13.ACTIVE_STATE_ACTIVE, pending=False
        )
        self.assertFalse(s13.is_study_finalized(active))
        self.assertFalse(s13.is_study_inactive_pending_finalization(active))

    def test_vizier_trials_parser_and_assertions(self) -> None:
        raw = json.dumps(
            [
                {
                    "id": "1",
                    "state": "SUCCEEDED",
                    "infeasible_reason": "",
                    "metrics": {"loss": 0.0},
                },
                {
                    "id": "2",
                    "state": "COMPLETED",
                    "infeasible_reason": "",
                    "metrics": {"loss": 0.0},
                },
                {
                    "id": "3",
                    "state": "INFEASIBLE",
                    "infeasible_reason": "work unit failed",
                    "metrics": {},
                },
            ]
        )
        trials = s13.parse_vizier_trials_json(raw)
        s13.assert_vizier_trials_reported(trials, expected_count=3, metric_id="loss")

        with self.assertRaises(ValueError):
            s13.parse_vizier_trials_json('{"not": "list"}')
        with self.assertRaises(AssertionError):
            s13.assert_vizier_trials_reported(trials, expected_count=5, metric_id="loss")
        with self.assertRaises(AssertionError):
            s13.assert_vizier_trials_reported(trials, expected_count=3, metric_id="accuracy")
        active_trial = [{"id": "1", "state": "ACTIVE", "infeasible_reason": "", "metrics": {}}]
        with self.assertRaises(AssertionError):
            s13.assert_vizier_trials_reported(active_trial, expected_count=1, metric_id="loss")

    def test_placeholder_mode_injection_and_no_implicit_env(self) -> None:
        params = {"lr": "0.01", "bs": "16"}
        good_js = _fake_jobset(
            "js-1",
            [
                {
                    "containers": [
                        {
                            "name": "worker",
                            "args": ["sh", "-c", "echo lr=0.01 bs=16 keep=${KEEP_ME}"],
                            "env": [{"name": "XMC_EXPERIMENT_ID", "value": "7"}],
                        }
                    ]
                },
                {
                    "containers": [
                        {"name": "eval", "args": ["sh", "-c", "echo eval_bs=16"], "env": []}
                    ]
                },
            ],
        )
        s13.assert_jobset_placeholder_injection(good_js, params, "${KEEP_ME}")

        for label, bad_pod in (
            ("unresolved", [{"containers": [{"name": "w", "args": ["${trial.lr} ${KEEP_ME}"]}]}]),
            ("missing_keep", [{"containers": [{"name": "w", "args": ["lr=0.01 bs=16"]}]}]),
            (
                "appended_flag",
                [{"containers": [{"name": "w", "args": ["${KEEP_ME}", "--bs=16", "0.01"]}]}],
            ),
            (
                "env_leak",
                [
                    {
                        "containers": [
                            {
                                "name": "w",
                                "args": ["0.01", "16", "${KEEP_ME}"],
                                "env": [{"name": "lr", "value": "0.01"}],
                            }
                        ]
                    }
                ],
            ),
        ):
            with self.subTest(case=label), self.assertRaises(AssertionError):
                s13.assert_jobset_placeholder_injection(
                    _fake_jobset("js", bad_pod), params, "${KEEP_ME}"
                )

    def test_append_mode_sorted_args_and_no_secondary_or_env_leak(self) -> None:
        params = {"zebra": "adam", "alpha": "16"}
        good_js = _fake_jobset(
            "js-append",
            [
                {
                    "containers": [
                        {
                            "name": "worker",
                            "args": ["sh", "-c", 'echo "$@"', "--", "--alpha=16", "--zebra=adam"],
                            "env": [{"name": "XMC_WORK_UNIT_ID", "value": "1"}],
                        },
                        {"name": "sidecar", "args": ["--port=8080"], "env": []},
                    ],
                    "initContainers": [{"name": "init", "args": ["echo", "init"], "env": []}],
                }
            ],
        )
        s13.assert_jobset_append_injection(good_js, params)

        unsorted = _fake_jobset(
            "js-unsorted",
            [{"containers": [{"name": "w", "args": ["--", "--zebra=adam", "--alpha=16"]}]}],
        )
        with self.assertRaises(AssertionError):
            s13.assert_jobset_append_injection(unsorted, params)

        sidecar_leak = _fake_jobset(
            "js-sidecar",
            [
                {
                    "containers": [
                        {"name": "w", "args": ["--", "--alpha=16", "--zebra=adam"]},
                        {"name": "sidecar", "args": ["--alpha=16"]},
                    ]
                }
            ],
        )
        with self.assertRaises(AssertionError):
            s13.assert_jobset_append_injection(sidecar_leak, params)

        env_leak = _fake_jobset(
            "js-env",
            [
                {
                    "containers": [
                        {
                            "name": "w",
                            "args": ["--", "--alpha=16", "--zebra=adam"],
                            "env": [{"name": "alpha", "value": "16"}],
                        }
                    ]
                }
            ],
        )
        with self.assertRaises(AssertionError):
            s13.assert_jobset_append_injection(env_leak, params)

    def test_reconcile_activity_and_kubectl_probes(self) -> None:
        logs = (
            "INFO Registered active study in Vizier vizier_study=owners/xmc/studies/study-12\n"
            "INFO Registered active study in Vizier vizier_study=owners/xmc/studies/study-99\n"
            "INFO Finalizing inactive study in Vizier vizier_study=owners/xmc/studies/study-12\n"
        )
        self.assertEqual(s13.count_study_reconcile_activity(logs, 12), 2)
        self.assertEqual(s13.count_study_reconcile_activity(logs, 1), 0)
        self.assertEqual(s13.count_study_reconcile_activity(logs, 7), 0)

        ok_redis = subprocess.CompletedProcess(["kubectl"], 0, "\n", "")
        with patch.object(s13, "_kubectl", return_value=ok_redis):
            s13.assert_no_pending_redis_tick("kind-xmc-e2e", 12)

        pending_redis = subprocess.CompletedProcess(["kubectl"], 0, "1735390000000\n", "")
        with patch.object(s13, "_kubectl", return_value=pending_redis):
            with self.assertRaises(AssertionError):
                s13.assert_no_pending_redis_tick("kind-xmc-e2e", 12)

        viz_raw = json.dumps([{"id": "1", "state": "SUCCEEDED", "metrics": {"loss": 0.0}}])
        with patch.object(
            s13, "_kubectl", return_value=subprocess.CompletedProcess(["kubectl"], 0, viz_raw, "")
        ):
            self.assertEqual(len(s13.read_vizier_trials("kind-xmc-e2e", 12)), 1)


if __name__ == "__main__":
    unittest.main()
