// Copyright 2025 Google LLC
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
import { getHarness } from '@angular/cdk/testing/catalyst/async';
import { TestBed } from '@angular/core/testing';
import { NoopAnimationsModule } from '@angular/platform-browser/animations';
import {
  ActivatedRoute,
  convertToParamMap,
  ParamMap,
  provideRouter,
  Router,
} from '@angular/router';
import { BehaviorSubject, NEVER, of, Subject, throwError } from 'rxjs';

import { AutoReloadService } from 'app/common/components/autoreloader/autoreloader_service';
import { ConfirmDialogService } from 'app/common/components/confirmation_dialog/confirmation_dialog_service';
import { Experiment } from 'app/protos/experiment_state_server';
import { ArtifactService } from 'app/service/artifact_service';
import { AUTO_REFRESH_INTERVAL_MS, DEFAULT_REFRESH_INTERVAL_MS } from 'app/service/constants';
import { PlotType } from 'app/service/dashboard_models';
import { DashboardService } from 'app/service/dashboard_service';
import { ExperimentService } from 'app/service/experiment_service';
import { FeatureFlagService } from 'app/service/feature_flag_service';
import { SnackbarService } from 'app/service/snackbar_service';
import { StatusMessageService } from 'app/service/status_message_service';
import { WorkUnitsService } from 'app/service/work_units_service';
import { SidePanelService } from 'app/side_panel/side_panel_service';
import { bootstrap, cleanState, setupModule } from 'app/testing/test';

import { ExperimentPage } from './experiment_page';
import { ExperimentPageHarness } from './testing/experiment_page_harness';

const MOCK_EXPERIMENT: Experiment = {
  name: 'experiments/123',
  title: 'Test Experiment',
  creator: 'test-user',
  createTime: '2023-10-27T10:00:00Z',
  status: {
    activeState: 'ACTIVE',
    childStateCounts: [
      { state: 'RUNNING', count: '1' },
      { state: 'COMPLETED', count: '1' },
    ],
  },
};

