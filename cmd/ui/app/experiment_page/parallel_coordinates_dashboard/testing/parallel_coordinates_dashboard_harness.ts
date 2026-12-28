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

import { ComponentHarness, TestElement } from '@angular/cdk/testing';
import { MatSelectHarness } from '@angular/material/select/testing';
import { MatRowHarness, MatTableHarness } from '@angular/material/table/testing';

import { ErrorBannerHarness } from 'app/common/components/error_banner/error_banner_harness';
import { LoadingBarHarness } from 'app/common/components/loading_bar/testing/loading_bar_harness';
import { WorkUnitsTableHarness } from 'app/experiment_page/work_units_table/testing/work_units_table_harness';

/** Harness for interacting with <xmc-parallel-coordinates-dashboard> in tests. */
export class ParallelCoordinatesDashboardHarness extends ComponentHarness {
  static hostSelector =
    'xmc-parallel-coordinates-dashboard, [data-component-selector="xmc-parallel-coordinates-dashboard"]';

  private readonly _loadingBar = this.locatorForOptional(LoadingBarHarness);
  private readonly _errorBanner = this.locatorForOptional(ErrorBannerHarness);
  private readonly _disabledNotice = this.locatorForOptional(
    '[data-testid="study-dashboard-disabled-notice"]',
  );
  private readonly _canvas = this.locatorForOptional('[data-testid="parallel-coordinates-canvas"]');
  private readonly _table = this.locatorForOptional(
    MatTableHarness.with({ selector: '.trajectories-table' }),
  );
  private readonly _noDataCell = this.locatorForOptional('.no-trajectories-cell');
  private readonly _workUnitsTable = this.locatorForOptional(WorkUnitsTableHarness);
  private readonly _trialCountBadge = this.locatorForOptional('[data-testid="trial-count-badge"]');
  private readonly _brushChips = this.locatorForAll('[data-testid="active-brush-chip"]');
  private readonly _clearAxisBtns = this.locatorForAll('[data-testid="clear-axis-brush-btn"]');
  private readonly _clearAllBtn = this.locatorForOptional('[data-testid="clear-all-brushes-btn"]');
  private readonly _objectiveSortBtn = this.locatorForOptional(
    '[data-testid="objective-sort-btn"]',
  );
  private readonly _objectiveHeader = this.locatorForOptional('th.mat-column-objective');
  private readonly _pageRange = this.locatorForOptional('[data-testid="page-range-label"]');
  private readonly _pageSizeSelect = this.locatorForOptional(MatSelectHarness);

  async hasLoadingBar(): Promise<boolean> {
    return !!(await this._loadingBar());
  }

  async hasCanvas(): Promise<boolean> {
    return !!(await this._canvas());
  }

  async getDisabledNoticeText(): Promise<string | null> {
    const el = await this._disabledNotice();
    return el ? (await el.text()).trim() : null;
  }

  async getErrorBanner(): Promise<ErrorBannerHarness | null> {
    return this._errorBanner();
  }

  async hasWorkUnitsTableFallback(): Promise<boolean> {
    return !!(await this._workUnitsTable());
  }

  async getRows(): Promise<MatRowHarness[]> {
    const table = await this._table();
    return table ? table.getRows() : [];
  }

  async getHeaderTexts(): Promise<string[]> {
    const table = await this._table();
    if (!table) return [];
    const headerRows = await table.getHeaderRows();
    if (!headerRows[0]) return [];
    const cells = await headerRows[0].getCells();
    return Promise.all(cells.map(async (c) => (await c.getText()).trim()));
  }

  async getNoDataMessage(): Promise<string | null> {
    const cell = await this._noDataCell();
    return cell ? (await cell.text()).trim() : null;
  }

  async getCellText(rowIndex: number, columnName: string): Promise<string | null> {
    const rows = await this.getRows();
    const row = rows[rowIndex];
    if (!row) return null;
    const cells = await row.getCells({ columnName });
    return cells[0] ? (await cells[0].getText()).trim() : null;
  }

