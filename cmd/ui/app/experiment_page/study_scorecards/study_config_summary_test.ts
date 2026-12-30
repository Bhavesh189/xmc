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

import { StudyConfig } from 'app/protos/experiment_state_server';
import { bootstrap, cleanState, setupModule } from 'app/testing/test';

import { StudyConfigRowKey, StudyConfigSummary } from './study_config_summary';
import { StudyConfigSummaryHarness } from './testing/study_config_summary_harness';

const EMITTED_FULL_STUDY_CONFIG: StudyConfig = {
  metrics: [{ metricId: 'val_accuracy', goal: 'MAXIMIZE' }],
  algorithm: 'QUASI_RANDOM_SEARCH',
  maxTrialBudget: 50,
  maxParallelTrials: 4,
};

const ALL_ROW_KEYS: readonly StudyConfigRowKey[] = [
  'metric',
  'goal',
  'algorithm',
  'budget',
  'parallelTrials',
];

@Component({
  selector: 'xmc-test-study-config-host',
  standalone: true,
  imports: [StudyConfigSummary],
  template: `<xmc-study-config-summary [studyConfig]="studyConfig()" />`,
  changeDetection: ChangeDetectionStrategy.OnPush,
})
class TestStudyConfigHost {
  readonly studyConfig = signal<StudyConfig | null | undefined>(EMITTED_FULL_STUDY_CONFIG);
}