describe('ExperimentPage Component', () => {
  const state = cleanState(() => {
    const experimentService = {
      getExperiment: vi.fn().mockName('ExperimentService.getExperiment'),
    };
    const workUnitsService = {
      batchStopWorkUnits: vi.fn().mockName('WorkUnitsService.batchStopWorkUnits'),
      batchRestartWorkUnits: vi.fn().mockName('WorkUnitsService.batchRestartWorkUnits'),
      searchWorkUnits: vi.fn().mockName('WorkUnitsService.searchWorkUnits'),
    };
    const snackbarService = {
      open: vi.fn().mockName('SnackbarService.open'),
    };
    const confirmDialogService = {
      open: vi.fn().mockName('ConfirmDialogService.open'),
    };
    const sidePanelService = {
      openSidePanel: vi.fn().mockName('SidePanelService.openSidePanel'),
    };
    const artifactService = {
      listArtifacts: vi.fn().mockName('ArtifactService.listArtifacts'),
    };
    const statusMessageService = {
      listStatusMessages: vi.fn().mockName('StatusMessageService.listStatusMessages'),
    };
    const dashboardService = {
      getChartData: vi.fn().mockName('DashboardService.getChartData'),
    };
    const featureFlagService = {
      isPerformanceDashboardEnabled: true,
    };
    const autoReloadServiceMock = {
      createReloader: () => ({
        reloader$: NEVER,
        start: () => {},
        stop: () => {},
      }),
    };

    experimentService.getExperiment.mockReturnValue(of(MOCK_EXPERIMENT));
    workUnitsService.searchWorkUnits.mockReturnValue(of({ workUnits: [] }));
    artifactService.listArtifacts.mockReturnValue(of({ artifacts: [] }));
    statusMessageService.listStatusMessages.mockReturnValue(of({ statusMessages: [] }));
    const emptyParallelPlot = {
      plotId: 'parallel',
      type: PlotType.PARALLEL_COORDINATES,
      parallelCoordinatesData: { axes: [], trajectories: [] },
    };
    dashboardService.getChartData.mockReturnValue(of({ plotsData: [emptyParallelPlot] }));

    const paramMap = new BehaviorSubject<ParamMap>(convertToParamMap({ xid: '123' }));
    const queryParamMap = new BehaviorSubject<ParamMap>(convertToParamMap({}));
    const mockActivatedRoute = {
      paramMap: paramMap.asObservable(),
      queryParamMap: queryParamMap.asObservable(),
      snapshot: {
        get queryParamMap() {
          return queryParamMap.value;
        },
      },
    };

    setupModule({
      imports: [
        ExperimentPage,
        NoopAnimationsModule, // This makes test faster and more stable.
      ],
      providers: [
        provideRouter([]),
        { provide: AUTO_REFRESH_INTERVAL_MS, useValue: DEFAULT_REFRESH_INTERVAL_MS },
        { provide: ExperimentService, useValue: experimentService },
        { provide: WorkUnitsService, useValue: workUnitsService },
        { provide: SnackbarService, useValue: snackbarService },
        { provide: ConfirmDialogService, useValue: confirmDialogService },
        { provide: SidePanelService, useValue: sidePanelService },
        { provide: ActivatedRoute, useValue: mockActivatedRoute },
        { provide: ArtifactService, useValue: artifactService },
        { provide: StatusMessageService, useValue: statusMessageService },
        { provide: DashboardService, useValue: dashboardService },
        { provide: FeatureFlagService, useValue: featureFlagService },
        { provide: AutoReloadService, useValue: autoReloadServiceMock },
      ],
    });

    return {
      experimentService,
      workUnitsService,
      snackbarService,
      confirmDialogService,
      sidePanelService,
      mockActivatedRoute,
      paramMap,
      queryParamMap,
      artifactService,
      dashboardService,
      featureFlagService,
    };
  }, beforeEach);

  it('should be created', () => {
    const comp = bootstrap(ExperimentPage);

    expect(comp).toBeTruthy();
    expect(state.experimentService.getExperiment).toHaveBeenCalledWith('123');
  });

  it('should stop experiment when confirmed', async () => {
    state.confirmDialogService.open.mockReturnValue(of(true));
    state.workUnitsService.batchStopWorkUnits.mockReturnValue(of({}));
    bootstrap(ExperimentPage);

    const harness = await getHarness(ExperimentPageHarness);
    await harness.clickStopExperiment();

    expect(state.confirmDialogService.open).toHaveBeenCalled();
    expect(state.workUnitsService.batchStopWorkUnits).toHaveBeenCalledWith('123');
    expect(state.snackbarService.open).toHaveBeenCalledWith('Stopping experiment.');
  });

  it('should restart experiment when confirmed', async () => {
    state.confirmDialogService.open.mockReturnValue(of(true));
    state.workUnitsService.batchRestartWorkUnits.mockReturnValue(of({}));
    bootstrap(ExperimentPage);

    const harness = await getHarness(ExperimentPageHarness);
    await harness.clickRestartExperiment();

    expect(state.confirmDialogService.open).toHaveBeenCalled();
    expect(state.workUnitsService.batchRestartWorkUnits).toHaveBeenCalledWith('123');
    expect(state.snackbarService.open).toHaveBeenCalledWith('Restarting experiment.');
  });

  it('should open side panel for editing experiment', async () => {
    bootstrap(ExperimentPage);

    const harness = await getHarness(ExperimentPageHarness);
    await harness.clickEditExperiment();

    expect(state.sidePanelService.openSidePanel).toHaveBeenCalled();
  });

  describe('Loading states', () => {
    it('should show loading bar', async () => {
      state.experimentService.getExperiment.mockReturnValue(NEVER);
      bootstrap(ExperimentPage);
      const harness = await getHarness(ExperimentPageHarness);

      expect(await harness.isLoading()).toBe(true);
      expect(await harness.hasTitle()).toBe(false);
    });

    it('should show refreshing', async () => {
      state.experimentService.getExperiment
        .mockReturnValueOnce(of(MOCK_EXPERIMENT))
        .mockReturnValueOnce(NEVER);
      const comp = bootstrap(ExperimentPage);
      comp.refresh();
      const harness = await getHarness(ExperimentPageHarness);

      expect(await harness.isRefreshing()).toBe(true);
      expect(await harness.hasTitle()).toBe(true);
    });

    it('should hide loading bar when not fetching', async () => {
      state.experimentService.getExperiment.mockReturnValue(of(MOCK_EXPERIMENT));
      bootstrap(ExperimentPage);
      const harness = await getHarness(ExperimentPageHarness);

      expect(await harness.hasLoadingBar()).toBe(false);
      expect(await harness.hasTitle()).toBe(true);
    });
  });

  it('should show Status History tab', async () => {
    bootstrap(ExperimentPage);
    const harness = await getHarness(ExperimentPageHarness);

    expect(await harness.hasStatusHistoryTab()).toBe(true);
  });

  describe('Study scorecards and refresh recovery', () => {
    it('does not render study scorecards for STANDARD experiments', async () => {
      state.experimentService.getExperiment.mockReturnValue(
        of({
          ...MOCK_EXPERIMENT,
          experimentType: 'STANDARD',
          studyConfig: { algorithm: 'RANDOM_SEARCH', maxParallelTrials: 4 },
        }),
      );
      bootstrap(ExperimentPage);
      const harness = await getHarness(ExperimentPageHarness);

      expect(await harness.hasStudyBudgetScorecard()).toBe(false);
      expect(await harness.hasStudyAlgorithmScorecard()).toBe(false);
      expect(await harness.hasStudySearchSpaceScorecard()).toBe(false);
    });

    it('renders StudyBudgetScorecard, StudyAlgorithmScorecard, and StudySearchSpaceScorecard for STUDY experiments', async () => {
      state.experimentService.getExperiment.mockReturnValue(
        of({
          ...MOCK_EXPERIMENT,
          experimentType: 'STUDY',
          studyConfig: {
            maxTrialBudget: 10,
            algorithm: 'QUASI_RANDOM_SEARCH',
            maxParallelTrials: 4,
            parameters: [
              {
                parameterId: 'learning_rate',
                scaleType: 'LOG',
                doubleValueSpec: { minValue: 0.0001, maxValue: 0.1 },
              },
            ],
          },
          status: {
            activeState: 'ACTIVE',
            launchState: 'LAUNCHING',
            childStateCounts: [{ state: 'COMPLETED', count: '4' }],
          },
        }),
      );
      bootstrap(ExperimentPage);
      const harness = await getHarness(ExperimentPageHarness);

      expect(await harness.hasStudyBudgetScorecard()).toBe(true);
      const scorecard = await harness.getStudyBudgetScorecard();
      expect(await scorecard.getBudgetValue()).toBe('4 / 10');
      expect(await scorecard.getLifecycleLabel()).toBe('Launching');

      expect(await harness.hasStudyAlgorithmScorecard()).toBe(true);
      const algorithmCard = await harness.getStudyAlgorithmScorecard();
      expect(await algorithmCard.getAlgorithm()).toBe('Quasi-Random Search');
      expect(await algorithmCard.getParallelTrialsValue()).toBe('4');

      expect(await harness.hasStudySearchSpaceScorecard()).toBe(true);
      const searchSpaceCard = await harness.getStudySearchSpaceScorecard();
      expect(await searchSpaceCard.getParameterCountText()).toBe('1 parameter');
      expect(await searchSpaceCard.getChipNames()).toEqual(['learning_rate']);
    });

    it('renders StudyAlgorithmScorecard and StudySearchSpaceScorecard when performance dashboards are disabled', async () => {
      state.featureFlagService.isPerformanceDashboardEnabled = false;
      state.experimentService.getExperiment.mockReturnValue(
        of({
          ...MOCK_EXPERIMENT,
          experimentType: 'STUDY',
          studyConfig: {
            maxTrialBudget: 20,
            algorithm: 'GRID_SEARCH',
            maxParallelTrials: 2,
            parameters: [
              {
                parameterId: 'optimizer',
                scaleType: 'SCALE_TYPE_UNSPECIFIED',
                categoricalValueSpec: { values: ['adam', 'sgd'] },
              },
            ],
          },
        }),
      );
      bootstrap(ExperimentPage);
      const harness = await getHarness(ExperimentPageHarness);

      expect(await harness.hasStudyBudgetScorecard()).toBe(true);
      expect(await harness.hasStudyAlgorithmScorecard()).toBe(true);
      expect(await harness.hasStudySearchSpaceScorecard()).toBe(true);
      const algorithmCard = await harness.getStudyAlgorithmScorecard();
      expect(await algorithmCard.getAlgorithm()).toBe('Grid Search');
      expect(await algorithmCard.getParallelTrialsValue()).toBe('2');
      const searchSpaceCard = await harness.getStudySearchSpaceScorecard();
      expect(await searchSpaceCard.getChipNames()).toEqual(['optimizer']);
      expect(state.dashboardService.getChartData).not.toHaveBeenCalled();
    });

    it('updates StudyAlgorithmScorecard and StudySearchSpaceScorecard after a refresh', async () => {
      const initialStudy: Experiment = {
        ...MOCK_EXPERIMENT,
        experimentType: 'STUDY',
        studyConfig: {
          algorithm: 'RANDOM_SEARCH',
          maxParallelTrials: 2,
          parameters: [
            {
              parameterId: 'lr',
              scaleType: 'LOG',
              doubleValueSpec: { minValue: 0.001, maxValue: 0.1 },
            },
          ],
        },
      };
      const refreshedStudy: Experiment = {
        ...initialStudy,
        studyConfig: {
          algorithm: 'GRID_SEARCH',
          maxParallelTrials: 8,
          parameters: [
            {
              parameterId: 'batch_size',
              scaleType: 'LINEAR',
              integerValueSpec: { minValue: '16', maxValue: '128' },
            },
            {
              parameterId: 'dropout',
              scaleType: 'SCALE_TYPE_UNSPECIFIED',
              doubleValueSpec: { minValue: 0.1, maxValue: 0.5 },
            },
          ],
        },
      };
      state.experimentService.getExperiment
        .mockReturnValueOnce(of(initialStudy))
        .mockReturnValueOnce(of(refreshedStudy));

      const comp = bootstrap(ExperimentPage);
      const harness = await getHarness(ExperimentPageHarness);
      const algorithmCard = await harness.getStudyAlgorithmScorecard();
      const searchSpaceCard = await harness.getStudySearchSpaceScorecard();
      expect(await algorithmCard.getAlgorithm()).toBe('Random Search');
      expect(await algorithmCard.getParallelTrialsValue()).toBe('2');
      expect(await searchSpaceCard.getChipNames()).toEqual(['lr']);

      comp.refresh();
      expect(await algorithmCard.getAlgorithm()).toBe('Grid Search');
      expect(await algorithmCard.getParallelTrialsValue()).toBe('8');
      expect(await searchSpaceCard.getParameterCountText()).toBe('2 parameters');
      expect(await searchSpaceCard.getChipNames()).toEqual(['batch_size', 'dropout']);
    });

    it('recovers on subsequent refresh after a failed getExperiment refresh', async () => {
      const initialStudy: Experiment = {
        ...MOCK_EXPERIMENT,
        experimentType: 'STUDY',
        studyConfig: { maxTrialBudget: 10 },
        status: {
          activeState: 'ACTIVE',
          launchState: 'LAUNCHING',
          childStateCounts: [{ state: 'COMPLETED', count: '2' }],
        },
      };
      const updatedStudy: Experiment = {
        ...initialStudy,
        status: {
          activeState: 'INACTIVE',
          launchState: 'COMPLETED',
          childStateCounts: [{ state: 'COMPLETED', count: '10' }],
        },
      };

      state.experimentService.getExperiment
        .mockReturnValueOnce(of(initialStudy))
        .mockReturnValueOnce(throwError(() => new Error('transient error')))
        .mockReturnValueOnce(of(updatedStudy));

      const comp = bootstrap(ExperimentPage);
      const harness = await getHarness(ExperimentPageHarness);
      expect(await (await harness.getStudyBudgetScorecard()).getBudgetValue()).toBe('2 / 10');

      comp.refresh();
      expect(state.snackbarService.open).toHaveBeenCalledWith(
        'Failed to fetch experiment: transient error',
      );
      expect(await (await harness.getStudyBudgetScorecard()).getBudgetValue()).toBe('2 / 10');

      comp.refresh();
      const scorecard = await harness.getStudyBudgetScorecard();
      expect(await scorecard.getBudgetValue()).toBe('10 / 10');
      expect(await scorecard.getLifecycleLabel()).toBe('Completed');
    });
  });

  it('should render WorkUnitsTable for STANDARD experiments', async () => {
    bootstrap(ExperimentPage);
    const harness = await getHarness(ExperimentPageHarness);
    expect(await harness.hasWorkUnitsTable()).toBe(true);
    expect(await harness.hasParallelCoordinatesDashboard()).toBe(false);
    expect(await harness.hasStudyBestTrialScorecard()).toBe(false);
  });

  it('should render ParallelCoordinatesDashboard and StudyBestTrialScorecard for STUDY experiments', async () => {
    state.experimentService.getExperiment.mockReturnValue(
      of({ ...MOCK_EXPERIMENT, experimentType: 'STUDY' }),
    );
    const parallelCoordinatesData = {
      axes: [],
      objective: { metricId: 'val_loss', goal: 'MINIMIZE' as const, minValue: 0.1, maxValue: 0.9 },
      trajectories: [
        {
          wid: '4',
          state: 'COMPLETED' as const,
          objectiveValue: 0.12,
          numericValues: {},
          categoricalValues: {},
        },
      ],
    };
    state.dashboardService.getChartData.mockReturnValue(
      of({ plotsData: [{ type: 'PARALLEL_COORDINATES', parallelCoordinatesData }] }),
    );
    const comp = bootstrap(ExperimentPage);
    const harness = await getHarness(ExperimentPageHarness);
    expect(await harness.hasParallelCoordinatesDashboard()).toBe(true);
    expect(await harness.hasWorkUnitsTable()).toBe(false);
    const bestCard = await harness.getStudyBestTrialScorecard();
    expect([await bestCard.getObjective(), await bestCard.getWidText()]).toEqual(['0.12', 'WID 4']);

    comp.refresh();
    expect(state.dashboardService.getChartData).toHaveBeenCalledTimes(2);
  });

  describe('Study identity, configuration, and actions', () => {
    const STUDY_EXPERIMENT: Experiment = {
      ...MOCK_EXPERIMENT,
      experimentType: 'STUDY',
      notes: 'Baseline learning rate sweep',
      studyConfig: {
        metrics: [{ metricId: 'val_loss', goal: 'MINIMIZE' }],
        algorithm: 'RANDOM_SEARCH',
        maxTrialBudget: 25,
        maxParallelTrials: 5,
      },
    };

    it('shows STUDY badge, Experiment type row, Study Configuration & Notes, and preserves notes and tabs', async () => {
      state.experimentService.getExperiment.mockReturnValue(of(STUDY_EXPERIMENT));
      bootstrap(ExperimentPage);
      const harness = await getHarness(ExperimentPageHarness);

      expect(await harness.hasStudyBadge()).toBe(true);
      expect(await harness.getStudyBadgeText()).toBe('STUDY (HPO)');
      expect(await harness.hasExperimentTypeRow()).toBe(true);
      expect(await harness.getExperimentTypeText()).toBe('STUDY (HPO)');
      expect(await harness.getNotesSectionTitle()).toBe('Study Configuration & Notes');
      expect(await harness.getNotesText()).toBe('Baseline learning rate sweep');
      expect(await harness.hasStudyConfigSummary()).toBe(true);
      expect(await harness.hasEditButton()).toBe(true);
      expect(await harness.getTabLabels()).toEqual(['Work Units', 'Artifacts', 'Status History']);

      const summary = await harness.getStudyConfigSummary();
      expect(await summary.getRowValue('metric')).toBe('val_loss');
      expect(await summary.getRowValue('goal')).toBe('Minimize');
      expect(await summary.getRowValue('algorithm')).toBe('Random Search');
      expect(await summary.getRowValue('budget')).toBe('25');
      expect(await summary.getRowValue('parallelTrials')).toBe('5');
    });

    it('keeps STANDARD experiment with study-like title, tags, and studyConfig unchanged', async () => {
      state.experimentService.getExperiment.mockReturnValue(
        of({
          ...MOCK_EXPERIMENT,
          experimentType: 'STANDARD',
          title: 'HPO STUDY sweep',
          tags: ['STUDY', 'hpo'],
          notes: 'Standard notes',
          studyConfig: STUDY_EXPERIMENT.studyConfig,
        }),
      );
      bootstrap(ExperimentPage);
      const harness = await getHarness(ExperimentPageHarness);

      expect(await harness.hasStudyBadge()).toBe(false);
      expect(await harness.hasExperimentTypeRow()).toBe(false);
      expect(await harness.getNotesSectionTitle()).toBe('Notes');
      expect(await harness.getNotesText()).toBe('Standard notes');
      expect(await harness.hasStudyConfigSummary()).toBe(false);
      expect(await harness.getStopButtonText()).toContain('Stop Experiment');
      expect(await harness.hasRestartButton()).toBe(true);
      expect(await harness.getTabLabels()).toEqual(['Work Units', 'Artifacts', 'Status History']);
    });

    it('keeps EXPERIMENT_TYPE_UNSPECIFIED experiments unchanged', async () => {
      state.experimentService.getExperiment.mockReturnValue(
        of({ ...MOCK_EXPERIMENT, experimentType: 'EXPERIMENT_TYPE_UNSPECIFIED' }),
      );
      bootstrap(ExperimentPage);
      const harness = await getHarness(ExperimentPageHarness);

      expect(await harness.hasStudyBadge()).toBe(false);
      expect(await harness.hasExperimentTypeRow()).toBe(false);
      expect(await harness.getNotesSectionTitle()).toBe('Notes');
      expect(await harness.hasStudyConfigSummary()).toBe(false);
      expect(await harness.hasRestartButton()).toBe(true);
    });

    it('relabels Stop to Stop current trials with honest dialog and snackbar and hides Restart on STUDY', async () => {
      state.experimentService.getExperiment.mockReturnValue(of(STUDY_EXPERIMENT));
      state.confirmDialogService.open.mockReturnValue(of(true));
      state.workUnitsService.batchStopWorkUnits.mockReturnValue(of({}));
      bootstrap(ExperimentPage);
      const harness = await getHarness(ExperimentPageHarness);

      expect(await harness.hasRestartButton()).toBe(false);
      const stopLabel = await harness.getStopButtonText();
      expect(stopLabel).toContain('Stop current trials');
      expect(stopLabel).not.toContain('Stop Experiment');

      await harness.clickStopExperiment();

      expect(state.confirmDialogService.open).toHaveBeenCalledWith({
        title: 'Stop Current Trials',
        message: expect.stringMatching(/current trials.*not cancel the study.*budget/i),
      });
      expect(state.workUnitsService.batchStopWorkUnits).toHaveBeenCalledWith('123');
      expect(state.snackbarService.open).toHaveBeenCalledWith('Stopping current trials.');
    });

    it('shows matching snackbar error when Stop current trials fails on STUDY', async () => {
      state.experimentService.getExperiment.mockReturnValue(of(STUDY_EXPERIMENT));
      state.confirmDialogService.open.mockReturnValue(of(true));
      state.workUnitsService.batchStopWorkUnits.mockReturnValue(throwError(() => 'rpc error'));
      bootstrap(ExperimentPage);
      const harness = await getHarness(ExperimentPageHarness);

      await harness.clickStopExperiment();

      expect(state.snackbarService.open).toHaveBeenCalledWith(
        'Failed to stop current trials, error: rpc error',
      );
    });

    it('hides Stop button for inactive STUDY experiments', async () => {
      state.experimentService.getExperiment.mockReturnValue(
        of({
          ...STUDY_EXPERIMENT,
          status: { ...STUDY_EXPERIMENT.status, activeState: 'INACTIVE' },
        }),
      );
      bootstrap(ExperimentPage);
      const harness = await getHarness(ExperimentPageHarness);

      expect(await harness.hasStopButton()).toBe(false);
      expect(await harness.hasRestartButton()).toBe(false);
    });
  });

  describe('Route change isolation and shared experiment stream', () => {
    const EXP_123: Experiment = {
      ...MOCK_EXPERIMENT,
      name: 'experiments/123',
      title: 'Experiment 123',
      urls: [{ displayName: 'Logs 123', url: 'https://example.com/123' }],
    };
    const EXP_456: Experiment = {
      ...MOCK_EXPERIMENT,
      name: 'experiments/456',
      title: 'Experiment 456',
      urls: [{ displayName: 'Logs 456', url: 'https://example.com/456' }],
    };

    it('clears old metadata and URLs immediately on route change while new response is pending', async () => {
      const delayed456$ = new Subject<Experiment>();
      state.experimentService.getExperiment
        .mockReturnValueOnce(of(EXP_123))
        .mockReturnValueOnce(delayed456$);

      bootstrap(ExperimentPage);
      const harness = await getHarness(ExperimentPageHarness);

      expect(await harness.getTitleText()).toBe('Experiment 123');
      expect(await harness.getUrlLinkHrefs()).toEqual(['https://example.com/123']);

      state.paramMap.next(convertToParamMap({ xid: '456' }));

      expect(await harness.hasTitle()).toBe(false);
      expect(await harness.hasUrlsWidget()).toBe(false);
      expect(await harness.isLoading()).toBe(true);
      expect(await harness.isRefreshing()).toBe(false);

      delayed456$.next(EXP_456);
      delayed456$.complete();

      expect(await harness.getTitleText()).toBe('Experiment 456');
      expect(await harness.getUrlLinkHrefs()).toEqual(['https://example.com/456']);
      expect(await harness.hasLoadingBar()).toBe(false);
    });

    it('keeps old metadata hidden when new XID fetch fails and recovers on refresh', async () => {
      state.experimentService.getExperiment
        .mockReturnValueOnce(of(EXP_123))
        .mockReturnValueOnce(throwError(() => new Error('not found')))
        .mockReturnValueOnce(of(EXP_456));

      const comp = bootstrap(ExperimentPage);
      const harness = await getHarness(ExperimentPageHarness);
      expect(await harness.getTitleText()).toBe('Experiment 123');

      state.paramMap.next(convertToParamMap({ xid: '456' }));

      expect(state.snackbarService.open).toHaveBeenCalledWith(
        'Failed to fetch experiment: not found',
      );
      expect(await harness.hasTitle()).toBe(false);
      expect(await harness.hasUrlsWidget()).toBe(false);
      expect(await harness.hasLoadingBar()).toBe(false);

      comp.refresh();

      expect(await harness.getTitleText()).toBe('Experiment 456');
      expect(await harness.getUrlLinkHrefs()).toEqual(['https://example.com/456']);
    });

    it('keeps loading bar visible when an in-flight fetch is superseded by route change or refresh', async () => {
      const firstRequest$ = new Subject<Experiment>();
      const secondRequest$ = new Subject<Experiment>();
      const thirdRequest$ = new Subject<Experiment>();
      state.experimentService.getExperiment
        .mockReturnValueOnce(firstRequest$)
        .mockReturnValueOnce(secondRequest$)
        .mockReturnValueOnce(thirdRequest$);

      const comp = bootstrap(ExperimentPage);
      const harness = await getHarness(ExperimentPageHarness);
      expect(await harness.isLoading()).toBe(true);

      state.paramMap.next(convertToParamMap({ xid: '456' }));
      expect(await harness.isLoading()).toBe(true);

      comp.refresh();
      expect(await harness.isLoading()).toBe(true);

      thirdRequest$.next(EXP_456);
      thirdRequest$.complete();

      expect(await harness.hasLoadingBar()).toBe(false);
      expect(await harness.getTitleText()).toBe('Experiment 456');
    });

    it('makes exactly one getExperiment request per initial load, refresh, and route change', async () => {
      state.experimentService.getExperiment.mockReturnValue(of(EXP_123));
      const comp = bootstrap(ExperimentPage);
      await getHarness(ExperimentPageHarness);

      expect(state.experimentService.getExperiment).toHaveBeenCalledTimes(1);
      expect(state.experimentService.getExperiment).toHaveBeenLastCalledWith('123');

      comp.refresh();
      await getHarness(ExperimentPageHarness);
      expect(state.experimentService.getExperiment).toHaveBeenCalledTimes(2);

      state.experimentService.getExperiment.mockReturnValue(of(EXP_456));
      state.paramMap.next(convertToParamMap({ xid: '456' }));
      await getHarness(ExperimentPageHarness);
      expect(state.experimentService.getExperiment).toHaveBeenCalledTimes(3);
      expect(state.experimentService.getExperiment).toHaveBeenLastCalledWith('456');
    });

    it('syncs tabs bidirectionally with ?tab= query parameter', async () => {
      bootstrap(ExperimentPage);
      const navSpy = vi.spyOn(TestBed.inject(Router), 'navigate').mockResolvedValue(true);
      const harness = await getHarness(ExperimentPageHarness);
      await harness.selectTab('Work Units');
      expect(navSpy).not.toHaveBeenCalled();
      state.queryParamMap.next(convertToParamMap({ tab: 'artifacts' }));
      expect(await harness.getSelectedTabLabel()).toBe('Artifacts');
      state.queryParamMap.next(convertToParamMap({ tab: 'work-units' }));
      expect(await harness.getSelectedTabLabel()).toBe('Work Units');
      await harness.selectTab('Artifacts');
      expect(navSpy).toHaveBeenCalledWith(
        [],
        expect.objectContaining({ queryParams: { tab: 'artifacts' }, replaceUrl: true }),
      );
    });
  });
});
