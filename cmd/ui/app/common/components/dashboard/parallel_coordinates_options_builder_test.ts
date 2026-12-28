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

import { ParallelCoordinatesData } from 'app/service/dashboard_models';

import { VIRIDIS_COLOR_STOPS as THEME_VIRIDIS_COLOR_STOPS } from './echarts_theme';
import { ParallelDataItem } from './parallel_coordinates_interaction';
import {
  buildParallelAxisId,
  buildParallelCoordinatesOption,
  reverseLogForward,
  reverseLogInverse,
  VIRIDIS_COLOR_STOPS,
} from './parallel_coordinates_options_builder';

describe('parallel_coordinates_options_builder', () => {
  it('computes reverseLogForward and reverseLogInverse accurately with clamping', () => {
    const min = 0.1;
    const max = 1.0;
    expect(reverseLogForward(min, min, max)).toBeCloseTo(0, 6);
    expect(reverseLogForward(max, min, max)).toBeCloseTo(Math.log10(max / min), 6);

    const mid = 0.8;
    const u = reverseLogForward(mid, min, max);
    expect(reverseLogInverse(u, min, max)).toBeCloseTo(mid, 6);

    // Out-of-range x where min + max - x <= 0 clamps safely to max without NaN/Infinity
    const clamped = reverseLogForward(1.5, min, max);
    expect(Number.isFinite(clamped)).toBe(true);
    expect(clamped).toBeCloseTo(Math.log10(max / min), 6);

    // Degenerate bounds return safe finite values
    expect(reverseLogForward(0.5, 1, 1)).toBe(0);
    expect(reverseLogInverse(0.5, 1, 1)).toBe(1);
  });

  it('builds LINEAR, LOG, REVERSE_LOG, categorical, discrete, and rightmost objective axes', () => {
    const data: ParallelCoordinatesData = {
      axes: [
        { parameterId: 'alpha', scaleType: 'LINEAR', doubleRange: { minValue: 0, maxValue: 1 } },
        { parameterId: 'lr', scaleType: 'LOG', doubleRange: { minValue: 0.001, maxValue: 0.1 } },
        {
          parameterId: 'momentum',
          scaleType: 'REVERSE_LOG',
          doubleRange: { minValue: 0.5, maxValue: 0.99 },
        },
        {
          parameterId: 'opt',
          scaleType: 'SCALE_TYPE_UNSPECIFIED',
          categoricalValues: ['', 'adam'],
        },
        { parameterId: 'batch', scaleType: 'LINEAR', discreteValues: [16, 32, 64] },
        {
          parameterId: 'const_p',
          scaleType: 'REVERSE_LOG',
          integerRange: { minValue: '4', maxValue: '4' },
        },
      ],
      objective: { metricId: 'accuracy', goal: 'MAXIMIZE', minValue: 0.6, maxValue: 0.95 },
      trajectories: [
        {
          wid: '1',
          state: 'COMPLETED',
          numericValues: { alpha: 0.5, lr: 0.01, momentum: 0.9, batch: 32, const_p: 4 },
          categoricalValues: { opt: '' },
          objectiveValue: 0.9,
        },
      ],
    };

    const opt = buildParallelCoordinatesOption(data);
    const axes = opt.parallelAxis as Array<Record<string, unknown>>;
    expect(axes).toHaveLength(7);
    expect(axes[0]).toMatchObject({ dim: 0, name: 'alpha', type: 'value', min: 0, max: 1 });
    expect(axes[1]).toMatchObject({ dim: 1, name: 'lr (log)', type: 'log', logBase: 10 });
    expect(axes[2]).toMatchObject({
      dim: 2,
      name: 'momentum (reverse-log)',
      type: 'value',
      min: 0,
    });
    expect(axes[3]).toMatchObject({ dim: 3, name: 'opt', type: 'category', data: ['', 'adam'] });
    expect(axes[4]).toMatchObject({ dim: 4, name: 'batch', type: 'value', min: 16, max: 64 });
    // Constant domain falls back to padded linear range without NaN
    expect(axes[5].type).toBe('value');
    expect((axes[5].min as number) < (axes[5].max as number)).toBe(true);
    // Objective axis is rightmost
    expect(axes[6]).toMatchObject({ dim: 6, name: 'accuracy\n(Goal: Maximize)', type: 'value' });

    const vm = opt.visualMap as Record<string, unknown>;
    expect(vm.dimension).toBe(6);
    expect(VIRIDIS_COLOR_STOPS).toBe(THEME_VIRIDIS_COLOR_STOPS);
    expect((vm.inRange as { color: string[] }).color).toEqual([...VIRIDIS_COLOR_STOPS]);

    // Verify reverse-log tick formatter maps transformed coordinates back to original parameter values
    const reverseLogLabel = axes[2].axisLabel as { formatter: (u: number) => string };
    expect(reverseLogLabel.formatter(0)).toBe('0.5');
    expect(reverseLogLabel.formatter(reverseLogForward(0.99, 0.5, 0.99))).toBe('0.99');
  });

  it('reverses Viridis gradient for MINIMIZE and handles constant objective bounds', () => {
    const data: ParallelCoordinatesData = {
      axes: [
        { parameterId: 'lr', scaleType: 'LINEAR', doubleRange: { minValue: 0.01, maxValue: 0.1 } },
      ],
      objective: { metricId: 'loss', goal: 'MINIMIZE', minValue: 0.25, maxValue: 0.25 },
      trajectories: [
        {
          wid: '1',
          state: 'COMPLETED',
          numericValues: { lr: 0.05 },
          categoricalValues: {},
          objectiveValue: 0.25,
        },
      ],
    };

    const opt = buildParallelCoordinatesOption(data);
    const vm = opt.visualMap as Record<string, unknown>;
    expect((vm.min as number) < (vm.max as number)).toBe(true);
    expect((vm.inRange as { color: string[] }).color).toEqual([...VIRIDIS_COLOR_STOPS].reverse());
  });

  it('handles unmeasured / BigQuery trajectories without visualMap and separates mixed series', () => {
    const data: ParallelCoordinatesData = {
      axes: [
        { parameterId: 'lr', scaleType: 'LINEAR', doubleRange: { minValue: 0.01, maxValue: 0.1 } },
      ],
      objective: { metricId: 'loss', goal: 'MINIMIZE', minValue: 0, maxValue: 1 },
      trajectories: [
        { wid: '1', state: 'RUNNING', numericValues: { lr: 0.05 }, categoricalValues: {} },
      ],
    };

    const unmeasuredOnly = buildParallelCoordinatesOption(data);
    expect(unmeasuredOnly.visualMap).toBeUndefined();
    const seriesOnly = unmeasuredOnly.series as Array<{ data: ParallelDataItem[] }>;
    expect(seriesOnly).toHaveLength(2);
    expect(seriesOnly[0].data).toEqual([]);
    expect(seriesOnly[1].data).toEqual([{ name: '1', value: [0.05, null] }]);
  });

  it('handles absent objective with axes present and missing trajectory values', () => {
    const data: ParallelCoordinatesData = {
      axes: [
        { parameterId: 'alpha', scaleType: 'LINEAR', doubleRange: { minValue: 0, maxValue: 1 } },
        { parameterId: 'opt', scaleType: 'SCALE_TYPE_UNSPECIFIED', categoricalValues: ['adam'] },
      ],
      trajectories: [{ wid: '1', state: 'RUNNING', numericValues: {}, categoricalValues: {} }],
    };

    const opt = buildParallelCoordinatesOption(data);
    expect((opt.title as { text?: string }).text).toBe('Study Parameters');
    expect(opt.visualMap).toBeUndefined();
    const series = opt.series as Array<{ name: string; data: ParallelDataItem[] }>;
    expect(series).toHaveLength(1);
    expect(series[0].name).toBe('Trials');
    expect(series[0].data).toEqual([{ name: '1', value: [null, null] }]);
  });

  it('renders solid Trials series when no objective is defined', () => {
    const data: ParallelCoordinatesData = {
      axes: [
        { parameterId: 'lr', scaleType: 'LINEAR', doubleRange: { minValue: 0.01, maxValue: 0.1 } },
      ],
      trajectories: [
        { wid: '1', state: 'COMPLETED', numericValues: { lr: 0.05 }, categoricalValues: {} },
      ],
    };

    const opt = buildParallelCoordinatesOption(data);
    expect(opt.visualMap).toBeUndefined();
    const series = opt.series as Array<{ name: string; data: ParallelDataItem[] }>;
    expect(series).toHaveLength(1);
    expect(series[0].name).toBe('Trials');
    expect(series[0].data).toEqual([{ name: '1', value: [0.05] }]);
  });

  it('handles unsorted discrete values, inverted bounds, and non-finite numeric values safely', () => {
    const data: ParallelCoordinatesData = {
      axes: [
        { parameterId: 'batch', scaleType: 'LINEAR', discreteValues: [64, 16, 32] },
        {
          parameterId: 'inverted',
          scaleType: 'LINEAR',
          doubleRange: { minValue: 10, maxValue: 2 },
        },
        {
          parameterId: 'momentum',
          scaleType: 'REVERSE_LOG',
          doubleRange: { minValue: 0.5, maxValue: 0.99 },
        },
      ],
      objective: { metricId: 'loss', goal: 'MINIMIZE', minValue: 1, maxValue: 0 },
      trajectories: [
        {
          wid: '1',
          state: 'COMPLETED',
          numericValues: {
            batch: 32,
            inverted: Number.NaN,
            momentum: Number.POSITIVE_INFINITY,
          },
          categoricalValues: {},
          objectiveValue: Number.NaN,
        },
      ],
    };

    const opt = buildParallelCoordinatesOption(data);
    const axes = opt.parallelAxis as Array<Record<string, unknown>>;
    expect(axes[0]).toMatchObject({ dim: 0, name: 'batch', min: 16, max: 64 });
    expect(axes[1]).toMatchObject({ dim: 1, name: 'inverted', min: 2, max: 10 });
    expect(opt.visualMap).toBeUndefined();
    const series = opt.series as Array<{ data: ParallelDataItem[] }>;
    expect(series).toHaveLength(2);
    expect(series[0].data).toEqual([]);
    expect(series[1].data).toEqual([{ name: '1', value: [32, null, null, null] }]);
  });

  it('safely handles nullish trajectory value maps and null JSON fields without throwing', () => {
    const data = {
      axes: [
        {
          parameterId: 'alpha',
          scaleType: 'LINEAR',
          doubleRange: { minValue: 0, maxValue: 1 },
          categoricalValues: null,
        },
        { parameterId: 'opt', scaleType: 'SCALE_TYPE_UNSPECIFIED', categoricalValues: ['adam'] },
      ],
      objective: { metricId: 'loss', goal: 'MINIMIZE', minValue: 0, maxValue: 1 },
      trajectories: [
        {
          wid: '1',
          state: 'RUNNING',
          numericValues: null,
          categoricalValues: undefined,
          objectiveValue: null,
        },
      ],
    } as unknown as ParallelCoordinatesData;

    const opt = buildParallelCoordinatesOption(data);
    expect(opt.visualMap).toBeUndefined();
    const series = opt.series as Array<{ data: ParallelDataItem[] }>;
    expect(series).toHaveLength(2);
    expect(series[0].data).toEqual([]);
    expect(series[1].data).toEqual([{ name: '1', value: [null, null, null] }]);
  });

  it('returns empty chart option via getEmptyChartOption when data is missing or empty', () => {
    const missingOpt = buildParallelCoordinatesOption(undefined);
    expect((missingOpt.title as { text?: string }).text).toBe('No study parameters available');
    expect(missingOpt.series).toEqual([]);

    const emptyOpt = buildParallelCoordinatesOption({ axes: [], trajectories: [] });
    expect((emptyOpt.title as { text?: string }).text).toBe('No study parameters available');
    expect(emptyOpt.series).toEqual([]);
  });

  it('assigns deterministic axis IDs and dims filtered-out curves while preserving Viridis gradient', () => {
    const data: ParallelCoordinatesData = {
      axes: [{ parameterId: 'lr', scaleType: 'LINEAR', doubleRange: { minValue: 0, maxValue: 1 } }],
      objective: { metricId: 'loss', goal: 'MINIMIZE', minValue: 0.1, maxValue: 0.9 },
      trajectories: [
        {
          wid: '1',
          state: 'COMPLETED',
          numericValues: { lr: 0.2 },
          categoricalValues: {},
          objectiveValue: 0.2,
        },
        {
          wid: '2',
          state: 'COMPLETED',
          numericValues: { lr: 0.8 },
          categoricalValues: {},
          objectiveValue: 0.8,
        },
        { wid: '3', state: 'RUNNING', numericValues: { lr: 0.3 }, categoricalValues: {} },
      ],
    };

    const opt = buildParallelCoordinatesOption(data, undefined, {
      matchedWids: new Set(['1', '3']),
    });
    const axes = opt.parallelAxis as Array<{ id?: string }>;
    expect(axes.map((a) => a.id)).toEqual([buildParallelAxisId(0), buildParallelAxisId(1)]);

    const series = opt.series as Array<{
      name: string;
      silent?: boolean;
      lineStyle?: unknown;
      data: ParallelDataItem[];
    }>;
    expect(series.map((s) => s.name)).toEqual([
      'Measured trials',
      'Unmeasured trials',
      'Filtered-out trials',
    ]);
    expect(series[0].data).toEqual([{ name: '1', value: [0.2, 0.2] }]);
    expect(series[1].data).toEqual([{ name: '3', value: [0.3, null] }]);
    expect(series[2]).toMatchObject({
      silent: true,
      lineStyle: { opacity: 0.12, color: '#dadce0' },
      data: [{ name: '2', value: [0.8, 0.8] }],
    });
    expect((opt.visualMap as { seriesIndex?: number[] }).seriesIndex).toEqual([0]);

    const none = buildParallelCoordinatesOption(data, undefined, { matchedWids: new Set() });
    const noneSeries = none.series as Array<{ name: string; data: ParallelDataItem[] }>;
    expect(noneSeries[0].data).toEqual([]);
    expect(noneSeries[1].data).toHaveLength(3);
  });

  it('renders distinct silent best, hover, and pin overlay series and omits filtered-out overlays', () => {
    const data: ParallelCoordinatesData = {
      axes: [{ parameterId: 'lr', scaleType: 'LINEAR', doubleRange: { minValue: 0, maxValue: 1 } }],
      objective: { metricId: 'loss', goal: 'MINIMIZE', minValue: 0, maxValue: 1 },
      trajectories: [
        {
          wid: '9007199254740993',
          state: 'COMPLETED',
          numericValues: { lr: 0.1 },
          categoricalValues: {},
          objectiveValue: 0.1,
        },
        {
          wid: '9007199254740994',
          state: 'COMPLETED',
          numericValues: { lr: 0.5 },
          categoricalValues: {},
          objectiveValue: 0.5,
        },
      ],
    };
    const opt = buildParallelCoordinatesOption(data, undefined, {
      bestRunWid: '9007199254740993',
      hoveredWid: '9007199254740994',
      pinnedWid: '9007199254740993',
    });
    const byName = new Map(
      (
        opt.series as Array<{
          name: string;
          z: number;
          silent?: boolean;
          lineStyle: { width: number; color: string; shadowBlur?: number };
          data: ParallelDataItem[];
        }>
      ).map((s) => [s.name, s]),
    );
    expect(byName.get('Best trial')).toMatchObject({
      silent: true,
      z: 3,
      lineStyle: { width: 2.5, color: '#1e8e3e' },
      data: [{ name: '9007199254740993', value: [0.1, 0.1] }],
    });
    expect(byName.get('Hovered trial')).toMatchObject({
      silent: true,
      z: 4,
      lineStyle: { width: 3, color: '#1a73e8' },
      data: [{ name: '9007199254740994', value: [0.5, 0.5] }],
    });
    expect(byName.get('Pinned trial')).toMatchObject({
      silent: true,
      z: 5,
      lineStyle: { width: 4, color: '#174ea6', shadowBlur: 8 },
      data: [{ name: '9007199254740993', value: [0.1, 0.1] }],
    });
    const filtered = buildParallelCoordinatesOption(data, undefined, {
      matchedWids: new Set(['9007199254740994']),
      pinnedWid: '9007199254740993',
      bestRunWid: '9007199254740993',
    });
    const names = (filtered.series as Array<{ name: string }>).map((s) => s.name);
    expect(names).not.toContain('Pinned trial');
    expect(names).not.toContain('Best trial');
    const formatter = (opt.tooltip as { formatter: (p: unknown) => string }).formatter;
    expect(formatter({ componentType: 'series', name: '9007199254740993' })).toContain(
      'WID 9007199254740993',
    );
  });
});
