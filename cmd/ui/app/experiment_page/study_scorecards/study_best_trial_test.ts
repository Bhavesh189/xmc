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

import {
  ObjectiveGoalType,
  ParallelAxis,
  ParallelCoordinatesData,
  RunTrajectory,
  TrajectoryWorkUnitState,
} from 'app/service/dashboard_models';
import { cleanState } from 'app/testing/test';

import { compareWorkUnitIdsAsc, selectBestObservedTrial } from './study_best_trial';

const DEFAULT_AXES: ParallelAxis[] = [
  { parameterId: 'lr', scaleType: 'LOG', doubleRange: { minValue: 0.0001, maxValue: 0.1 } },
  {
    parameterId: 'optimizer',
    scaleType: 'SCALE_TYPE_UNSPECIFIED',
    categoricalValues: ['', 'adam', 'sgd'],
  },
  { parameterId: 'dropout', scaleType: 'LINEAR', doubleRange: { minValue: 0, maxValue: 0.5 } },
];

function makeTrajectory(overrides: Partial<RunTrajectory> & { wid: string }): RunTrajectory {
  return {
    state: 'COMPLETED',
    numericValues: {},
    categoricalValues: {},
    ...overrides,
  };
}

function makeData(overrides: Partial<ParallelCoordinatesData> = {}): ParallelCoordinatesData {
  return {
    axes: DEFAULT_AXES.map((axis) => ({ ...axis })),
    objective: { metricId: 'val_loss', goal: 'MINIMIZE', minValue: 0, maxValue: 1 },
    trajectories: [],
    ...overrides,
  };
}

