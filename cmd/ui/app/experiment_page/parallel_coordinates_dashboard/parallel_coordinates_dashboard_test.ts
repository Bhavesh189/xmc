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

import { NoopAnimationsModule } from '@angular/platform-browser/animations';
import { provideRouter } from '@angular/router';
import * as echarts from 'echarts';
import { NEVER, of, throwError } from 'rxjs';

import { ChartData, PlotType, RunTrajectory } from 'app/service/dashboard_models';
import { DashboardService } from 'app/service/dashboard_service';
import { FeatureFlagService } from 'app/service/feature_flag_service';
import { WorkUnitsService } from 'app/service/work_units_service';
import { bootstrap, cleanState, getHarness, setupModule } from 'app/testing/test';

import { ParallelCoordinatesDashboard } from './parallel_coordinates_dashboard';
import { ParallelCoordinatesDashboardHarness } from './testing/parallel_coordinates_dashboard_harness';

const BIG_WID = '9007199254740993';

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
        provideRouter([]),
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

    comp.refresh();
    expect(state.dashboardService.getChartData).not.toHaveBeenCalled();
    expect(await harness.getDisabledNoticeText()).toContain('Performance dashboards are disabled');
    expect(await harness.hasWorkUnitsTableFallback()).toBe(true);
    expect(await harness.hasCanvas()).toBe(false);
  });

  it('fetches chart data in a single RPC and renders canvas and trajectories table', async () => {
    bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    expect(state.dashboardService.getChartData).toHaveBeenCalledWith({
      name: 'experiments/42/charts/study-42-parallel-coordinates',
    });
    expect(state.workUnitsService.searchWorkUnits).not.toHaveBeenCalled();
    expect(await harness.hasCanvas()).toBe(true);
    expect(await harness.getRows()).toHaveLength(2);

    // Row 0 preserves 0, "", lossless >53-bit wid, and objective 0
    expect(await harness.getCellText(0, 'wid')).toBe(BIG_WID);
    expect(await harness.getWidLinkHref(0)).toBe(`/experiments/42/workUnits/${BIG_WID}`);
    expect(await harness.getCellText(0, 'param_lr')).toBe('0');
    expect(await harness.getCellText(0, 'param_opt')).toBe('""');
    expect(await harness.getCellText(0, 'objective')).toBe('0');

    // Row 1 distinguishes absent values with em-dash
    expect(await harness.getCellText(1, 'param_lr')).toBe('—');
    expect(await harness.getCellText(1, 'param_opt')).toBe('—');
    expect(await harness.getCellText(1, 'objective')).toBe('—');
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
    expect(await harness.getRows()).toHaveLength(2);
  });

  it('uses default fallback notice on 5xx errors without message', async () => {
    state.dashboardService.getChartData.mockReturnValue(throwError(() => ({ status: 503 })));
    bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    const banner = await harness.getErrorBanner();
    expect(banner).not.toBeNull();
    expect(await banner!.getMessage()).toContain(
      'Failed to load study parallel coordinates chart.',
    );
    expect(await harness.hasWorkUnitsTableFallback()).toBe(true);
  });

  it('renders empty state and omits objective column when objective and trajectories are absent', async () => {
    state.dashboardService.getChartData.mockReturnValue(
      of({
        name: 'experiments/42/charts/study-42-parallel-coordinates',
        plotsData: [
          {
            plotId: 'parallel',
            type: PlotType.PARALLEL_COORDINATES,
            parallelCoordinatesData: {
              axes: [
                {
                  parameterId: 'lr',
                  scaleType: 'LINEAR',
                  doubleRange: { minValue: 0, maxValue: 1 },
                },
              ],
              trajectories: [],
            },
          },
        ],
      }),
    );
    bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    expect(await harness.hasCanvas()).toBe(true);
    expect(await harness.getRows()).toHaveLength(0);
    expect(await harness.getHeaderTexts()).toEqual(['WID', 'Status', 'lr', 'Created', 'Completed']);
    expect(await harness.getNoDataText()).toBe('No trials recorded for this study yet.');
  });

  it('re-initializes ECharts when canvas DOM changes and disposes on destroy', async () => {
    const comp = bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);
    expect(await harness.hasCanvas()).toBe(true);

    const canvasEl = comp.chartCanvas()?.nativeElement;
    expect(canvasEl).toBeDefined();
    const initialChart = echarts.getInstanceByDom(canvasEl!);
    expect(initialChart).toBeDefined();

    // Simulate a detached canvas element so getDom() !== canvasEl triggers disposal + re-init.
    const detachedDom = document.createElement('div');
    vi.spyOn(initialChart!, 'getDom').mockReturnValue(detachedDom);
    state.dashboardService.getChartData.mockReturnValue(of(structuredClone(STUDY_CHART_DATA)));
    comp.refresh();
    await harness.hasCanvas();

    expect(initialChart!.isDisposed()).toBe(true);
    const reinitializedChart = echarts.getInstanceByDom(canvasEl!);
    expect(reinitializedChart).toBeDefined();
    expect(reinitializedChart).not.toBe(initialChart);
    expect(reinitializedChart!.isDisposed()).toBeFalsy();

    comp.ngOnDestroy();
    expect(reinitializedChart!.isDisposed()).toBe(true);
  });

  it('handles trajectories with undefined numericValues and categoricalValues maps', async () => {
    const partialTrajectory = { wid: '99', state: 'RUNNING' } as unknown as RunTrajectory;
    state.dashboardService.getChartData.mockReturnValue(
      of({
        name: 'experiments/42/charts/study-42-parallel-coordinates',
        plotsData: [
          {
            plotId: 'parallel',
            type: PlotType.PARALLEL_COORDINATES,
            parallelCoordinatesData: {
              axes: STUDY_CHART_DATA.plotsData![0].parallelCoordinatesData!.axes,
              trajectories: [partialTrajectory],
            },
          },
        ],
      }),
    );
    bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);

    expect(await harness.getRows()).toHaveLength(1);
    expect(await harness.getCellText(0, 'param_lr')).toBe('—');
    expect(await harness.getCellText(0, 'param_opt')).toBe('—');
  });

  it('preserves existing chart data and marks loading bar as refreshing on refresh', async () => {
    state.dashboardService.getChartData
      .mockReturnValueOnce(of(STUDY_CHART_DATA))
      .mockReturnValueOnce(NEVER);
    const comp = bootstrap(ParallelCoordinatesDashboard, { xid: '42' });
    const harness = await getHarness(ParallelCoordinatesDashboardHarness);
    expect(await harness.hasLoadingBar()).toBe(false);

    comp.refresh();
    expect(await harness.hasLoadingBar()).toBe(true);
    expect(await harness.isRefreshing()).toBe(true);
    expect(await harness.hasCanvas()).toBe(true);
    expect(await harness.getRows()).toHaveLength(2);
  });
});
