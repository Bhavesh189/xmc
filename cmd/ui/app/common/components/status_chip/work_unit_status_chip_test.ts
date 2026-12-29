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

import { getHarness } from '@angular/cdk/testing/catalyst/async';
import { MatChipHarness } from '@angular/material/chips/testing';
import { NoopAnimationsModule } from '@angular/platform-browser/animations';

import { bootstrap, cleanState, setupModule } from 'app/testing/test';

import { StatusChip, StatusOption } from './status_chip';
import {
  classifyWorkUnitStatus,
  KNOWN_WORK_UNIT_STATES,
  KnownWorkUnitState,
  mapWorkUnitStateToStatusOption,
  WorkUnitStatusClassification,
} from './work_unit_status_chip';

const EXPECTED_CLASSIFICATIONS: ReadonlyArray<{
  readonly state: KnownWorkUnitState;
  readonly expected: WorkUnitStatusClassification;
}> = [
  {
    state: 'WORK_UNIT_STATE_UNSPECIFIED',
    expected: { option: StatusOption.UNKNOWN, category: 'unknown' },
  },
  {
    state: 'INITIALIZING',
    expected: { option: StatusOption.INITIALIZING, category: 'active' },
  },
  {
    state: 'SCHEDULING',
    expected: { option: StatusOption.SCHEDULING, category: 'active' },
  },
  {
    state: 'STARTING',
    expected: { option: StatusOption.STARTING, category: 'active' },
  },
  {
    state: 'RUNNING',
    expected: { option: StatusOption.RUNNING, category: 'active' },
  },
  {
    state: 'PARTIALLY_FAILED',
    expected: { option: StatusOption.FAILED, category: 'partially_failed' },
  },
  {
    state: 'STOPPING',
    expected: { option: StatusOption.STOPPING, category: 'active' },
  },
  {
    state: 'RESTARTING',
    expected: { option: StatusOption.RESTARTING, category: 'restarting' },
  },
  {
    state: 'STOPPED',
    expected: { option: StatusOption.STOPPED, category: 'stopped' },
  },
  {
    state: 'DESCHEDULING',
    expected: { option: StatusOption.DESCHEDULING, category: 'active' },
  },
  {
    state: 'COMPLETED',
    expected: { option: StatusOption.COMPLETED, category: 'completed' },
  },
  {
    state: 'FAILED',
    expected: { option: StatusOption.FAILED, category: 'failed' },
  },
  {
    state: 'SCHEDULING_PAUSED',
    expected: { option: StatusOption.SCHEDULING_PAUSED, category: 'active' },
  },
];

