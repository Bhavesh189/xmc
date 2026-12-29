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

import { StudyConfig, StudyParameterSpec } from 'app/protos/experiment_state_server';
import { bootstrap, cleanState, setupModule } from 'app/testing/test';

import {
  COLLAPSED_PARAMETER_LIMIT,
  StudySearchSpaceScorecard,
} from './study_search_space_scorecard';
import { StudySearchSpaceScorecardHarness } from './testing/study_search_space_scorecard_harness';

const BASE_STUDY_CONFIG: StudyConfig = {
  algorithm: 'QUASI_RANDOM_SEARCH',
  maxTrialBudget: 50,
  maxParallelTrials: 4,
  parameters: [
    {
      parameterId: 'learning_rate',
      scaleType: 'LOG',
      doubleValueSpec: { minValue: 0.0001, maxValue: 0.1 },
    },
    {
      parameterId: 'fixed_seed',
      scaleType: 'SCALE_TYPE_UNSPECIFIED',
      integerValueSpec: { minValue: '42', maxValue: '42' },
    },
    {
      parameterId: 'optimizer',
      scaleType: 'SCALE_TYPE_UNSPECIFIED',
      categoricalValueSpec: { values: ['adam', 'sgd'] },
    },
  ],
};

@Component({
  selector: 'xmc-test-study-search-space-host',
  standalone: true,
  imports: [StudySearchSpaceScorecard],
  template: `<xmc-study-search-space-scorecard [studyConfig]="studyConfig()" />`,
  changeDetection: ChangeDetectionStrategy.OnPush,
})
class TestStudySearchSpaceHost {
  readonly studyConfig = signal<StudyConfig | null | undefined>(BASE_STUDY_CONFIG);
}

