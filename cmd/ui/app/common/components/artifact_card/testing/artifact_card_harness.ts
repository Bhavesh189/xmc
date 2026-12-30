// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

import { ComponentHarness } from '@angular/cdk/testing';

/** Component harness for <xmc-artifact-card>. */
export class ArtifactCardHarness extends ComponentHarness {
  static hostSelector = 'xmc-artifact-card';
  private readonly titleEl = this.locatorFor('.artifact-title');
  private readonly statusEl = this.locatorForOptional('[data-testid="chart-artifact-status"]');
  private readonly errorEl = this.locatorForOptional('[data-testid="chart-artifact-error"]');
  private readonly linkEl = this.locatorForOptional('[data-testid="view-in-work-units-link"]');

  getTitle = async (): Promise<string> => (await this.titleEl()).text();
  getChartStatusClasses = async (): Promise<string | null> =>
    (await this.statusEl())?.getAttribute('class') ?? null;
  getViewInWorkUnitsHref = async (): Promise<string | null> =>
    (await this.linkEl())?.getAttribute('href') ?? null;
  getChartStatusText = async (): Promise<string | null> => {
    const el = await this.statusEl();
    return el
      ? (await el.text()).replace(/^(hourglass_empty|check_circle|error)\s*/, '').trim()
      : null;
  };
  getChartErrorText = async (): Promise<string | null> => {
    const el = await this.errorEl();
    return el ? (await el.text()).replace(/^error_outline\s*/, '').trim() : null;
  };
}
