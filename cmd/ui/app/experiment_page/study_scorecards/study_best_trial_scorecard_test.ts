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
import { ChangeDetectionStrategy, Component, signal } from '@angular/core';
import { provideRouter } from '@angular/router';

import { ParallelCoordinatesData } from 'app/service/dashboard_models';
import { bootstrap, cleanState, setupModule } from 'app/testing/test';

import { StudyBestTrialScorecard } from './study_best_trial_scorecard';
import { StudyBestTrialScorecardHarness } from './testing/study_best_trial_scorecard_harness';

const SAMPLE_DATA: ParallelCoordinatesData = {
  axes: [
    { parameterId: 'lr', scaleType: 'LOG', doubleRange: { minValue: 0.0001, maxValue: 0.1 } },
    {
      parameterId: 'optimizer',
      scaleType: 'SCALE_TYPE_UNSPECIFIED',
      categoricalValues: ['', 'adam'],
    },
    { parameterId: 'dropout', scaleType: 'LINEAR', doubleRange: { minValue: 0, maxValue: 0.5 } },
  ],
  objective: { metricId: 'val_loss', goal: 'MINIMIZE', minValue: 0, maxValue: 1 },
  trajectories: [
    {
      wid: '9007199254740993',
      state: 'COMPLETED',
      objectiveValue: 0,
      numericValues: { lr: 0.01, dropout: 0.2 },
      categoricalValues: { optimizer: 'adam' },
    },
    {
      wid: '9007199254740992',
      trialId: 'trial-7',
      state: 'COMPLETED',
      objectiveValue: 0,
      numericValues: { lr: 0.001, dropout: 0 },
      categoricalValues: { optimizer: '' },
    },
  ],
};

@Component({
  selector: 'xmc-test-study-best-trial-host',
  standalone: true,
  imports: [StudyBestTrialScorecard],
  template: `<xmc-study-best-trial-scorecard
    [xid]="xid()"
    [parallelData]="parallelData()"
    [loading]="loading()"
    [unavailableReason]="unavailableReason()"
  />`,
  changeDetection: ChangeDetectionStrategy.OnPush,
})
class TestStudyBestTrialHost {
  readonly xid = signal('123');
  readonly parallelData = signal<ParallelCoordinatesData | null | undefined>(SAMPLE_DATA);
  readonly loading = signal(false);
  readonly unavailableReason = signal<string | null>(null);
}

describe('StudyBestTrialScorecard', () => {
  cleanState(() => {
    setupModule({
      imports: [TestStudyBestTrialHost],
      providers: [provideRouter([])],
    });
    return {};
  }, beforeEach);

  it('renders best observed trial with lossless wid link, trialId, tie note, and ordered params', async () => {
    bootstrap(TestStudyBestTrialHost);
    const harness = await getHarness(StudyBestTrialScorecardHarness);

    expect(await harness.getTitle()).toBe('Best Observed Trial');
    expect(await harness.getGoal()).toBe('Minimize');
    expect(await harness.getObjective()).toBe('0');
    expect(await harness.getMetric()).toBe('val_loss');
    expect(await harness.getWidText()).toBe('WID 9007199254740992');
    expect(await harness.getWidHref()).toBe('/experiments/123/workUnits/9007199254740992');
    expect(await harness.getTrialId()).toBe('Trial trial-7');
    expect(await harness.getTieNote()).toBe('2 tied (lowest WID)');
    expect(await harness.getNonCompletedLabel()).toBeNull();
    expect(await harness.getParameters()).toEqual(['lr0.001', 'optimizer""', 'dropout0']);
  });

  it('flags non-completed winning trials and handles empty, loading, unavailable, and unsupported-goal states', async () => {
    const host = bootstrap(TestStudyBestTrialHost);
    const harness = await getHarness(StudyBestTrialScorecardHarness);

    host.parallelData.set({
      axes: [],
      objective: { metricId: 'acc', goal: 'MAXIMIZE', minValue: 0, maxValue: 1 },
      trajectories: [
        {
          wid: '5',
          state: 'RUNNING',
          objectiveValue: 0.91,
          numericValues: {},
          categoricalValues: {},
        },
      ],
    });
    expect(await harness.getGoal()).toBe('Maximize');
    expect(await harness.getNonCompletedLabel()).toBe('Running (non-completed)');
    expect(await harness.getTrialId()).toBeNull();
    expect(await harness.getTieNote()).toBeNull();

    host.parallelData.set({
      axes: [],
      objective: { metricId: 'acc', goal: 'MAXIMIZE', minValue: 0, maxValue: 1 },
      trajectories: [
        {
          wid: '6',
          state: 'INITIALIZING',
          objectiveValue: 0.95,
          numericValues: {},
          categoricalValues: {},
        },
      ],
    });
    expect(await harness.getNonCompletedLabel()).toBe('INITIALIZING (non-completed)');

    host.parallelData.set({ ...SAMPLE_DATA, trajectories: [] });
    expect(await harness.getEmptyMessage()).toBe('No measured trials yet.');

    host.parallelData.set({ ...SAMPLE_DATA, objective: undefined });
    expect(await harness.getEmptyMessage()).toBe('Objective goal is not specified.');

    host.parallelData.set(undefined);
    host.loading.set(true);
    expect(await harness.getEmptyMessage()).toBe('Loading best observed trial…');

    host.loading.set(false);
    host.unavailableReason.set('Performance dashboards are disabled.');
    expect(await harness.getEmptyMessage()).toBe('Performance dashboards are disabled.');
  });
});
