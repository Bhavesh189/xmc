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

import { ComponentHarness, TestElement } from '@angular/cdk/testing';

import { StudyConfigRowKey } from '../study_config_summary';

/** Harness for interacting with <xmc-study-config-summary> in tests. */
export class StudyConfigSummaryHarness extends ComponentHarness {
  static hostSelector = 'xmc-study-config-summary';

  private async getRowElement(key: StudyConfigRowKey, childSelector: string): Promise<TestElement> {
    return this.locatorFor(`[data-testid="study-config-${key}"] ${childSelector}`)();
  }

  async getRowLabel(key: StudyConfigRowKey): Promise<string> {
    return (await this.getRowElement(key, '.study-config-label')).text();
  }

  async getRowValue(key: StudyConfigRowKey): Promise<string> {
    return (await this.getRowElement(key, '.study-config-value')).text();
  }

  async getRowTitle(key: StudyConfigRowKey): Promise<string | null> {
    return (await this.getRowElement(key, '.study-config-value')).getAttribute('title');
  }

  async isRowUnspecified(key: StudyConfigRowKey): Promise<boolean> {
    return (await this.getRowElement(key, '.study-config-value')).hasClass('not-specified');
  }

  async getFullText(): Promise<string> {
    return (await this.host()).text();
  }
}
