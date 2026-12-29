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

import { ComponentHarness } from '@angular/cdk/testing';

/** Harness for interacting with <xmc-study-algorithm-scorecard> in tests. */
export class StudyAlgorithmScorecardHarness extends ComponentHarness {
  static hostSelector = 'xmc-study-algorithm-scorecard';

  private readonly _title = this.locatorFor('.scorecard-title');
  private readonly _algorithmValue = this.locatorFor('[data-testid="study-algorithm-value"]');
  private readonly _parallelTrialsLabel = this.locatorFor(
    '[data-testid="study-parallel-trials-label"]',
  );
  private readonly _parallelTrialsValue = this.locatorFor(
    '[data-testid="study-parallel-trials-value"]',
  );
  private readonly _note = this.locatorFor('[data-testid="study-parallel-trials-note"]');

  async getTitle(): Promise<string> {
    return (await this._title()).text();
  }

  async getAlgorithm(): Promise<string> {
    return (await this._algorithmValue()).text();
  }

  async getAlgorithmTitle(): Promise<string | null> {
    return (await this._algorithmValue()).getAttribute('title');
  }

  async isAlgorithmUnspecified(): Promise<boolean> {
    return (await this._algorithmValue()).hasClass('not-specified');
  }

  async getParallelTrialsLabel(): Promise<string> {
    return (await this._parallelTrialsLabel()).text();
  }

  async getParallelTrialsValue(): Promise<string> {
    return (await this._parallelTrialsValue()).text();
  }

  async isParallelTrialsUnspecified(): Promise<boolean> {
    return (await this._parallelTrialsValue()).hasClass('not-specified');
  }

  async getNote(): Promise<string> {
    return (await this._note()).text();
  }

  async getFullText(): Promise<string> {
    return (await this.host()).text();
  }
}
