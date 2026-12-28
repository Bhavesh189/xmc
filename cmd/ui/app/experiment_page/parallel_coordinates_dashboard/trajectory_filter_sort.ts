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

import { computed, Signal, signal } from '@angular/core';
import type * as echarts from 'echarts';

import {
  buildParallelAxisId,
  extractNumericDomain,
  formatCompactNumber,
  reverseLogInverse,
} from 'app/common/components/dashboard/parallel_coordinates_options_builder';
import {
  ObjectiveGoalType,
  ParallelCoordinatesData,
  RunTrajectory,
} from 'app/service/dashboard_models';

export type SortDirection = 'asc' | 'desc';
export interface AxisBrush {
  readonly dim: number;
  readonly axisId: string;
  readonly label: string;
  readonly rawInterval: readonly [number, number];
  readonly range?: readonly [number, number, number];
  readonly categories?: readonly string[];
}
const AXIS_ID_RE = /^parallel-axis-(\d+)$/;
const INT_WID_RE = /^-?\d+$/;
const hasOwn = (o: object | undefined, k: string) =>
  !!o && Object.prototype.hasOwnProperty.call(o, k);
const inRange = (v: unknown, [lo, hi, tol]: readonly [number, number, number]) =>
  typeof v === 'number' && Number.isFinite(v) && v >= lo - tol && v <= hi + tol;

export const parseParallelAxisDim = (id?: string, idx?: number): number | null => {
  const m = id?.match(AXIS_ID_RE);
  return m
    ? Number(m[1])
    : typeof idx === 'number' && Number.isInteger(idx) && idx >= 0
      ? idx
      : null;
};
export function resolveAxisBrush(
  dim: number,
  raw: readonly [number, number],
  data: ParallelCoordinatesData,
): AxisBrush | null {
  const [lo, hi] = [Math.min(...raw), Math.max(...raw)];
  if (!Number.isFinite(lo) || !Number.isFinite(hi)) return null;
  const axis = data.axes[dim];
  const label = dim === data.axes.length ? data.objective?.metricId : axis?.parameterId;
  if (label === undefined) return null;
  const base = { dim, axisId: buildParallelAxisId(dim), label, rawInterval: [lo, hi] as const };
  if (axis?.categoricalValues != null) {
    return { ...base, categories: axis.categoricalValues.filter((_, i) => i >= lo && i <= hi) };
  }
  return { ...base, range: resolveNumericRange(axis, lo, hi) };
}
function resolveNumericRange(
  axis: ParallelCoordinatesData['axes'][number] | undefined,
  lo: number,
  hi: number,
): readonly [number, number, number] {
  const d = axis ? extractNumericDomain(axis) : undefined;
  if (!d?.useReverseLog) return [lo, hi, 0];
  const [a, b] = [reverseLogInverse(lo, d.min, d.max), reverseLogInverse(hi, d.min, d.max)];
  const [min, max] = a <= b ? [a, b] : [b, a];
  return [min, max, Math.max(1, Math.abs(min), Math.abs(max)) * 1e-12];
}
export function filterRuns(
  runs: readonly RunTrajectory[],
  brushes: ReadonlyMap<number, AxisBrush>,
  data: ParallelCoordinatesData,
): RunTrajectory[] {
  if (!brushes.size) return [...runs];
  const active = [...brushes.values()];
  return runs.filter((t) => active.every((b) => matchesAxisBrush(t, b, data)));
}
function matchesAxisBrush(t: RunTrajectory, b: AxisBrush, data: ParallelCoordinatesData): boolean {
  if (b.dim === data.axes.length) return !!b.range && inRange(t.objectiveValue, b.range);
  const axis = data.axes[b.dim];
  if (!axis) return true;
  const k = axis.parameterId;
  if (b.categories) {
    return hasOwn(t.categoricalValues, k) && b.categories.includes(t.categoricalValues[k]);
  }
  return !!b.range && hasOwn(t.numericValues, k) && inRange(t.numericValues[k], b.range);
}
export const formatBrushSummary = (b: AxisBrush): string =>
  b.categories
    ? `${b.label}: ${b.categories.map((c) => (c === '' ? '""' : c)).join(', ') || 'none'}`
    : `${b.label}: ${formatCompactNumber(b.range![0])}–${formatCompactNumber(b.range![1])}`;
export const defaultSortDir = (goal?: ObjectiveGoalType): SortDirection =>
  goal === 'MINIMIZE' ? 'asc' : 'desc';
export function compareWidAsc(a: string, b: string): number {
  if (a === b) return 0;
  if (INT_WID_RE.test(a) && INT_WID_RE.test(b)) {
    const [ba, bb] = [BigInt(a), BigInt(b)];
    return ba < bb ? -1 : ba > bb ? 1 : 0;
  }
  return a < b ? -1 : 1;
}
export function sortByObjective(
  runs: readonly RunTrajectory[],
  dir: SortDirection,
): RunTrajectory[] {
  const sign = dir === 'asc' ? 1 : -1;
  return [...runs].sort((a, b) => {
    const aOk = typeof a.objectiveValue === 'number' && Number.isFinite(a.objectiveValue);
    const bOk = typeof b.objectiveValue === 'number' && Number.isFinite(b.objectiveValue);
    if (aOk !== bOk) return aOk ? -1 : 1;
    const diff = aOk && bOk ? (a.objectiveValue! - b.objectiveValue!) * sign : 0;
    return diff !== 0 ? diff : compareWidAsc(a.wid, b.wid);
  });
}
export const clampPageIndex = (idx: number, total: number, size: number): number =>
  total <= 0 || size <= 0
    ? 0
    : Math.min(Math.max(0, idx), Math.max(0, Math.ceil(total / size) - 1));