describe('work_unit_status_chip', () => {
  cleanState(() => {
    setupModule({
      imports: [StatusChip, NoopAnimationsModule],
    });
    return {};
  }, beforeEach);

  it('covers all 13 canonical WorkUnitState values in proto order', () => {
    expect(KNOWN_WORK_UNIT_STATES).toHaveLength(13);
    expect(EXPECTED_CLASSIFICATIONS.map((entry) => entry.state)).toEqual([
      ...KNOWN_WORK_UNIT_STATES,
    ]);
  });

  for (const { state, expected } of EXPECTED_CLASSIFICATIONS) {
    it(`maps ${state} to ${expected.option} (${expected.category})`, () => {
      expect(classifyWorkUnitStatus(state)).toEqual(expected);
      expect(mapWorkUnitStateToStatusOption(state)).toBe(expected.option);
    });
  }

  it('explicitly maps PARTIALLY_FAILED rather than falling back to UNKNOWN', () => {
    const partial = classifyWorkUnitStatus('PARTIALLY_FAILED');
    const failed = classifyWorkUnitStatus('FAILED');

    expect(partial.option).toBe(StatusOption.FAILED);
    expect(partial.option).not.toBe(StatusOption.UNKNOWN);
    expect(partial.category).toBe('partially_failed');
    expect(partial.category).not.toBe(failed.category);
  });

  it('uses COMPLETED as terminal success and treats SUCCEEDED and PENDING as unknown', () => {
    expect(classifyWorkUnitStatus('COMPLETED')).toEqual({
      option: StatusOption.COMPLETED,
      category: 'completed',
    });
    expect(classifyWorkUnitStatus('SUCCEEDED')).toEqual({
      option: StatusOption.UNKNOWN,
      category: 'unknown',
    });
    expect(classifyWorkUnitStatus('PENDING')).toEqual({
      option: StatusOption.UNKNOWN,
      category: 'unknown',
    });
  });

  it('keeps STOPPED neutral and distinct from FAILED, RESTARTING, PARTIALLY_FAILED, and UNKNOWN', () => {
    const stopped = classifyWorkUnitStatus('STOPPED');
    const failed = classifyWorkUnitStatus('FAILED');
    const restarting = classifyWorkUnitStatus('RESTARTING');
    const partiallyFailed = classifyWorkUnitStatus('PARTIALLY_FAILED');
    const unknown = classifyWorkUnitStatus('WORK_UNIT_STATE_UNSPECIFIED');

    expect(stopped).toEqual({
      option: StatusOption.STOPPED,
      category: 'stopped',
    });
    expect(stopped.option.toLowerCase()).not.toContain('early stopped');

    const distinctCategories = new Set([
      stopped.category,
      failed.category,
      restarting.category,
      partiallyFailed.category,
      unknown.category,
    ]);
    expect(distinctCategories.size).toBe(5);

    expect(stopped.option).not.toBe(failed.option);
    expect(stopped.option).not.toBe(restarting.option);
    expect(stopped.option).not.toBe(partiallyFailed.option);
    expect(stopped.option).not.toBe(unknown.option);
  });

  it('safely returns UNKNOWN for empty, nullish, unrecognized, and prototype-key inputs', () => {
    const invalidInputs: ReadonlyArray<string | null | undefined> = [
      '',
      '   ',
      'running',
      'FUTURE_WORK_UNIT_STATE',
      null,
      undefined,
      'toString',
      'constructor',
      '__proto__',
    ];

    for (const input of invalidInputs) {
      expect(() => classifyWorkUnitStatus(input)).not.toThrow();
      expect(classifyWorkUnitStatus(input)).toEqual({
        option: StatusOption.UNKNOWN,
        category: 'unknown',
      });
      expect(mapWorkUnitStateToStatusOption(input)).toBe(StatusOption.UNKNOWN);
    }
  });

  it('renders mapped STOPPED, PARTIALLY_FAILED, RESTARTING, COMPLETED, FAILED, and UNKNOWN states in StatusChip', async () => {
    const cases: ReadonlyArray<{
      readonly state: string;
      readonly expectedText: string;
      readonly expectedClass: string;
    }> = [
      { state: 'STOPPED', expectedText: 'Stopped', expectedClass: 'black' },
      { state: 'PARTIALLY_FAILED', expectedText: 'Failed', expectedClass: 'red' },
      { state: 'RESTARTING', expectedText: 'Restarting', expectedClass: 'yellow' },
      { state: 'COMPLETED', expectedText: 'Completed', expectedClass: 'green' },
      { state: 'FAILED', expectedText: 'Failed', expectedClass: 'red' },
      { state: 'UNRECOGNIZED', expectedText: 'Unknown', expectedClass: 'yellow' },
    ];

    for (const tc of cases) {
      bootstrap(StatusChip, { status: mapWorkUnitStateToStatusOption(tc.state) });
      const chipHarness = await getHarness(MatChipHarness);
      const text = await chipHarness.getText();
      const host = await chipHarness.host();

      expect(text).toBe(tc.expectedText);
      expect(text.toLowerCase()).not.toContain('early stopped');
      expect(await host.hasClass(tc.expectedClass)).toBe(true);
    }
  });
});