describe('StudySearchSpaceScorecard', () => {
  cleanState(() => {
    setupModule({ imports: [TestStudySearchSpaceHost] });
    return {};
  }, beforeEach);

  it('shows explicit empty state without invented values for missing config or empty parameters', async () => {
    const host = bootstrap(TestStudySearchSpaceHost);
    const harness = await getHarness(StudySearchSpaceScorecardHarness);
    for (const config of [undefined, null, {}, { parameters: [] }] as ReadonlyArray<
      StudyConfig | null | undefined
    >) {
      host.studyConfig.set(config);
      expect(await harness.getTitle()).toBe('Search Space');
      expect(await harness.getParameterCountText()).toBeNull();
      expect(await harness.getEmptyStateText()).toBe('No search space parameters configured.');
      expect(await harness.getChipCount()).toBe(0);
      expect(await harness.hasToggleButton()).toBe(false);
    }
  });

  it('exposes parameter count, ordered name/scale chips, and mouse/keyboard domain and Fixed details', async () => {
    const host = bootstrap(TestStudySearchSpaceHost);
    const harness = await getHarness(StudySearchSpaceScorecardHarness);

    expect(await harness.getParameterCountText()).toBe('3 parameters');
    expect(await harness.hasToggleButton()).toBe(false);
    expect(await harness.getChipNames()).toEqual(['learning_rate', 'fixed_seed', 'optimizer']);
    expect(await harness.getChipScales()).toEqual(['Log', 'Unspecified', 'Not applicable']);
    expect(await harness.isChipFixed(0)).toBe(false);
    expect(await harness.isChipFixed(1)).toBe(true);
    expect(await harness.getChipTooltipText(0)).toBe(
      'learning_rate | Double · Log | Domain: [0.0001, 0.1]',
    );
    expect(await harness.getChipTooltipText(1)).toBe(
      'fixed_seed | Integer · Unspecified | Domain: [42, 42] | Fixed',
    );

    await harness.clickChip(0);
    expect(await harness.isChipTooltipOpen(0)).toBe(true);
    await harness.clickChip(0);
    expect(await harness.isChipTooltipOpen(0)).toBe(false);

    await harness.focusChip(1);
    expect(await harness.isChipFocused(1)).toBe(true);
    expect(await harness.getChipAriaLabel(1)).toBe(
      'fixed_seed | Integer · Unspecified | Domain: [42, 42] | Fixed',
    );

    host.studyConfig.set({ parameters: [BASE_STUDY_CONFIG.parameters![0]] });
    expect(await harness.getParameterCountText()).toBe('1 parameter');
  });

  it('handles 128-character parameter names without breaking chip labels or tooltips', async () => {
    const longName = `param_${'x'.repeat(122)}`;
    const host = bootstrap(TestStudySearchSpaceHost);
    host.studyConfig.set({
      parameters: [
        {
          parameterId: longName,
          scaleType: 'LINEAR',
          doubleValueSpec: { minValue: 0, maxValue: 1 },
        },
      ],
    });
    const harness = await getHarness(StudySearchSpaceScorecardHarness);

    expect(longName).toHaveLength(128);
    expect(await harness.getChipNames()).toEqual([longName]);
    expect(await harness.getChipAriaLabel(0)).toContain(longName);
    expect(await harness.getChipTooltipText(0)).toContain(longName);
  });

  it('collapses 100 parameters including 1000-value domains with accessible toggle and makes all reachable', async () => {
    const parameters: StudyParameterSpec[] = [
      {
        parameterId: 'cat_1000',
        scaleType: 'SCALE_TYPE_UNSPECIFIED',
        categoricalValueSpec: { values: Array.from({ length: 1000 }, (_, i) => `choice_${i}`) },
      },
      {
        parameterId: 'discrete_1000',
        scaleType: 'LINEAR',
        discreteValueSpec: { values: Array.from({ length: 1000 }, (_, i) => i) },
      },
      ...Array.from({ length: 98 }, (_, i) => ({
        parameterId: `p_${i + 2}`,
        scaleType: 'LINEAR' as const,
        doubleValueSpec: { minValue: 0, maxValue: i + 1 },
      })),
    ];

    const host = bootstrap(TestStudySearchSpaceHost);
    host.studyConfig.set({ parameters });
    const harness = await getHarness(StudySearchSpaceScorecardHarness);

    expect(await harness.getParameterCountText()).toBe('100 parameters');
    expect(await harness.getChipCount()).toBe(COLLAPSED_PARAMETER_LIMIT);
    expect(await harness.getToggleAriaExpanded()).toBe('false');
    expect(await harness.getToggleButtonText()).toBe(
      `Show all 100 parameters (${100 - COLLAPSED_PARAMETER_LIMIT} more)`,
    );

    const catTooltip = await harness.getChipTooltipText(0);
    expect(catTooltip).toContain('1000 values: choice_0, choice_1, choice_2, choice_3, choice_4');
    expect(catTooltip).not.toContain('choice_999');

    await harness.clickToggle();
    expect(await harness.getToggleAriaExpanded()).toBe('true');
    expect(await harness.getToggleButtonText()).toBe('Show fewer parameters');
    expect(await harness.getChipCount()).toBe(100);
    expect(await harness.getChipAriaLabel(99)).toBe('p_99 | Double · Linear | Domain: [0, 98]');

    await harness.clickToggle();
    expect(await harness.getToggleAriaExpanded()).toBe('false');
    expect(await harness.getChipCount()).toBe(COLLAPSED_PARAMETER_LIMIT);
  });

  it('never renders trialTemplate sentinels, extra studyConfig fields, or unbacked engine provenance', async () => {
    const sentinel = 'SECRET_TRIAL_TEMPLATE_TOKEN_98765';
    const host = bootstrap(TestStudySearchSpaceHost);
    host.studyConfig.set({
      ...BASE_STUDY_CONFIG,
      trialTemplate: {
        executable: { envVars: { API_SECRET: sentinel }, args: [`--secret=${sentinel}`] },
      },
      extraField: sentinel,
    });

    const harness = await getHarness(StudySearchSpaceScorecardHarness);
    const fullText = await harness.getFullText();
    expect(fullText).toContain('learning_rate');
    expect(fullText).not.toContain(sentinel);
    expect(fullText).not.toContain('trialTemplate');
    expect(fullText).not.toContain('API_SECRET');
    expect(fullText).not.toMatch(/vizier/i);
    expect(fullText).not.toContain('xmc-study-controller');
  });
});