  async getWidLinkHref(rowIndex: number): Promise<string | null> {
    const rows = await this.getRows();
    const row = rows[rowIndex];
    if (!row) return null;
    const cells = await row.getCells({ columnName: 'wid' });
    if (!cells[0]) return null;
    const link = await (await cells[0].host()).getAttribute('href');
    if (link) return link;
    const anchor = await this.locatorForOptional(
      `[data-testid="trajectory-row"]:nth-of-type(${rowIndex + 1}) .work-unit-link`,
    )();
    return anchor ? anchor.getAttribute('href') : null;
  }
  async getTrialCountText(): Promise<string | null> {
    const el = await this._trialCountBadge();
    return el ? (await el.text()).trim() : null;
  }
  async getActiveBrushChipTexts(): Promise<string[]> {
    const chips = await this._brushChips();
    return Promise.all(chips.map(async (c) => (await c.text()).replace(/close$/, '').trim()));
  }
  async clickClearAxisBrush(index: number): Promise<void> {
    await (await this._clearAxisBtns())[index]?.click();
  }
  async clickClearAllBrushes(): Promise<void> {
    await (await this._clearAllBtn())?.click();
  }
  async getObjectiveAriaSort(): Promise<string | null> {
    const th = await this._objectiveHeader();
    return th ? th.getAttribute('aria-sort') : null;
  }
  async clickObjectiveSort(): Promise<void> {
    await (await this._objectiveSortBtn())?.click();
  }
  async getPageRangeText(): Promise<string | null> {
    const el = await this._pageRange();
    return el ? (await el.text()).trim() : null;
  }
  async selectPageSize(size: number): Promise<void> {
    const select = await this._pageSizeSelect();
    if (!select) return;
    await select.open();
    await select.clickOptions({ text: String(size) });
  }
  async clickPageNav(testId: string): Promise<void> {
    await (await this.locatorForOptional(`[data-testid="${testId}"]`)())?.click();
  }
  async isPageNavDisabled(testId: string): Promise<boolean> {
    const btn = await this.locatorForOptional(`[data-testid="${testId}"]`)();
    return btn ? btn.getProperty<boolean>('disabled') : false;
  }

  private async getRowEl(rowIndex: number): Promise<TestElement | null> {
    const rows = await this.getRows();
    return rows[rowIndex] ? rows[rowIndex].host() : null;
  }
  async dispatchRowEvent(
    rowIndex: number,
    event: string,
    data?: Record<string, string>,
  ): Promise<void> {
    await (await this.getRowEl(rowIndex))?.dispatchEvent(event, data);
  }
  async clickRow(rowIndex: number): Promise<void> {
    await (await this.getRowEl(rowIndex))?.click();
  }
  async getRowAttr(rowIndex: number, attr: string): Promise<string | null> {
    return (await this.getRowEl(rowIndex))?.getAttribute(attr) ?? null;
  }
  async hasRowClass(rowIndex: number, className: string): Promise<boolean> {
    return (await (await this.getRowEl(rowIndex))?.hasClass(className)) ?? false;
  }
  async clickPinButton(rowIndex: number): Promise<void> {
    await (await this.locatorForAll('[data-testid="pin-row-btn"]')())[rowIndex]?.click();
  }
  async clickWidLink(rowIndex: number): Promise<void> {
    await (
      await this.locatorForAll('[data-testid="trajectory-row"] .work-unit-link')()
    )[rowIndex]?.click();
  }
  async pressWidLinkKey(rowIndex: number, key: string): Promise<void> {
    await (
      await this.locatorForAll('[data-testid="trajectory-row"] .work-unit-link')()
    )[rowIndex]?.dispatchEvent('keydown', { key });
  }
  async hasBestTrialMarker(rowIndex: number): Promise<boolean> {
    return !!(await this.locatorForOptional(
      `[data-testid="trajectory-row"]:nth-of-type(${rowIndex + 1}) [data-testid="best-trial-marker"]`,
    )());
  }
}
