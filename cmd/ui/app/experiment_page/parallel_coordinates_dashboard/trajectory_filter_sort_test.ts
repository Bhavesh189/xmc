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

import { reverseLogForward } from 'app/common/components/dashboard/parallel_coordinates_options_builder';
import { ParallelCoordinatesData, RunTrajectory } from 'app/service/dashboard_models';

import {
  AxisBrush,
  buildRunKey,
  clampPageIndex,
  compareWidAsc,
  defaultSortDir,
  extractWidForXid,
  filterRuns,
  formatBrushSummary,
  paginateRuns,
  parseParallelAxisDim,
  resolveAxisBrush,
  sortByObjective,
  StudyTrajectoryState,
} from './trajectory_filter_sort';

const SAMPLE_DATA: ParallelCoordinatesData = {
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
      categoricalValues: ['', 'adam', 'sgd'],
    },
    { parameterId: 'batch', scaleType: 'LINEAR', discreteValues: [16, 32, 64] },
    {
      parameterId: 'const_p',
      scaleType: 'REVERSE_LOG',
      integerRange: { minValue: '4', maxValue: '4' },
    },
  ],
  objective: { metricId: 'loss', goal: 'MINIMIZE', minValue: 0, maxValue: 1 },
  trajectories: [
    {
      wid: '1',
      state: 'COMPLETED',
      numericValues: { alpha: 0, lr: 0.005, momentum: 0.9, batch: 16, const_p: 4 },
      categoricalValues: { opt: '' },
      objectiveValue: 0,
    },
    {
      wid: '2',
      state: 'COMPLETED',
      numericValues: { alpha: 0.5, lr: 0.05, momentum: 0.7, batch: 32, const_p: 4 },
      categoricalValues: { opt: 'adam' },
      objectiveValue: 0.4,
    },
    {
      wid: '3',
      state: 'RUNNING',
      numericValues: { alpha: 0.2, lr: 0.01, momentum: 0.95, batch: 64, const_p: 4 },
      categoricalValues: { opt: 'sgd' },
    },
    { wid: '4', state: 'INITIALIZING', numericValues: {}, categoricalValues: {} },
  ],
};