describe('study_best_trial', () => {
  const state: { baselineData: ParallelCoordinatesData } = cleanState(
    () => ({
      baselineData: makeData({
        trajectories: [
          makeTrajectory({
            wid: '10',
            trialId: 'trial-10',
            objectiveValue: 0.42,
            numericValues: { lr: 0.01, dropout: 0.2 },
            categoricalValues: { optimizer: 'sgd' },
          }),
          makeTrajectory({
            wid: '2',
            trialId: 'trial-2',
            objectiveValue: 0.15,
            numericValues: { lr: 0.001, dropout: 0.1 },
            categoricalValues: { optimizer: 'adam' },
          }),
          makeTrajectory({
            wid: '3',
            objectiveValue: 0.85,
            numericValues: { lr: 0.05, dropout: 0.4 },
            categoricalValues: { optimizer: 'sgd' },
          }),
        ],
      }),
    }),
    beforeEach,
  );

  describe('compareWorkUnitIdsAsc', () => {
    it('compares unsigned decimal IDs numerically including >53-bit integers', () => {
      expect(compareWorkUnitIdsAsc('2', '10')).toBe(-1);
      expect(compareWorkUnitIdsAsc('10', '2')).toBe(1);
      expect(compareWorkUnitIdsAsc('42', '42')).toBe(0);
      expect(compareWorkUnitIdsAsc('9007199254740992', '9007199254740993')).toBe(-1);
      expect(compareWorkUnitIdsAsc('9007199254740993', '9007199254740992')).toBe(1);
      expect(compareWorkUnitIdsAsc('18446744073709551615', '18446744073709551616')).toBe(-1);
    });

    it('breaks leading-zero BigInt equality deterministically by UTF-16 order', () => {
      expect(compareWorkUnitIdsAsc('01', '1')).toBe(-1);
      expect(compareWorkUnitIdsAsc('1', '01')).toBe(1);
    });

    it('falls back to lexicographical string order when either wid is not unsigned decimal', () => {
      expect(compareWorkUnitIdsAsc('trial-a', 'trial-b')).toBe(-1);
      expect(compareWorkUnitIdsAsc('trial-b', 'trial-a')).toBe(1);
      expect(compareWorkUnitIdsAsc('-1', '2')).toBe(-1);
      expect(compareWorkUnitIdsAsc('10', 'abc')).toBe(-1);
      expect(compareWorkUnitIdsAsc('abc', '10')).toBe(1);
      expect(compareWorkUnitIdsAsc(' 2', '10')).toBe(-1);
    });
  });

  describe('goal validation and empty measurements', () => {
    it('returns unsupported-goal when objective is missing or goal is unspecified/unknown', () => {
      const noObjective = makeData({
        objective: undefined,
        trajectories: [makeTrajectory({ wid: '1', objectiveValue: 0.5 })],
      });
      expect(selectBestObservedTrial(noObjective)).toEqual({
        status: 'unsupported-goal',
        goal: undefined,
      });

      const unspecified = makeData({
        objective: { metricId: 'loss', goal: 'GOAL_TYPE_UNSPECIFIED', minValue: 0, maxValue: 1 },
        trajectories: [makeTrajectory({ wid: '1', objectiveValue: 0.5 })],
      });
      expect(selectBestObservedTrial(unspecified)).toEqual({
        status: 'unsupported-goal',
        goal: 'GOAL_TYPE_UNSPECIFIED',
      });

      const unknownGoal = makeData({
        objective: {
          metricId: 'loss',
          goal: 'TARGET' as unknown as ObjectiveGoalType,
          minValue: 0,
          maxValue: 1,
        },
        trajectories: [makeTrajectory({ wid: '1', objectiveValue: 0.5 })],
      });
      expect(selectBestObservedTrial(unknownGoal)).toEqual({
        status: 'unsupported-goal',
        goal: 'TARGET',
      });
    });

    it('returns no-measurements when trajectories are empty or all lack finite objectiveValue', () => {
      expect(selectBestObservedTrial(makeData({ trajectories: [] }))).toEqual({
        status: 'no-measurements',
      });

      const onlyInvalid = makeData({
        trajectories: [
          makeTrajectory({ wid: '1' }),
          makeTrajectory({ wid: '2', objectiveValue: Number.NaN }),
          makeTrajectory({ wid: '3', objectiveValue: Number.POSITIVE_INFINITY }),
          makeTrajectory({ wid: '4', objectiveValue: Number.NEGATIVE_INFINITY }),
          makeTrajectory({ wid: '5', objectiveValue: null as unknown as number }),
        ],
      });
      expect(selectBestObservedTrial(onlyInvalid)).toEqual({
        status: 'no-measurements',
      });
    });
  });

  describe('goal-directed extremum selection', () => {
    it('selects the minimum finite objective for MINIMIZE without mutating input', () => {
      const originalOrder = state.baselineData.trajectories.map((t) => t.wid);
      const result = selectBestObservedTrial(state.baselineData);

      expect(result).toEqual({
        status: 'ok',
        trial: {
          wid: '2',
          trialId: 'trial-2',
          objectiveValue: 0.15,
          metricId: 'val_loss',
          goal: 'MINIMIZE',
          tiedCount: 1,
          state: 'COMPLETED',
          isNonCompleted: false,
          parameters: [
            { name: 'lr', value: 0.001 },
            { name: 'optimizer', value: 'adam' },
            { name: 'dropout', value: 0.1 },
          ],
        },
      });
      expect(state.baselineData.trajectories.map((t) => t.wid)).toEqual(originalOrder);
    });

    it('selects the maximum finite objective for MAXIMIZE and omits absent trialId', () => {
      const maxData = makeData({
        objective: { metricId: 'accuracy', goal: 'MAXIMIZE', minValue: 0, maxValue: 1 },
        trajectories: state.baselineData.trajectories,
      });
      const result = selectBestObservedTrial(maxData);

      expect(result.status).toBe('ok');
      if (result.status !== 'ok') return;
      expect(result.trial.wid).toBe('3');
      expect('trialId' in result.trial).toBe(false);
      expect(result.trial.objectiveValue).toBe(0.85);
      expect(result.trial.metricId).toBe('accuracy');
      expect(result.trial.goal).toBe('MAXIMIZE');
      expect(result.trial.tiedCount).toBe(1);
    });

    it('preserves genuine 0 and negative values while ignoring undefined and non-finite values', () => {
      const minZeroWins = makeData({
        trajectories: [
          makeTrajectory({ wid: '1', objectiveValue: undefined }),
          makeTrajectory({ wid: '2', objectiveValue: Number.NaN }),
          makeTrajectory({ wid: '3', objectiveValue: Number.NEGATIVE_INFINITY }),
          makeTrajectory({ wid: '4', objectiveValue: 0.25 }),
          makeTrajectory({ wid: '5', objectiveValue: 0 }),
        ],
      });
      const minResult = selectBestObservedTrial(minZeroWins);
      expect(minResult.status).toBe('ok');
      if (minResult.status === 'ok') {
        expect(minResult.trial.wid).toBe('5');
        expect(minResult.trial.objectiveValue).toBe(0);
      }

      const maxZeroWinsOverNegatives = makeData({
        objective: { metricId: 'reward', goal: 'MAXIMIZE', minValue: -10, maxValue: 0 },
        trajectories: [
          makeTrajectory({ wid: '1', objectiveValue: Number.POSITIVE_INFINITY }),
          makeTrajectory({ wid: '2', objectiveValue: -5.5 }),
          makeTrajectory({ wid: '3', objectiveValue: 0 }),
          makeTrajectory({ wid: '4', objectiveValue: -0.01 }),
        ],
      });
      const maxZeroResult = selectBestObservedTrial(maxZeroWinsOverNegatives);
      expect(maxZeroResult.status).toBe('ok');
      if (maxZeroResult.status === 'ok') {
        expect(maxZeroResult.trial.wid).toBe('3');
        expect(maxZeroResult.trial.objectiveValue).toBe(0);
      }

      const maxZeroLosesToPositive = makeData({
        objective: { metricId: 'reward', goal: 'MAXIMIZE', minValue: -1, maxValue: 2 },
        trajectories: [
          makeTrajectory({ wid: '1', objectiveValue: 0 }),
          makeTrajectory({ wid: '2', objectiveValue: 1.25 }),
        ],
      });
      const maxPosResult = selectBestObservedTrial(maxZeroLosesToPositive);
      expect(maxPosResult.status).toBe('ok');
      if (maxPosResult.status === 'ok') {
        expect(maxPosResult.trial.wid).toBe('2');
        expect(maxPosResult.trial.objectiveValue).toBe(1.25);
      }

      const minNegativeWins = makeData({
        trajectories: [
          makeTrajectory({ wid: '1', objectiveValue: 0 }),
          makeTrajectory({ wid: '2', objectiveValue: -3.5 }),
          makeTrajectory({ wid: '3', objectiveValue: -1.2 }),
        ],
      });
      const minNegResult = selectBestObservedTrial(minNegativeWins);
      expect(minNegResult.status).toBe('ok');
      if (minNegResult.status === 'ok') {
        expect(minNegResult.trial.wid).toBe('2');
        expect(minNegResult.trial.objectiveValue).toBe(-3.5);
      }
    });
  });

  describe('lossless tie-breaking and identity', () => {
    it('breaks exact ties by lowest BigInt wid for >53-bit IDs and tracks tiedCount accurately', () => {
      const tiedData = makeData({
        trajectories: [
          makeTrajectory({ wid: '9007199254740999', objectiveValue: 0.5 }),
          makeTrajectory({ wid: '9007199254740998', objectiveValue: 0.5 }),
          makeTrajectory({ wid: '9007199254740993', trialId: 't-high', objectiveValue: 0.1 }),
          makeTrajectory({ wid: '9007199254740995', objectiveValue: 0.1 }),
          makeTrajectory({ wid: '9007199254740992', trialId: 't-low', objectiveValue: 0.1 }),
        ],
      });
      const result = selectBestObservedTrial(tiedData);

      expect(result.status).toBe('ok');
      if (result.status !== 'ok') return;
      expect(result.trial.wid).toBe('9007199254740992');
      expect(result.trial.trialId).toBe('t-low');
      expect(result.trial.objectiveValue).toBe(0.1);
      expect(result.trial.tiedCount).toBe(3);
    });

    it('breaks ties with lexicographical fallback for non-decimal wids', () => {
      const nonDecimal = makeData({
        objective: { metricId: 'score', goal: 'MAXIMIZE', minValue: 0, maxValue: 1 },
        trajectories: [
          makeTrajectory({ wid: 'run-b', objectiveValue: 0.9 }),
          makeTrajectory({ wid: 'run-a', objectiveValue: 0.9 }),
        ],
      });
      const result = selectBestObservedTrial(nonDecimal);

      expect(result.status).toBe('ok');
      if (result.status !== 'ok') return;
      expect(result.trial.wid).toBe('run-a');
      expect(result.trial.tiedCount).toBe(2);
    });

    it('preserves strict raw wid identity across duplicate parameter sets and rounded-near objectives', () => {
      const sharedNumeric = { lr: 0.001, dropout: 0 };
      const sharedCategorical = { optimizer: '' };
      const nearValues = makeData({
        trajectories: [
          makeTrajectory({
            wid: '100',
            objectiveValue: 0.10000002,
            numericValues: sharedNumeric,
            categoricalValues: sharedCategorical,
          }),
          makeTrajectory({
            wid: '200',
            objectiveValue: 0.10000001,
            numericValues: sharedNumeric,
            categoricalValues: sharedCategorical,
          }),
        ],
      });
      const result = selectBestObservedTrial(nearValues);

      expect(result.status).toBe('ok');
      if (result.status !== 'ok') return;
      expect(result.trial.wid).toBe('200');
      expect(result.trial.objectiveValue).toBe(0.10000001);
      expect(result.trial.tiedCount).toBe(1);
      expect(result.trial.parameters).toEqual([
        { name: 'lr', value: 0.001 },
        { name: 'optimizer', value: '' },
        { name: 'dropout', value: 0 },
      ]);
    });
  });

  describe('non-completed state flagging and ordered parameter summary', () => {
    it.each<TrajectoryWorkUnitState>(['RUNNING', 'STOPPED', 'FAILED', 'INITIALIZING'])(
      'flags isNonCompleted=true and preserves state when winner is %s',
      (winnerState) => {
        const data = makeData({
          trajectories: [
            makeTrajectory({ wid: '1', state: 'COMPLETED', objectiveValue: 0.5 }),
            makeTrajectory({ wid: '2', state: winnerState, objectiveValue: 0.1 }),
          ],
        });
        const result = selectBestObservedTrial(data);

        expect(result.status).toBe('ok');
        if (result.status !== 'ok') return;
        expect(result.trial.wid).toBe('2');
        expect(result.trial.state).toBe(winnerState);
        expect(result.trial.isNonCompleted).toBe(true);
      },
    );

    it('builds parameters in data.axes order preserving 0 and "" while omitting absent/non-finite entries', () => {
      const axes: ParallelAxis[] = [
        {
          parameterId: 'optimizer',
          scaleType: 'SCALE_TYPE_UNSPECIFIED',
          categoricalValues: ['', 'adam'],
        },
        {
          parameterId: 'absent_num',
          scaleType: 'LINEAR',
          doubleRange: { minValue: 0, maxValue: 1 },
        },
        { parameterId: 'dropout', scaleType: 'LINEAR', doubleRange: { minValue: 0, maxValue: 1 } },
        {
          parameterId: 'absent_cat',
          scaleType: 'SCALE_TYPE_UNSPECIFIED',
          categoricalValues: ['a', 'b'],
        },
        { parameterId: 'nan_num', scaleType: 'LINEAR', doubleRange: { minValue: 0, maxValue: 1 } },
        { parameterId: 'toString', scaleType: 'LINEAR', doubleRange: { minValue: 0, maxValue: 1 } },
      ];
      const data = makeData({
        axes,
        trajectories: [
          makeTrajectory({
            wid: '7',
            trialId: '',
            objectiveValue: 0.2,
            numericValues: { dropout: 0, nan_num: Number.NaN, extra_unlisted: 99 },
            categoricalValues: { optimizer: '' },
          }),
        ],
      });
      const result = selectBestObservedTrial(data);

      expect(result.status).toBe('ok');
      if (result.status !== 'ok') return;
      expect('trialId' in result.trial).toBe(false);
      expect(result.trial.parameters).toEqual([
        { name: 'optimizer', value: '' },
        { name: 'dropout', value: 0 },
      ]);
    });
  });
});