describe('StudyConfigSummary', () => {
  cleanState(() => {
    setupModule({
      imports: [TestStudyConfigHost],
    });
    return {};
  }, beforeEach);

  it('renders full study configuration with readable labels and configured-limit wording', async () => {
    bootstrap(TestStudyConfigHost);
    const harness = await getHarness(StudyConfigSummaryHarness);

    expect(await harness.getRowLabel('metric')).toBe('Objective metric');
    expect(await harness.getRowValue('metric')).toBe('val_accuracy');
    expect(await harness.isRowUnspecified('metric')).toBe(false);

    expect(await harness.getRowLabel('goal')).toBe('Goal');
    expect(await harness.getRowValue('goal')).toBe('Maximize');

    expect(await harness.getRowLabel('algorithm')).toBe('Search algorithm');
    expect(await harness.getRowValue('algorithm')).toBe('Quasi-Random Search');

    expect(await harness.getRowLabel('budget')).toBe('Trial budget (effective)');
    expect(await harness.getRowValue('budget')).toBe('50');

    expect(await harness.getRowLabel('parallelTrials')).toBe('Parallel trials (configured limit)');
    expect(await harness.getRowValue('parallelTrials')).toBe('4');
  });

  it('maps remaining known goals and algorithms to readable labels', async () => {
    const host = bootstrap(TestStudyConfigHost);
    const harness = await getHarness(StudyConfigSummaryHarness);

    host.studyConfig.set({
      ...EMITTED_FULL_STUDY_CONFIG,
      metrics: [{ metricId: 'loss', goal: 'MINIMIZE' }],
      algorithm: 'RANDOM_SEARCH',
    });
    expect(await harness.getRowValue('goal')).toBe('Minimize');
    expect(await harness.getRowValue('algorithm')).toBe('Random Search');

    host.studyConfig.set({
      ...EMITTED_FULL_STUDY_CONFIG,
      algorithm: 'GRID_SEARCH',
    });
    expect(await harness.getRowValue('algorithm')).toBe('Grid Search');
  });

  it('shows Not specified for grpc-gateway emitted zero, empty, and unspecified fields', async () => {
    const host = bootstrap(TestStudyConfigHost);
    host.studyConfig.set({
      metrics: [{ metricId: '', goal: 'GOAL_TYPE_UNSPECIFIED' }],
      algorithm: '',
      maxTrialBudget: 0,
      maxParallelTrials: 0,
    });

    const harness = await getHarness(StudyConfigSummaryHarness);
    for (const key of ALL_ROW_KEYS) {
      expect(await harness.getRowValue(key)).toBe('Not specified');
      expect(await harness.isRowUnspecified(key)).toBe(true);
      expect(await harness.getRowTitle(key)).toBeNull();
    }
  });

  it('shows Not specified when metrics list is empty or fields are omitted', async () => {
    const host = bootstrap(TestStudyConfigHost);
    host.studyConfig.set({ metrics: [] });

    const harness = await getHarness(StudyConfigSummaryHarness);
    for (const key of ALL_ROW_KEYS) {
      expect(await harness.getRowValue(key)).toBe('Not specified');
      expect(await harness.isRowUnspecified(key)).toBe(true);
    }

    host.studyConfig.set({});
    for (const key of ALL_ROW_KEYS) {
      expect(await harness.getRowValue(key)).toBe('Not specified');
    }
  });

  it('shows Not specified when studyConfig is missing or limits are invalid', async () => {
    const host = bootstrap(TestStudyConfigHost);
    host.studyConfig.set(undefined);

    const harness = await getHarness(StudyConfigSummaryHarness);
    for (const key of ALL_ROW_KEYS) {
      expect(await harness.getRowValue(key)).toBe('Not specified');
    }

    host.studyConfig.set({
      ...EMITTED_FULL_STUDY_CONFIG,
      maxTrialBudget: -5,
      maxParallelTrials: 2.5,
    });
    expect(await harness.getRowValue('budget')).toBe('Not specified');
    expect(await harness.getRowValue('parallelTrials')).toBe('Not specified');
  });

  it('renders unrecognized non-empty algorithm and goal strings verbatim', async () => {
    const host = bootstrap(TestStudyConfigHost);
    host.studyConfig.set({
      ...EMITTED_FULL_STUDY_CONFIG,
      metrics: [{ metricId: 'custom_metric', goal: 'FUTURE_GOAL_MODE' }],
      algorithm: 'BAYESIAN_OPTIMIZATION_V2',
    });

    const harness = await getHarness(StudyConfigSummaryHarness);
    expect(await harness.getRowValue('goal')).toBe('FUTURE_GOAL_MODE');
    expect(await harness.isRowUnspecified('goal')).toBe(false);
    expect(await harness.getRowValue('algorithm')).toBe('BAYESIAN_OPTIMIZATION_V2');
    expect(await harness.isRowUnspecified('algorithm')).toBe(false);
  });

  it('preserves a 256-byte metric ID with full value reachable', async () => {
    const longMetricId = 'm'.repeat(256);
    const host = bootstrap(TestStudyConfigHost);
    host.studyConfig.set({
      ...EMITTED_FULL_STUDY_CONFIG,
      metrics: [{ metricId: longMetricId, goal: 'MINIMIZE' }],
    });

    const harness = await getHarness(StudyConfigSummaryHarness);
    expect(await harness.getRowValue('metric')).toBe(longMetricId);
    expect(await harness.getRowTitle('metric')).toBe(longMetricId);
  });

  it('never renders trialTemplate or extra studyConfig properties in the DOM', async () => {
    const sentinel = 'SECRET_ENV_VALUE_DO_NOT_EXPOSE_987654';
    const host = bootstrap(TestStudyConfigHost);
    host.studyConfig.set({
      ...EMITTED_FULL_STUDY_CONFIG,
      trialTemplate: {
        executable: {
          envVars: { API_TOKEN: sentinel },
          args: [`--secret=${sentinel}`],
        },
      },
      extraInternalField: sentinel,
    });

    const harness = await getHarness(StudyConfigSummaryHarness);
    const renderedText = await harness.getFullText();
    expect(renderedText).toContain('val_accuracy');
    expect(renderedText).not.toContain(sentinel);
    expect(renderedText).not.toContain('trialTemplate');
    expect(renderedText).not.toContain('API_TOKEN');
  });
});