describe('trajectory_filter_sort', () => {
  it('parses parallel axis dimensions from deterministic IDs and axisIndex fallbacks', () => {
    expect(parseParallelAxisDim('parallel-axis-0')).toBe(0);
    expect(parseParallelAxisDim('parallel-axis-12')).toBe(12);
    expect(parseParallelAxisDim('other', 3)).toBe(3);
    expect(parseParallelAxisDim('other', -1)).toBeNull();
    expect(parseParallelAxisDim(undefined, 1.5)).toBeNull();
  });

  it('returns all trajectories when no brushes are active', () => {
    const res = filterRuns(SAMPLE_DATA.trajectories, new Map(), SAMPLE_DATA);
    expect(res).toEqual(SAMPLE_DATA.trajectories);
    expect(res).not.toBe(SAMPLE_DATA.trajectories);
  });

  it('filters across LINEAR, LOG, DiscreteValues, constant-domain, and objective axes preserving 0 and excluding absent values', () => {
    const brushes = new Map<number, AxisBrush>();
    brushes.set(0, resolveAxisBrush(0, [0, 0.3], SAMPLE_DATA)!);
    brushes.set(1, resolveAxisBrush(1, [0.001, 0.02], SAMPLE_DATA)!);
    brushes.set(4, resolveAxisBrush(4, [16, 32], SAMPLE_DATA)!);
    brushes.set(5, resolveAxisBrush(5, [3.5, 4.5], SAMPLE_DATA)!);
    brushes.set(6, resolveAxisBrush(6, [0, 0.2], SAMPLE_DATA)!);

    expect(filterRuns(SAMPLE_DATA.trajectories, brushes, SAMPLE_DATA).map((t) => t.wid)).toEqual([
      '1',
    ]);
    expect(formatBrushSummary(brushes.get(0)!)).toBe('alpha: 0–0.3');
    expect(formatBrushSummary(brushes.get(6)!)).toBe('loss: 0–0.2');
  });

  it('inverse-maps REVERSE_LOG brush intervals back to raw parameter values', () => {
    const uLo = reverseLogForward(0.85, 0.5, 0.99);
    const uHi = reverseLogForward(0.95, 0.5, 0.99);
    const brush = resolveAxisBrush(2, [uHi, uLo], SAMPLE_DATA)!;
    expect(brush.range![0]).toBeCloseTo(0.85, 6);
    expect(brush.range![1]).toBeCloseTo(0.95, 6);
    expect(
      filterRuns(SAMPLE_DATA.trajectories, new Map([[2, brush]]), SAMPLE_DATA).map((t) => t.wid),
    ).toEqual(['1', '3']);
  });

  it('maps categorical ordinal index ranges preserving "" and handles empty/invalid brushes', () => {
    const emptyOnly = resolveAxisBrush(3, [0, 0], SAMPLE_DATA)!;
    expect(emptyOnly.categories).toEqual(['']);
    expect(formatBrushSummary(emptyOnly)).toBe('opt: ""');
    expect(
      filterRuns(SAMPLE_DATA.trajectories, new Map([[3, emptyOnly]]), SAMPLE_DATA).map(
        (t) => t.wid,
      ),
    ).toEqual(['1']);

    const betweenTicks = resolveAxisBrush(3, [0.2, 0.8], SAMPLE_DATA)!;
    expect(formatBrushSummary(betweenTicks)).toBe('opt: none');
    expect(filterRuns(SAMPLE_DATA.trajectories, new Map([[3, betweenTicks]]), SAMPLE_DATA)).toEqual(
      [],
    );
    expect(resolveAxisBrush(99, [0, 1], SAMPLE_DATA)).toBeNull();
    expect(resolveAxisBrush(0, [Number.NaN, 1], SAMPLE_DATA)).toBeNull();
  });

  it('sorts goal-best first, places unmeasured last in both directions, and breaks ties with lossless BigInt wid comparison', () => {
    expect(defaultSortDir('MINIMIZE')).toBe('asc');
    expect(defaultSortDir('MAXIMIZE')).toBe('desc');
    expect(defaultSortDir('GOAL_TYPE_UNSPECIFIED')).toBe('desc');
    expect(compareWidAsc('9007199254740993', '9007199254740992')).toBe(1);
    expect(compareWidAsc('2', '10')).toBe(-1);

    const input: readonly RunTrajectory[] = [
      { wid: '10', state: 'RUNNING', numericValues: {}, categoricalValues: {} },
      {
        wid: '9007199254740993',
        state: 'COMPLETED',
        numericValues: {},
        categoricalValues: {},
        objectiveValue: 0.5,
      },
      {
        wid: '9007199254740992',
        state: 'COMPLETED',
        numericValues: {},
        categoricalValues: {},
        objectiveValue: 0.5,
      },
      { wid: '2', state: 'RUNNING', numericValues: {}, categoricalValues: {} },
      {
        wid: '1',
        state: 'COMPLETED',
        numericValues: {},
        categoricalValues: {},
        objectiveValue: 0.1,
      },
    ];
    const snapshot = [...input];
    expect(sortByObjective(input, 'asc').map((t) => t.wid)).toEqual([
      '1',
      '9007199254740992',
      '9007199254740993',
      '2',
      '10',
    ]);
    expect(sortByObjective(input, 'desc').map((t) => t.wid)).toEqual([
      '9007199254740992',
      '9007199254740993',
      '1',
      '2',
      '10',
    ]);
    expect(input).toEqual(snapshot);
  });

  it('paginates with range labels, nav bounds, and filter-shrink clamping', () => {
    expect(clampPageIndex(5, 0, 10)).toBe(0);
    expect(clampPageIndex(-2, 25, 10)).toBe(0);

    const runs: RunTrajectory[] = Array.from({ length: 12 }, (_, i) => ({
      wid: String(i + 1),
      state: 'COMPLETED',
      numericValues: {},
      categoricalValues: {},
    }));
    const first = paginateRuns(runs, 0, 10);
    expect(first.rows).toHaveLength(10);
    expect(first.rangeLabel).toBe('1–10 of 12');
    expect(first.nav.map((b) => b.off)).toEqual([true, true, false, false]);

    const clamped = paginateRuns(runs, 5, 10);
    expect(clamped.pageIndex).toBe(1);
    expect(clamped.rows.map((r) => r.wid)).toEqual(['11', '12']);
    expect(clamped.rangeLabel).toBe('11–12 of 12');
    expect(clamped.nav.map((b) => b.off)).toEqual([false, false, true, true]);

    const empty = paginateRuns([], 2, 10);
    expect(empty.rangeLabel).toBe('0 of 0');
    expect(empty.nav.map((b) => b.off)).toEqual([true, true, true, true]);
  });

  it('tracks lossless xid:wid hover/pin state, selectRun, revealRun, and reconcileSelection', () => {
    const bigWid = '9007199254740993';
    expect(buildRunKey('42', bigWid)).toBe(`42:${bigWid}`);
    expect(extractWidForXid(`42:${bigWid}`, '42')).toBe(bigWid);
    expect(extractWidForXid(`42:${bigWid}`, '99')).toBeNull();
    expect(extractWidForXid(null, '42')).toBeNull();

    const trajectories: RunTrajectory[] = Array.from({ length: 12 }, (_, i) => ({
      wid: i === 11 ? bigWid : String(i + 1),
      state: 'COMPLETED',
      numericValues: { lr: i * 0.1 },
      categoricalValues: {},
      objectiveValue: (i + 1) * 0.1,
    }));
    const dataSig = signal<ParallelCoordinatesData | undefined>({
      axes: [{ parameterId: 'lr', scaleType: 'LINEAR', doubleRange: { minValue: 0, maxValue: 2 } }],
      objective: { metricId: 'loss', goal: 'MINIMIZE', minValue: 0, maxValue: 2 },
      trajectories,
    });
    const st = new StudyTrajectoryState(dataSig);

    st.setHover('42', bigWid);
    expect(st.hoveredRunKey()).toBe(`42:${bigWid}`);
    st.clearHover('42', '1');
    expect(st.hoveredRunKey()).toBe(`42:${bigWid}`);
    st.clearHover('42', bigWid);
    expect(st.hoveredRunKey()).toBeNull();

    st.togglePin('42', '1');
    expect(st.pinnedRunKey()).toBe('42:1');
    st.togglePin('42', '2');
    expect(st.pinnedRunKey()).toBe('42:2');
    st.togglePin('42', '2');
    expect(st.pinnedRunKey()).toBeNull();

    st.selectRun('42', bigWid);
    expect(st.pinnedRunKey()).toBe(`42:${bigWid}`);
    expect(st.pageIndex()).toBe(1);
    st.selectRun('42', bigWid);
    expect(st.pinnedRunKey()).toBe(`42:${bigWid}`);
    st.selectRun('42', 'unknown');
    expect(st.pinnedRunKey()).toBe(`42:${bigWid}`);

    st.onBrushEvent({ parallelAxisId: 'parallel-axis-0', intervals: [[0, 0.25]] });
    expect(st.filteredWidSet().has(bigWid)).toBe(false);
    expect(st.pinnedRunKey()).toBe(`42:${bigWid}`);
    st.selectRun('42', bigWid);
    expect(st.activeBrushes().size).toBe(1);

    st.revealRun('42', bigWid);
    expect(st.activeBrushes().size).toBe(0);
    expect(st.pinnedRunKey()).toBe(`42:${bigWid}`);
    expect(st.pageIndex()).toBe(1);

    st.reconcileSelection('42', undefined);
    expect(st.pinnedRunKey()).toBe(`42:${bigWid}`);
    st.reconcileSelection('42', dataSig());
    expect(st.pinnedRunKey()).toBe(`42:${bigWid}`);
    dataSig.set({ ...dataSig()!, trajectories: trajectories.slice(0, 5) });
    st.reconcileSelection('42', dataSig());
    expect(st.pinnedRunKey()).toBeNull();

    st.setHover('42', '1');
    st.togglePin('42', '1');
    st.reset();
    expect(st.hoveredRunKey()).toBeNull();
    expect(st.pinnedRunKey()).toBeNull();
  });
});
