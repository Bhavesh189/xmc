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
import { MatCardModule } from '@angular/material/card';

import { StudyConfig } from 'app/protos/experiment_state_server';

import { formatAlgorithm, formatPositiveLimit, NOT_SPECIFIED } from './study_config_summary';

/** Displays the configured search algorithm and max parallel trials limit for a STUDY experiment. */
@Component({
  selector: 'xmc-study-algorithm-scorecard',
  standalone: true,
  imports: [MatCardModule],
  templateUrl: './study_algorithm_scorecard.ng.html',
  styleUrl: './study_algorithm_scorecard.scss',
  changeDetection: ChangeDetectionStrategy.OnPush,
})
export class StudyAlgorithmScorecard {
  readonly studyConfig = input<StudyConfig | null | undefined>(undefined);

  protected readonly algorithm = computed(() => formatAlgorithm(this.studyConfig()?.algorithm));
  protected readonly algorithmText = computed(() => this.algorithm() ?? NOT_SPECIFIED);
  protected readonly parallelTrials = computed(() =>
    formatPositiveLimit(this.studyConfig()?.maxParallelTrials),
  );
  protected readonly parallelTrialsText = computed(() => this.parallelTrials() ?? NOT_SPECIFIED);
}
