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

import { ChangeDetectionStrategy, Component, computed, input, signal } from '@angular/core';
import { MatCardModule } from '@angular/material/card';
import { MatTooltipModule } from '@angular/material/tooltip';

import { StudyConfig } from 'app/protos/experiment_state_server';

import { decodeStudySearchSpace, StudySearchSpaceParameter } from './study_search_space';

export const COLLAPSED_PARAMETER_LIMIT = 6;

function formatParameterDetails(param: StudySearchSpaceParameter): string {
  const kindLabel = `${param.kind[0].toUpperCase()}${param.kind.slice(1)}`;
  const base = `${param.name} | ${kindLabel} · ${param.scaleLabel} | Domain: ${param.domainText}`;
  return param.isFixed ? `${base} | Fixed` : base;
}

/** Displays the configured search-space parameters and domains for a STUDY experiment. */
@Component({
  selector: 'xmc-study-search-space-scorecard',
  standalone: true,
  imports: [MatCardModule, MatTooltipModule],
  templateUrl: './study_search_space_scorecard.ng.html',
  styleUrl: './study_search_space_scorecard.scss',
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class StudySearchSpaceScorecard {
  readonly studyConfig = input<StudyConfig | null | undefined>(undefined);

  protected readonly expanded = signal(false);
  protected readonly parameters = computed(() => decodeStudySearchSpace(this.studyConfig()));
  protected readonly hiddenCount = computed(() =>
    Math.max(0, this.parameters().length - COLLAPSED_PARAMETER_LIMIT),
  );
  protected readonly visibleParameters = computed(() =>
    this.expanded() || this.hiddenCount() === 0
      ? this.parameters()
      : this.parameters().slice(0, COLLAPSED_PARAMETER_LIMIT),
  );
  protected readonly countLabel = computed(() => {
    const count = this.parameters().length;
    return `${count} ${count === 1 ? 'parameter' : 'parameters'}`;
  });
  protected readonly toggleLabel = computed(() =>
    this.expanded()
      ? 'Show fewer parameters'
      : `Show all ${this.parameters().length} parameters (${this.hiddenCount()} more)`,
  );
  protected readonly formatDetails = formatParameterDetails;

  protected toggleExpanded(): void {
    this.expanded.update((value) => !value);
  }
}
