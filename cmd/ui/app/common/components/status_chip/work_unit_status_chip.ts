// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

import { WorkUnitStatus } from 'app/protos/experiment_state_server';

import { StatusOption } from './status_chip';

/** Canonical WorkUnitStatus.WorkUnitState enum names in proto order (0..12). */
export const KNOWN_WORK_UNIT_STATES = [
  'WORK_UNIT_STATE_UNSPECIFIED',
  'INITIALIZING',
  'SCHEDULING',
  'STARTING',
  'RUNNING',
  'PARTIALLY_FAILED',
  'STOPPING',
  'RESTARTING',
  'STOPPED',
  'DESCHEDULING',
  'COMPLETED',
  'FAILED',
  'SCHEDULING_PAUSED',
] as const;

/** Union of all 13 canonical WorkUnitStatus.WorkUnitState enum names. */
export type KnownWorkUnitState = (typeof KNOWN_WORK_UNIT_STATES)[number];

/** Semantic category distinguishing terminal, failure, restart, stop, active, and unknown states. */
export type WorkUnitStatusCategory =
  | 'active'
  | 'completed'
  | 'failed'
  | 'partially_failed'
  | 'restarting'
  | 'stopped'
  | 'unknown';

/** Mapped status-chip option paired with its semantic work-unit status category. */
export interface WorkUnitStatusClassification {
  readonly option: StatusOption;
  readonly category: WorkUnitStatusCategory;
}

const UNKNOWN_WORK_UNIT_STATUS: WorkUnitStatusClassification = {
  option: StatusOption.UNKNOWN,
  category: 'unknown',
};

const WORK_UNIT_STATUS_CLASSIFICATIONS: Readonly<
  Record<KnownWorkUnitState, WorkUnitStatusClassification>
> = {
  WORK_UNIT_STATE_UNSPECIFIED: UNKNOWN_WORK_UNIT_STATUS,
  INITIALIZING: { option: StatusOption.INITIALIZING, category: 'active' },
  SCHEDULING: { option: StatusOption.SCHEDULING, category: 'active' },
  STARTING: { option: StatusOption.STARTING, category: 'active' },
  RUNNING: { option: StatusOption.RUNNING, category: 'active' },
  PARTIALLY_FAILED: { option: StatusOption.FAILED, category: 'partially_failed' },
  STOPPING: { option: StatusOption.STOPPING, category: 'active' },
  RESTARTING: { option: StatusOption.RESTARTING, category: 'restarting' },
  STOPPED: { option: StatusOption.STOPPED, category: 'stopped' },
  DESCHEDULING: { option: StatusOption.DESCHEDULING, category: 'active' },
  COMPLETED: { option: StatusOption.COMPLETED, category: 'completed' },
  FAILED: { option: StatusOption.FAILED, category: 'failed' },
  SCHEDULING_PAUSED: { option: StatusOption.SCHEDULING_PAUSED, category: 'active' },
};

const WORK_UNIT_STATUS_MAP: ReadonlyMap<string, WorkUnitStatusClassification> = new Map(
  Object.entries(WORK_UNIT_STATUS_CLASSIFICATIONS),
);

/**
 * Classifies a WorkUnitState string into its StatusOption and semantic category.
 *
 * Unknown, empty, or nullish states safely fall back to UNKNOWN without throwing.
 */
export function classifyWorkUnitStatus(
  state: WorkUnitStatus.WorkUnitState | null | undefined,
): WorkUnitStatusClassification {
  if (!state) {
    return UNKNOWN_WORK_UNIT_STATUS;
  }
  return WORK_UNIT_STATUS_MAP.get(state) ?? UNKNOWN_WORK_UNIT_STATUS;
}

/**
 * Maps a WorkUnitState string to its StatusOption for xmc-status-chip rendering.
 */
export function mapWorkUnitStateToStatusOption(
  state: WorkUnitStatus.WorkUnitState | null | undefined,
): StatusOption {
  return classifyWorkUnitStatus(state).option;
}
