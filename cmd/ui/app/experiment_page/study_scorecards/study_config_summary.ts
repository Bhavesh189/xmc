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

import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';

import { StudyConfig, StudyMetricSpec } from 'app/protos/experiment_state_server';

export const NOT_SPECIFIED = 'Not specified';

const GOAL_LABELS: Readonly<Record<string, string>> = {
  MAXIMIZE: 'Maximize',
  MINIMIZE: 'Minimize',
};

const ALGORITHM_LABELS: Readonly<Record<string, string>> = {
  RANDOM_SEARCH: 'Random Search',
  QUASI_RANDOM_SEARCH: 'Quasi-Random Search',
  GRID_SEARCH: 'Grid Search',
};

export type StudyConfigRowKey = 'metric' | 'goal' | 'algorithm' | 'budget' | 'parallelTrials';

export interface StudyConfigRow {
  readonly key: StudyConfigRowKey;
  readonly label: string;
  readonly value: string;
  readonly isUnspecified: boolean;
}

function formatMetricId(metric: StudyMetricSpec | null | undefined): string | null {
  if (typeof metric?.metricId !== 'string') {
    return null;
  }
  const trimmed = metric.metricId.trim();
  return trimmed.length > 0 ? trimmed : null;
}

function formatGoal(metric: StudyMetricSpec | null | undefined): string | null {
  if (typeof metric?.goal !== 'string') {
    return null;
  }
  const trimmed = metric.goal.trim();
  if (!trimmed || trimmed === 'GOAL_TYPE_UNSPECIFIED') {
    return null;
  }
  return GOAL_LABELS[trimmed] ?? trimmed;
}

export function formatAlgorithm(raw: unknown): string | null {
  if (typeof raw !== 'string') {
    return null;
  }
  const trimmed = raw.trim();
  if (!trimmed) {
    return null;
  }
  return ALGORITHM_LABELS[trimmed] ?? trimmed;
}

export function formatPositiveLimit(raw: unknown): string | null {
  if (typeof raw !== 'number' || !Number.isSafeInteger(raw) || raw <= 0) {
    return null;
  }
  return raw.toLocaleString();
}

function buildRow(key: StudyConfigRowKey, label: string, resolved: string | null): StudyConfigRow {
  if (resolved === null) {
    return { key, label, value: NOT_SPECIFIED, isUnspecified: true };
  }
  return { key, label, value: resolved, isUnspecified: false };
}

/**
 * Extracts only the allowlisted public configuration summary fields from a StudyConfig.
 * Never reads, renders, or logs raw studyConfig or trialTemplate payloads.
 */
export function deriveStudyConfigRows(
  studyConfig: StudyConfig | null | undefined,
): readonly StudyConfigRow[] {
  const primaryMetric = Array.isArray(studyConfig?.metrics) ? studyConfig.metrics[0] : undefined;
  return [
    buildRow('metric', 'Objective metric', formatMetricId(primaryMetric)),
    buildRow('goal', 'Goal', formatGoal(primaryMetric)),
    buildRow('algorithm', 'Search algorithm', formatAlgorithm(studyConfig?.algorithm)),
    buildRow(
      'budget',
      'Trial budget (effective)',
      formatPositiveLimit(studyConfig?.maxTrialBudget),
    ),
    buildRow(
      'parallelTrials',
      'Parallel trials (configured limit)',
      formatPositiveLimit(studyConfig?.maxParallelTrials),
    ),
  ];
}

/** Displays a read-only summary of safe StudyConfig fields for a STUDY experiment. */
@Component({
  selector: 'xmc-study-config-summary',
  standalone: true,
  templateUrl: './study_config_summary.ng.html',
  styleUrl: './study_config_summary.scss',
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class StudyConfigSummary {
  readonly studyConfig = input<StudyConfig | null | undefined>(undefined);
  protected readonly rows = computed(() => deriveStudyConfigRows(this.studyConfig()));
}
