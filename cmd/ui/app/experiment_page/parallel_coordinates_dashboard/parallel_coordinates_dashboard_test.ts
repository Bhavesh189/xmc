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

import { signal } from '@angular/core';
import { NoopAnimationsModule } from '@angular/platform-browser/animations';
import { provideRouter } from '@angular/router';
import * as echarts from 'echarts';
import { NEVER, of, throwError } from 'rxjs';

import { buildParallelAxisId } from 'app/common/components/dashboard/parallel_coordinates_options_builder';
import {
  ChartData,
  ParallelCoordinatesData,
  PlotType,
  RunTrajectory,
} from 'app/service/dashboard_models';
import { DashboardService } from 'app/service/dashboard_service';
import { FeatureFlagService } from 'app/service/feature_flag_service';
import { WorkUnitsService } from 'app/service/work_units_service';
import {
  bootstrap,
  bootstrapTemplate,
  cleanState,
  getDebugEl,
  getEl,
  getHarness,
  setupModule,
} from 'app/testing/test';

import { ParallelCoordinatesDashboard } from './parallel_coordinates_dashboard';
import { ParallelCoordinatesDashboardHarness } from './testing/parallel_coordinates_dashboard_harness';

const BIG_WID = '9007199254740993';
const CANVAS_SELECTOR = '[data-testid="parallel-coordinates-canvas"]';

const STUDY_CHART_DATA: ChartData = {
  name: 'experiments/42/charts/study-42-parallel-coordinates',
  xid: 42,
  wid: 0,
  plotsData: [
    {
      plotId: 'parallel',
      type: PlotType.PARALLEL_COORDINATES,
      parallelCoordinatesData: {
        axes: [
          { parameterId: 'lr', scaleType: 'LINEAR', doubleRange: { minValue: 0, maxValue: 1 } },
          {
            parameterId: 'opt',
            scaleType: 'SCALE_TYPE_UNSPECIFIED',
            categoricalValues: ['', 'adam'],
          },
        ],
        objective: { metricId: 'loss', goal: 'MINIMIZE', minValue: 0, maxValue: 1 },
        trajectories: [
          {
            wid: BIG_WID,
            state: 'COMPLETED',
            createTime: '2026-01-01T00:00:00Z',
            completeTime: '2026-01-01T00:10:00Z',
            numericValues: { lr: 0 },
            categoricalValues: { opt: '' },
            objectiveValue: 0,
          },
          {
            wid: '2',
            state: 'RUNNING',
            createTime: '2026-01-01T00:11:00Z',
            numericValues: {},
            categoricalValues: {},
          },
          {
            wid: '3',
            state: 'INITIALIZING',
            numericValues: undefined as unknown as Record<string, number>,
            categoricalValues: undefined as unknown as Record<string, string>,
          },
        ],
      },
    },
  ],
};

