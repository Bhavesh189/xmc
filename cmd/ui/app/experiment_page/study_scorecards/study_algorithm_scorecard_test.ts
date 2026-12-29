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

import { StudyAlgorithmScorecard } from './study_algorithm_scorecard';
import { StudyAlgorithmScorecardHarness } from './testing/study_algorithm_scorecard_harness';

const EMITTED_STUDY_CONFIG: StudyConfig = {
  algorithm: 'QUASI_RANDOM_SEARCH',
  maxTrialBudget: 50,
  maxParallelTrials: 4,
};

@Component({
  selector: 'xmc-test-study-algorithm-host',
  standalone: true,
  imports: [StudyAlgorithmScorecard],
  template: `<xmc-study-algorithm-scorecard [studyConfig]="studyConfig()" />`,
  changeDetection: ChangeDetectionStrategy.OnPush,
})
class TestStudyAlgorithmHost {
  readonly studyConfig = signal<StudyConfig | null | undefined>(EMITTED_STUDY_CONFIG);
}

describe('StudyAlgorithmScorecard', () => {
  cleanState(() => {
    setupModule({
      imports: [TestStudyAlgorithmHost],
    });
    return {};
  }, beforeEach);

  it('renders readable known algorithm labels and configured max parallel trials limit', async () => {
    const host = bootstrap(TestStudyAlgorithmHost);
    const harness = await getHarness(StudyAlgorithmScorecardHarness);

    expect(await harness.getTitle()).toBe('Search Algorithm');
    expect(await harness.getAlgorithm()).toBe('Quasi-Random Search');
    expect(await harness.getAlgorithmTitle()).toBe('Quasi-Random Search');
    expect(await harness.isAlgorithmUnspecified()).toBe(false);
    expect(await harness.getParallelTrialsLabel()).toBe('Max parallel trials (configured limit)');
    expect(await harness.getParallelTrialsValue()).toBe('4');
    expect(await harness.isParallelTrialsUnspecified()).toBe(false);
    expect(await harness.getNote()).toContain('Configured limit');

    host.studyConfig.set({ ...EMITTED_STUDY_CONFIG, algorithm: 'RANDOM_SEARCH' });
    expect(await harness.getAlgorithm()).toBe('Random Search');

    host.studyConfig.set({ ...EMITTED_STUDY_CONFIG, algorithm: 'GRID_SEARCH' });
    expect(await harness.getAlgorithm()).toBe('Grid Search');
  });

  it('renders unrecognized non-empty algorithm strings verbatim including long names', async () => {
    const longAlgorithm = `CUSTOM_${'A'.repeat(121)}`;
    const host = bootstrap(TestStudyAlgorithmHost);
    host.studyConfig.set({ ...EMITTED_STUDY_CONFIG, algorithm: longAlgorithm });

    const harness = await getHarness(StudyAlgorithmScorecardHarness);
    expect(await harness.getAlgorithm()).toBe(longAlgorithm);
    expect(await harness.getAlgorithmTitle()).toBe(longAlgorithm);
    expect(await harness.isAlgorithmUnspecified()).toBe(false);
  });

  it('shows Not specified for missing studyConfig, emitted defaults, omitted fields, and invalid limits', async () => {
    const host = bootstrap(TestStudyAlgorithmHost);
    const harness = await getHarness(StudyAlgorithmScorecardHarness);

    for (const config of [
      undefined,
      null,
      {},
      { algorithm: '', maxParallelTrials: 0 },
      { algorithm: '   ', maxParallelTrials: -3 },
      { algorithm: '', maxParallelTrials: 2.5 },
    ] as ReadonlyArray<StudyConfig | null | undefined>) {
      host.studyConfig.set(config);
      expect(await harness.getAlgorithm()).toBe('Not specified');
      expect(await harness.getAlgorithmTitle()).toBeNull();
      expect(await harness.isAlgorithmUnspecified()).toBe(true);
      expect(await harness.getParallelTrialsValue()).toBe('Not specified');
      expect(await harness.isParallelTrialsUnspecified()).toBe(true);
    }
  });

  it('never renders trialTemplate, extra studyConfig fields, or unbacked engine provenance', async () => {
    const sentinel = 'SECRET_ENV_TOKEN_DO_NOT_RENDER_12345';
    const host = bootstrap(TestStudyAlgorithmHost);
    host.studyConfig.set({
      ...EMITTED_STUDY_CONFIG,
      trialTemplate: {
        executable: {
          envVars: { API_SECRET: sentinel },
          args: [`--token=${sentinel}`],
        },
      },
      extraField: sentinel,
    });

    const harness = await getHarness(StudyAlgorithmScorecardHarness);
    const fullText = await harness.getFullText();
    expect(fullText).toContain('Quasi-Random Search');
    expect(fullText).not.toContain(sentinel);
    expect(fullText).not.toContain('trialTemplate');
    expect(fullText).not.toContain('API_SECRET');
    expect(fullText).not.toMatch(/vizier/i);
    expect(fullText).not.toContain('xmc-study-controller');
  });
});
