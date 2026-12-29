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
import { MatTooltipHarness } from '@angular/material/tooltip/testing';

/** Harness for interacting with <xmc-study-search-space-scorecard> in tests. */
export class StudySearchSpaceScorecardHarness extends ComponentHarness {
  static hostSelector = 'xmc-study-search-space-scorecard';

  private readonly _title = this.locatorFor('.scorecard-title');
  private readonly _count = this.locatorForOptional('[data-testid="search-space-count"]');
  private readonly _emptyState = this.locatorForOptional('[data-testid="search-space-empty"]');
  private readonly _chips = this.locatorForAll('[data-testid="search-space-chip"]');
  private readonly _chipNames = this.locatorForAll('[data-testid="search-space-chip-name"]');
  private readonly _chipScales = this.locatorForAll('[data-testid="search-space-chip-scale"]');
  private readonly _chipTooltips = this.locatorForAll(
    MatTooltipHarness.with({ selector: '[data-testid="search-space-chip"]' }),
  );
  private readonly _toggle = this.locatorForOptional('[data-testid="search-space-toggle"]');

  private async getChip(index: number): Promise<TestElement> {
    const chip = (await this._chips())[index];
    if (!chip) throw new Error(`Search space chip at index ${index} not found.`);
    return chip;
  }

  async getTitle(): Promise<string> {
    return (await this._title()).text();
  }
  async getParameterCountText(): Promise<string | null> {
    return (await this._count())?.text() ?? null;
  }
  async getEmptyStateText(): Promise<string | null> {
    return (await this._emptyState())?.text() ?? null;
  }
  async getChipCount(): Promise<number> {
    return (await this._chips()).length;
  }
  async getChipNames(): Promise<string[]> {
    return Promise.all((await this._chipNames()).map((el) => el.text()));
  }
  async getChipScales(): Promise<string[]> {
    return Promise.all((await this._chipScales()).map((el) => el.text()));
  }
  async isChipFixed(index: number): Promise<boolean> {
    return (await (await this.getChip(index)).text()).includes('Fixed');
  }
  async getChipAriaLabel(index: number): Promise<string | null> {
    return (await this.getChip(index)).getAttribute('aria-label');
  }
  private async getChipTooltip(index: number): Promise<MatTooltipHarness> {
    const tooltip = (await this._chipTooltips())[index];
    if (!tooltip) throw new Error(`Search space chip tooltip at index ${index} not found.`);
    return tooltip;
  }
  async getChipTooltipText(index: number): Promise<string> {
    const tooltip = await this.getChipTooltip(index);
    await tooltip.show();
    const text = await tooltip.getTooltipText();
    await tooltip.hide();
    return text;
  }
  async clickChip(index: number): Promise<void> {
    await (await this.getChip(index)).click();
  }
  async isChipTooltipOpen(index: number): Promise<boolean> {
    return (await this.getChipTooltip(index)).isOpen();
  }
  async focusChip(index: number): Promise<void> {
    await (await this.getChip(index)).focus();
  }
  async isChipFocused(index: number): Promise<boolean> {
    return (await this.getChip(index)).isFocused();
  }
  async hasToggleButton(): Promise<boolean> {
    return !!(await this._toggle());
  }
  async getToggleButtonText(): Promise<string | null> {
    return (await this._toggle())?.text() ?? null;
  }
  async getToggleAriaExpanded(): Promise<string | null> {
    return (await this._toggle())?.getAttribute('aria-expanded') ?? null;
  }
  async clickToggle(): Promise<void> {
    const toggle = await this._toggle();
    if (!toggle) throw new Error('Search space toggle button not found.');
    await toggle.click();
  }
  async getFullText(): Promise<string> {
    return (await this.host()).text();
  }
}
