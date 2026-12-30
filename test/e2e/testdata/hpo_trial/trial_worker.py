#!/usr/bin/env python3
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

"""Measured HPO KinD E2E trial worker emitting deterministic objectives via the ``xmc`` SDK."""

from __future__ import annotations

import argparse
import os
import sys
from collections.abc import Sequence

OBJECTIVE_METRIC_NAME = "loss"
INTERMEDIATE_STEP = 1
FINAL_STEP = 2
INTERMEDIATE_OFFSET = 1.0
REPLICA_STEP_OFFSETS: dict[str, float] = {"0": -0.05, "1": 0.05}


def compute_objective(x: float, y: float) -> float:
    """Computes the deterministic, strictly positive objective fixture for ``(x, y)``."""
    return round((x - 0.3) ** 2 + (y + 0.5) ** 2 + 0.2, 6)


def replica_step_values(x: float, y: float, replica_id: str) -> list[tuple[int, float]]:
    """Returns ``(step, loss)`` pairs logged by ``replica_id`` for trial ``(x, y)``.

    Step 1 logs a higher intermediate value to verify last-step selection. Step 2 applies symmetric
    per-replica offsets for replicas ``"0"`` and ``"1"`` so their mean equals ``compute_objective``.
    """
    objective = compute_objective(x, y)
    delta = REPLICA_STEP_OFFSETS.get(replica_id, 0.0)
    return [
        (INTERMEDIATE_STEP, round(objective + INTERMEDIATE_OFFSET, 6)),
        (FINAL_STEP, round(objective + delta, 6)),
    ]


def parse_args(argv: Sequence[str] | None = None) -> argparse.Namespace:
    """Parses trial hyperparameters passed by the Actuator."""
    parser = argparse.ArgumentParser(description="Measured HPO E2E trial worker")
    parser.add_argument("--x", type=float, required=True, help="Continuous parameter x")
    parser.add_argument("--y", type=float, required=True, help="Continuous parameter y")
    return parser.parse_args(argv)


def run_trial(x: float, y: float) -> None:
    """Logs fixture metrics through the real ``xmc`` SDK with ``log_all_replicas=True``."""
    import xmc

    client = xmc.Client(log_all_replicas=True)
    if client.disabled or client.is_silenced:
        raise RuntimeError(
            "xmc SDK silenced or disabled; ensure XMC_GATEWAY_URL and platform XMC_* env vars "
            f"are set (disabled={client.disabled}, silenced={client.is_silenced}, "
            f"xid={client.xid!r}, wid={client.work_unit_id!r}, eid={client.execution_id!r}, "
            f"gateway={os.environ.get('XMC_GATEWAY_URL')!r})"
        )
    xmc.init(log_all_replicas=True)
    try:
        for step, value in replica_step_values(x, y, client.replica_id):
            xmc.log_metric(OBJECTIVE_METRIC_NAME, value, step=step)
    finally:
        xmc.shutdown()


def main(argv: Sequence[str] | None = None) -> int:
    """CLI entrypoint for the measured HPO E2E trial worker."""
    parsed = parse_args(argv)
    run_trial(parsed.x, parsed.y)
    return 0


if __name__ == "__main__":
    sys.exit(main())
