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

/** Harness for interacting with <xmc-study-best-trial-scorecard> in tests. */
export class StudyBestTrialScorecardHarness extends ComponentHarness {
  static hostSelector = 'xmc-study-best-trial-scorecard';

  private readonly _title = this.locatorFor('.scorecard-title');
  private readonly _goal = this.locatorForOptional('[data-testid="study-best-trial-goal"]');
  private readonly _objective = this.locatorForOptional(
    '[data-testid="study-best-trial-objective"]',
  );
  private readonly _metric = this.locatorForOptional('[data-testid="study-best-trial-metric"]');
  private readonly _widLink = this.locatorForOptional('[data-testid="study-best-trial-wid-link"]');
  private readonly _trialId = this.locatorForOptional('[data-testid="study-best-trial-trial-id"]');
  private readonly _tieNote = this.locatorForOptional('[data-testid="study-best-trial-tie-note"]');
  private readonly _nonCompleted = this.locatorForOptional(
    '[data-testid="study-best-trial-non-completed"]',
  );
  private readonly _empty = this.locatorForOptional('[data-testid="study-best-trial-empty"]');
  private readonly _params = this.locatorForAll('[data-testid="study-best-trial-param"]');

  getTitle = async (): Promise<string> => (await this._title()).text();
  getGoal = async (): Promise<string | null> => (await this._goal())?.text() ?? null;
  getObjective = async (): Promise<string | null> => (await this._objective())?.text() ?? null;
  getMetric = async (): Promise<string | null> => (await this._metric())?.text() ?? null;
  getWidText = async (): Promise<string | null> => (await this._widLink())?.text() ?? null;
  getWidHref = async (): Promise<string | null> =>
    (await this._widLink())?.getAttribute('href') ?? null;
  getTrialId = async (): Promise<string | null> => (await this._trialId())?.text() ?? null;
  getTieNote = async (): Promise<string | null> => (await this._tieNote())?.text() ?? null;
  getNonCompletedLabel = async (): Promise<string | null> =>
    (await this._nonCompleted())?.text() ?? null;
  getEmptyMessage = async (): Promise<string | null> => (await this._empty())?.text() ?? null;

  async getParameters(): Promise<string[]> {
    const items = await this._params();
    return Promise.all(items.map((el) => el.text()));
  }
}