export function paginateRuns(items: readonly RunTrajectory[], rawPage: number, size: number) {
  const total = items.length;
  const pageIndex = clampPageIndex(rawPage, total, size);
  const last = Math.max(0, Math.ceil(total / size) - 1);
  const start = pageIndex * size;
  const [atStart, atEnd] = [pageIndex <= 0, pageIndex >= last];
  const nav = (
    [
      ['first-page-btn', 'First page', 'first_page', atStart, 0],
      ['prev-page-btn', 'Previous page', 'chevron_left', atStart, pageIndex - 1],
      ['next-page-btn', 'Next page', 'chevron_right', atEnd, pageIndex + 1],
      ['last-page-btn', 'Last page', 'last_page', atEnd, last],
    ] as const
  ).map(([id, label, icon, off, p]) => ({ id, label, icon, off, p }));
  return {
    pageIndex,
    rows: items.slice(start, start + size),
    rangeLabel: total ? `${start + 1}–${Math.min(total, start + size)} of ${total}` : '0 of 0',
    nav,
  };
}
export class StudyTrajectoryState {
  private syncing = false;
  readonly activeBrushes = signal<ReadonlyMap<number, AxisBrush>>(new Map());
  readonly sortDirOverride = signal<SortDirection | null>(null);
  readonly pageSize = signal<number>(10);
  private readonly rawPageIndex = signal<number>(0);
  readonly filteredRuns = computed(() => {
    const d = this.parallelData();
    return d ? filterRuns(d.trajectories, this.activeBrushes(), d) : [];
  });
  readonly pageIndex = computed(() =>
    clampPageIndex(this.rawPageIndex(), this.filteredRuns().length, this.pageSize()),
  );
  readonly view = computed(() => {
    const brushes = [...this.activeBrushes().values()].sort((a, b) => a.dim - b.dim);
    const runs = this.filteredRuns();
    const sortDir = this.sortDirOverride() ?? defaultSortDir(this.parallelData()?.objective?.goal);
    const matchedWids = brushes.length ? new Set(runs.map((t) => t.wid)) : undefined;
    const page = paginateRuns(sortByObjective(runs, sortDir), this.pageIndex(), this.pageSize());
    return { brushes, sortDir, matchedWids, page, filteredCount: runs.length };
  });
  constructor(private readonly parallelData: Signal<ParallelCoordinatesData | undefined>) {}
  toggleSort = () => this.sortDirOverride.set(this.view().sortDir === 'asc' ? 'desc' : 'asc');
  setPage = (idx: number, size = this.pageSize()) => {
    this.pageSize.set(size);
    this.rawPageIndex.set(clampPageIndex(idx, this.filteredRuns().length, size));
  };
  clear(chart?: echarts.ECharts, dim?: number): void {
    const prev = this.activeBrushes();
    const targets = dim === undefined ? [...prev.values()] : prev.has(dim) ? [prev.get(dim)!] : [];
    if (!targets.length) return;
    const next = new Map(prev);
    if (dim === undefined) next.clear();
    else next.delete(dim);
    this.activeBrushes.set(next);
    for (const b of targets) this.dispatch(chart, b.axisId, []);
  }
  reset = (c?: echarts.ECharts) => {
    this.clear(c);
    this.sortDirOverride.set(null);
    this.rawPageIndex.set(0);
  };
  syncToChart = (c?: echarts.ECharts) =>
    this.activeBrushes().forEach((b) => this.dispatch(c, b.axisId, [[...b.rawInterval]]));
  onBrushEvent(raw: unknown, chart?: echarts.ECharts): void {
    const ev = raw as { parallelAxisId?: string; axisIndex?: number; intervals?: number[][] };
    const d = this.parallelData();
    const dim = !this.syncing && d ? parseParallelAxisDim(ev.parallelAxisId, ev.axisIndex) : null;
    if (!d || dim === null) return;
    if (!ev.intervals?.length) return this.clear(undefined, dim);
    const iv = ev.intervals[ev.intervals.length - 1];
    const b = resolveAxisBrush(dim, [iv[0], iv[1]], d);
    if (!b) return;
    this.activeBrushes.update((p) => new Map(p).set(dim, b));
    if (ev.intervals.length > 1) this.dispatch(chart, b.axisId, [[...b.rawInterval]]);
  }
  private dispatch(chart: echarts.ECharts | undefined, id: string, intervals: number[][]): void {
    if (!chart) return;
    this.syncing = true;
    try {
      chart.dispatchAction({ type: 'axisAreaSelect', parallelAxisId: id, intervals });
    } finally {
      this.syncing = false;
    }
  }
}