describe('ParallelCoordinatesDashboard', () => {
  const state = cleanState(() => {
    const dashboardService = {
      getChartData: vi.fn().mockName('DashboardService.getChartData'),
    };
    const workUnitsService = {
      searchWorkUnits: vi.fn().mockName('WorkUnitsService.searchWorkUnits'),
    };
    const featureFlagService = {
      isPerformanceDashboardEnabled: true,
    };

    dashboardService.getChartData.mockReturnValue(of(STUDY_CHART_DATA));
    workUnitsService.searchWorkUnits.mockReturnValue(of({ workUnits: [] }));

    setupModule({
      imports: [ParallelCoordinatesDashboard, NoopAnimationsModule],
      providers: [
        provideRouter([{ path: '**', children: [] }]),
        { provide: DashboardService, useValue: dashboardService },
        { provide: WorkUnitsService, useValue: workUnitsService },
        { provide: FeatureFlagService, useValue: featureFlagService },
      ],
    });

    return { dashboardService, workUnitsService, featureFlagService };
  }, beforeEach);

  it('skips GetChartData and falls back to WorkUnitsTable when feature flag is disabled', async () => {
    state.featureFlagService.isPerformanceDashboardEnabled = false;
    const comp = bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    expect(state.dashboardService.getChartData).not.toHaveBeenCalled();
    expect(await harness.getDisabledNoticeText()).toContain('Performance dashboards are disabled');
    expect(await harness.hasWorkUnitsTableFallback()).toBe(true);
    expect(await harness.hasCanvas()).toBe(false);
    expect(state.workUnitsService.searchWorkUnits).toHaveBeenCalledTimes(1);

    comp.refresh();
    expect(state.dashboardService.getChartData).not.toHaveBeenCalled();
    expect(state.workUnitsService.searchWorkUnits).toHaveBeenCalledTimes(2);
  });

  it('fetches chart data in a single RPC and renders canvas and trajectories table', async () => {
    bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    expect(state.dashboardService.getChartData).toHaveBeenCalledWith({
      name: 'experiments/42/charts/study-42-parallel-coordinates',
    });
    expect(state.workUnitsService.searchWorkUnits).not.toHaveBeenCalled();
    expect(await harness.hasCanvas()).toBe(true);
    expect(await harness.getRows()).toHaveLength(3);
    expect(await harness.getHeaderTexts()).toEqual([
      '',
      'WID',
      'Status',
      'lr',
      'opt',
      'lossarrow_upward',
      'Created',
      'Completed',
    ]);
    expect(await harness.getTrialCountText()).toBe('Showing 3 of 3 trials');
    expect(await harness.getObjectiveAriaSort()).toBe('ascending');

    // Row 0 preserves 0, "", lossless >53-bit wid, objective 0, and timestamps
    expect(await harness.getCellText(0, 'wid')).toBe(BIG_WID);
    expect(await harness.getWidLinkHref(0)).toBe(`/experiments/42/workUnits/${BIG_WID}`);
    expect(await harness.getCellText(0, 'param_lr')).toBe('0');
    expect(await harness.getCellText(0, 'param_opt')).toBe('""');
    expect(await harness.getCellText(0, 'objective')).toBe('0');
    expect(await harness.getCellText(0, 'created')).toMatch(/\d/);
    expect(await harness.getCellText(0, 'completed')).toMatch(/\d/);

    // Row 1 distinguishes absent values and missing completeTime with em-dash
    expect(await harness.getCellText(1, 'param_lr')).toBe('—');
    expect(await harness.getCellText(1, 'param_opt')).toBe('—');
    expect(await harness.getCellText(1, 'objective')).toBe('—');
    expect(await harness.getCellText(1, 'created')).toMatch(/\d/);
    expect(await harness.getCellText(1, 'completed')).toBe('—');

    // Row 2 handles omitted/undefined parameter maps and timestamps without throwing
    expect(await harness.getCellText(2, 'param_lr')).toBe('—');
    expect(await harness.getCellText(2, 'param_opt')).toBe('—');
    expect(await harness.getCellText(2, 'created')).toBe('—');
    expect(await harness.getCellText(2, 'completed')).toBe('—');
  });

  it('renders empty-study state when trajectories is empty', async () => {
    const emptyTrajectoriesData: ChartData = {
      ...STUDY_CHART_DATA,
      plotsData: [
        {
          ...STUDY_CHART_DATA.plotsData![0],
          parallelCoordinatesData: {
            ...STUDY_CHART_DATA.plotsData![0].parallelCoordinatesData!,
            trajectories: [],
          },
        },
      ],
    };
    state.dashboardService.getChartData.mockReturnValue(of(emptyTrajectoriesData));
    bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    expect(await harness.hasCanvas()).toBe(true);
    expect(await harness.getRows()).toHaveLength(0);
    expect(await harness.getNoDataMessage()).toBe('No trials recorded for this study yet.');
  });

  it('omits objective column when objective is undefined', async () => {
    const withoutObjectiveData: ChartData = {
      ...STUDY_CHART_DATA,
      plotsData: [
        {
          ...STUDY_CHART_DATA.plotsData![0],
          parallelCoordinatesData: {
            ...STUDY_CHART_DATA.plotsData![0].parallelCoordinatesData!,
            objective: undefined,
          },
        },
      ],
    };
    state.dashboardService.getChartData.mockReturnValue(of(withoutObjectiveData));
    bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    expect(await harness.getHeaderTexts()).toEqual([
      '',
      'WID',
      'Status',
      'lr',
      'opt',
      'Created',
      'Completed',
    ]);
  });

  it('falls back to WorkUnitsTable with retryable notice when plotsData is empty', async () => {
    state.dashboardService.getChartData.mockReturnValue(of({ plotsData: [] }));
    bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    const banner = await harness.getErrorBanner();
    expect(banner).not.toBeNull();
    expect(await banner!.getMessage()).toContain('Parallel coordinates data is unavailable');
    expect(await harness.hasWorkUnitsTableFallback()).toBe(true);
    expect(await harness.hasCanvas()).toBe(false);
  });

  it('shows loading bar while GetChartData is pending', async () => {
    state.dashboardService.getChartData.mockReturnValue(NEVER);
    bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    expect(await harness.hasLoadingBar()).toBe(true);
  });

  it('renders provisioning notice and fallback table on 404', async () => {
    state.dashboardService.getChartData.mockReturnValue(throwError(() => ({ status: 404 })));
    bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    const banner = await harness.getErrorBanner();
    expect(banner).not.toBeNull();
    expect(await banner!.getMessage()).toContain('still being provisioned');
    expect(await harness.hasWorkUnitsTableFallback()).toBe(true);
  });

  it('renders error banner and recovers when Retry is clicked', async () => {
    state.dashboardService.getChartData
      .mockReturnValueOnce(throwError(() => new Error('FailedPrecondition')))
      .mockReturnValueOnce(of(STUDY_CHART_DATA));
    bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    const banner = await harness.getErrorBanner();
    expect(banner).not.toBeNull();
    expect(await banner!.getMessage()).toContain('FailedPrecondition');
    expect(await harness.hasWorkUnitsTableFallback()).toBe(true);

    await banner!.clickRetry();
    expect(await harness.getErrorBanner()).toBeNull();
    expect(await harness.hasCanvas()).toBe(true);
    expect(await harness.getRows()).toHaveLength(3);
  });

  it('keeps fallback WorkUnitsTable mounted and refreshes it during pending error retry', async () => {
    state.dashboardService.getChartData
      .mockReturnValueOnce(throwError(() => ({ status: 404 })))
      .mockReturnValueOnce(NEVER);
    const comp = bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    expect(await harness.hasWorkUnitsTableFallback()).toBe(true);
    expect(state.workUnitsService.searchWorkUnits).toHaveBeenCalledTimes(1);

    comp.refresh();
    expect(await harness.hasLoadingBar()).toBe(true);
    expect(await harness.getErrorBanner()).not.toBeNull();
    expect(await harness.hasWorkUnitsTableFallback()).toBe(true);
    expect(state.workUnitsService.searchWorkUnits).toHaveBeenCalledTimes(2);
  });

  function buildPagedStudyData(
    count: number,
    goal: 'MINIMIZE' | 'MAXIMIZE' = 'MINIMIZE',
  ): ChartData {
    const trajectories: RunTrajectory[] = Array.from({ length: count }, (_, i) => ({
      wid: String(i + 1),
      state: 'COMPLETED',
      numericValues: { lr: i * 0.1 },
      categoricalValues: { opt: i % 2 === 0 ? '' : 'adam' },
      objectiveValue: i < count - 2 ? (i + 1) * 0.1 : undefined,
    }));
    return {
      name: 'experiments/42/charts/study-42-parallel-coordinates',
      plotsData: [
        {
          plotId: 'parallel',
          type: PlotType.PARALLEL_COORDINATES,
          parallelCoordinatesData: {
            axes: [
              { parameterId: 'lr', scaleType: 'LINEAR', doubleRange: { minValue: 0, maxValue: 2 } },
              {
                parameterId: 'opt',
                scaleType: 'SCALE_TYPE_UNSPECIFIED',
                categoricalValues: ['', 'adam'],
              },
            ],
            objective: { metricId: 'loss', goal, minValue: 0, maxValue: 2 },
            trajectories,
          },
        },
      ],
    };
  }

  function dispatchBrush(dim: number, intervals: number[][]): void {
    const canvas = getEl(CANVAS_SELECTOR) as HTMLElement;
    echarts.getInstanceByDom(canvas)!.dispatchAction({
      type: 'axisAreaSelect',
      parallelAxisId: buildParallelAxisId(dim),
      intervals,
    });
  }

  it('filters via multi-axis ECharts brushing, clears single/all brushes, and shows zero-match copy', async () => {
    state.dashboardService.getChartData.mockReturnValue(of(buildPagedStudyData(6)));
    bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    expect(await harness.getTrialCountText()).toBe('Showing 6 of 6 trials');
    dispatchBrush(0, [[0, 0.35]]);
    expect(await harness.getTrialCountText()).toBe('Showing 4 of 6 trials');
    expect(await harness.getActiveBrushChipTexts()).toEqual(['lr: 0–0.35']);

    dispatchBrush(1, [[0, 0]]);
    expect(await harness.getTrialCountText()).toBe('Showing 2 of 6 trials');
    expect(await harness.getActiveBrushChipTexts()).toEqual(['lr: 0–0.35', 'opt: ""']);

    await harness.clickClearAxisBrush(0);
    expect(await harness.getTrialCountText()).toBe('Showing 3 of 6 trials');
    expect(await harness.getActiveBrushChipTexts()).toEqual(['opt: ""']);

    dispatchBrush(0, [[1.5, 2.0]]);
    expect(await harness.getTrialCountText()).toBe('Showing 0 of 6 trials');
    expect(await harness.getNoDataMessage()).toBe('No trials match the active axis filters.');

    await harness.clickClearAllBrushes();
    expect(await harness.getTrialCountText()).toBe('Showing 6 of 6 trials');
    expect(await harness.getActiveBrushChipTexts()).toEqual([]);
  });

  it('sorts goal-best first, toggles reverse sort, and keeps unmeasured trials last', async () => {
    state.dashboardService.getChartData.mockReturnValue(of(buildPagedStudyData(5, 'MAXIMIZE')));
    bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    expect(await harness.getObjectiveAriaSort()).toBe('descending');
    expect(await harness.getCellText(0, 'wid')).toBe('3');
    expect(await harness.getCellText(3, 'wid')).toBe('4');
    expect(await harness.getCellText(4, 'wid')).toBe('5');

    await harness.clickObjectiveSort();
    expect(await harness.getObjectiveAriaSort()).toBe('ascending');
    expect(await harness.getCellText(0, 'wid')).toBe('1');
    expect(await harness.getCellText(3, 'wid')).toBe('4');
    expect(await harness.getCellText(4, 'wid')).toBe('5');
  });

  it('paginates after filter+sort, clamps page on filter shrink, preserves state on refresh, and resets on xid change', async () => {
    const xid = signal('42');
    state.dashboardService.getChartData.mockImplementation(() => of(buildPagedStudyData(12)));
    bootstrapTemplate('<xmc-parallel-coordinates-dashboard [xid]="xid()" />', { xid });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    expect(await harness.getRows()).toHaveLength(10);
    expect(await harness.getPageRangeText()).toBe('1–10 of 12');
    expect(await harness.isPageNavDisabled('first-page-btn')).toBe(true);
    expect(await harness.isPageNavDisabled('next-page-btn')).toBe(false);

    await harness.clickPageNav('last-page-btn');
    expect(await harness.getPageRangeText()).toBe('11–12 of 12');
    expect(await harness.isPageNavDisabled('last-page-btn')).toBe(true);

    await harness.selectPageSize(5);
    expect(await harness.getPageRangeText()).toBe('6–10 of 12');

    dispatchBrush(0, [[0, 0.15]]);
    expect(await harness.getPageRangeText()).toBe('1–2 of 2');

    await harness.clickObjectiveSort();
    expect(await harness.getObjectiveAriaSort()).toBe('descending');
    (
      getDebugEl(ParallelCoordinatesDashboard).componentInstance as ParallelCoordinatesDashboard
    ).refresh();
    expect(await harness.getActiveBrushChipTexts()).toEqual(['lr: 0–0.15']);
    expect(await harness.getObjectiveAriaSort()).toBe('descending');

    xid.set('99');
    expect(await harness.getActiveBrushChipTexts()).toEqual([]);
    expect(await harness.getObjectiveAriaSort()).toBe('ascending');
    expect(await harness.getPageRangeText()).toBe('1–5 of 12');
  });

  function getChartSeries(): Array<{ name: string; data: Array<{ name: string }> }> {
    const chart = echarts.getInstanceByDom(getEl(CANVAS_SELECTOR) as HTMLElement)!;
    return (
      (chart.getOption()['series'] as Array<{ name: string; data: Array<{ name: string }> }>) ?? []
    );
  }

  function triggerChartEvent(
    eventName: 'mouseover' | 'mouseout' | 'click',
    payload: unknown,
  ): void {
    const chart = echarts.getInstanceByDom(getEl(CANVAS_SELECTOR) as HTMLElement)!;
    (chart as unknown as { trigger: (e: string, p: unknown) => void }).trigger(eventName, payload);
  }

  it('syncs bidirectional row/curve hover and keyboard focus/Enter/Space pin without interfering with WID links', async () => {
    bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    expect(await harness.getRowAttr(0, 'tabindex')).toBe('0');
    expect(await harness.getRowAttr(0, 'aria-selected')).toBe('false');
    await harness.dispatchRowEvent(0, 'mouseenter');
    expect(await harness.hasRowClass(0, 'trajectory-row-hovered')).toBe(true);
    expect(getChartSeries().find((s) => s.name === 'Hovered trial')?.data[0].name).toBe(BIG_WID);
    await harness.dispatchRowEvent(0, 'mouseleave');
    expect(await harness.hasRowClass(0, 'trajectory-row-hovered')).toBe(false);

    triggerChartEvent('mouseover', { componentType: 'visualMap', name: BIG_WID });
    expect(await harness.hasRowClass(0, 'trajectory-row-hovered')).toBe(false);
    triggerChartEvent('mouseover', { componentType: 'series', name: BIG_WID });
    expect(await harness.hasRowClass(0, 'trajectory-row-hovered')).toBe(true);
    triggerChartEvent('mouseout', { componentType: 'series', name: BIG_WID });
    expect(await harness.hasRowClass(0, 'trajectory-row-hovered')).toBe(false);

    await harness.dispatchRowEvent(0, 'focus');
    expect(await harness.hasRowClass(0, 'trajectory-row-hovered')).toBe(true);
    await harness.pressWidLinkKey(0, 'Enter');
    await harness.clickWidLink(0);
    expect(await harness.getRowAttr(0, 'aria-selected')).toBe('false');

    await harness.dispatchRowEvent(0, 'keydown', { key: 'Enter' });
    expect(await harness.getRowAttr(0, 'aria-selected')).toBe('true');
    expect(await harness.hasRowClass(0, 'trajectory-row-pinned')).toBe(true);
    expect(getChartSeries().find((s) => s.name === 'Pinned trial')?.data[0].name).toBe(BIG_WID);

    await harness.dispatchRowEvent(0, 'keydown', { key: ' ' });
    expect(await harness.getRowAttr(0, 'aria-selected')).toBe('false');
    await harness.dispatchRowEvent(0, 'blur');
    expect(await harness.hasRowClass(0, 'trajectory-row-hovered')).toBe(false);
  });

  // Without stable series ids, replaceMerge recreates every series, which redraws all lines and
  // closes the tooltip on each hover or pin change.
  it('keeps chart series instances when hover and pin change under an active brush', async () => {
    bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);
    const getSeriesModels = () => {
      const chart = echarts.getInstanceByDom(getEl(CANVAS_SELECTOR) as HTMLElement)!;
      const model = (
        chart as unknown as { getModel: () => { getSeries: () => Array<{ name: string }> } }
      ).getModel();
      return new Map(model.getSeries().map((s) => [s.name, s]));
    };
    const expectKept = (before: Map<string, unknown>, names: string[]) => {
      const after = getSeriesModels();
      for (const name of names) {
        expect(before.get(name), name).toBeDefined();
        expect(after.get(name) === before.get(name), `${name} was recreated`).toBe(true);
      }
    };

    dispatchBrush(0, [[0, 0.5]]);
    expect((await harness.getRows()).length).toBeGreaterThan(0);
    const base = ['Measured trials', 'Filtered-out trials'];
    let before = getSeriesModels();
    await harness.dispatchRowEvent(0, 'mouseenter');
    expectKept(before, base);

    before = getSeriesModels();
    await harness.clickPinButton(0);
    expectKept(before, [...base, 'Hovered trial']);

    before = getSeriesModels();
    await harness.dispatchRowEvent(0, 'mouseleave');
    expectKept(before, [...base, 'Pinned trial']);
  });

  it('enforces pin invariants across row/curve clicks, brush exclusion/clear, refresh, and xid changes', async () => {
    const xid = signal('42');
    const withoutBigWid: ChartData = {
      ...STUDY_CHART_DATA,
      plotsData: [
        {
          ...STUDY_CHART_DATA.plotsData![0],
          parallelCoordinatesData: {
            ...STUDY_CHART_DATA.plotsData![0].parallelCoordinatesData!,
            trajectories:
              STUDY_CHART_DATA.plotsData![0].parallelCoordinatesData!.trajectories.slice(1),
          },
        },
      ],
    };
    state.dashboardService.getChartData
      .mockReturnValueOnce(of(STUDY_CHART_DATA))
      .mockReturnValueOnce(of(STUDY_CHART_DATA))
      .mockReturnValueOnce(of(withoutBigWid))
      .mockReturnValue(of(STUDY_CHART_DATA));

    bootstrapTemplate('<xmc-parallel-coordinates-dashboard [xid]="xid()" />', { xid });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);
    const comp = getDebugEl(ParallelCoordinatesDashboard)
      .componentInstance as ParallelCoordinatesDashboard;

    triggerChartEvent('click', { componentType: 'series', name: BIG_WID });
    expect(await harness.hasRowClass(0, 'trajectory-row-pinned')).toBe(true);
    await harness.clickRow(1);
    expect(await harness.hasRowClass(0, 'trajectory-row-pinned')).toBe(false);
    expect(await harness.hasRowClass(1, 'trajectory-row-pinned')).toBe(true);
    await harness.clickPinButton(1);
    expect(await harness.hasRowClass(1, 'trajectory-row-pinned')).toBe(false);

    await harness.clickRow(0);
    dispatchBrush(0, [[0.5, 1.0]]);
    expect(await harness.getRows()).toHaveLength(0);
    await harness.clickClearAllBrushes();
    expect(await harness.getRows()).toHaveLength(3);
    expect(await harness.hasRowClass(0, 'trajectory-row-pinned')).toBe(true);

    comp.refresh();
    expect(await harness.hasRowClass(0, 'trajectory-row-pinned')).toBe(true);
    comp.refresh();
    expect(await harness.hasRowClass(0, 'trajectory-row-pinned')).toBe(false);

    await harness.dispatchRowEvent(0, 'mouseenter');
    await harness.clickRow(0);
    expect(await harness.hasRowClass(0, 'trajectory-row-pinned')).toBe(true);
    xid.set('99');
    expect(await harness.hasRowClass(0, 'trajectory-row-pinned')).toBe(false);
    expect(await harness.hasRowClass(0, 'trajectory-row-hovered')).toBe(false);
  });

  it('emits state outputs, renders bestRunWid marker, and supports selectRun/revealRun hooks', async () => {
    const bestRunWid = signal<string | undefined>('12');
    const latestData = signal<ParallelCoordinatesData | undefined>(undefined);
    const latestPinned = signal<RunTrajectory | undefined>(undefined);
    const latestFiltered = signal<ReadonlySet<string>>(new Set());
    state.dashboardService.getChartData.mockReturnValue(of(buildPagedStudyData(12)));

    bootstrapTemplate(
      `<xmc-parallel-coordinates-dashboard
        xid="42"
        [bestRunWid]="bestRunWid()"
        (parallelDataChange)="latestData.set($event)"
        (pinnedTrajectoryChange)="latestPinned.set($event)"
        (filteredRunWids)="latestFiltered.set($event)"
      />`,
      { bestRunWid, latestData, latestPinned, latestFiltered },
    );
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);
    const comp = getDebugEl(ParallelCoordinatesDashboard)
      .componentInstance as ParallelCoordinatesDashboard;

    expect(latestData()?.trajectories).toHaveLength(12);
    expect(latestPinned()).toBeUndefined();
    expect(latestFiltered().size).toBe(12);
    expect(getChartSeries().find((s) => s.name === 'Best trial')?.data[0].name).toBe('12');

    comp.selectRun('12');
    expect(await harness.getPageRangeText()).toBe('11–12 of 12');
    expect(latestPinned()?.wid).toBe('12');
    expect(await harness.hasRowClass(1, 'trajectory-row-pinned')).toBe(true);
    expect(await harness.hasRowClass(1, 'trajectory-row-best')).toBe(true);
    expect(await harness.hasBestTrialMarker(1)).toBe(true);
    comp.selectRun('12');
    expect(latestPinned()?.wid).toBe('12');

    dispatchBrush(0, [[0, 0.25]]);
    expect(await harness.getActiveBrushChipTexts()).toEqual(['lr: 0–0.25']);
    expect(latestFiltered().has('12')).toBe(false);
    comp.selectRun('12');
    expect(await harness.getActiveBrushChipTexts()).toEqual(['lr: 0–0.25']);

    comp.revealRun('12');
    expect(await harness.getActiveBrushChipTexts()).toEqual([]);
    expect(latestFiltered().has('12')).toBe(true);
    expect(await harness.getPageRangeText()).toBe('11–12 of 12');
    expect(await harness.hasRowClass(1, 'trajectory-row-pinned')).toBe(true);
  });
});
