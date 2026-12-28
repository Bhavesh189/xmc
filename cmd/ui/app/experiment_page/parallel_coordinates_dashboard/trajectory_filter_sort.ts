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

import { extractParallelEventWid } from 'app/common/components/dashboard/parallel_coordinates_interaction';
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

export const PIN_STATE_META = {
  pinned: { verb: 'Unpin', cssClass: 'inline-btn pin-btn pin-btn-active' },
  unpinned: { verb: 'Pin', cssClass: 'inline-btn pin-btn' },
} as const;
const ROW_CLASSES = {
  hovered: 'trajectory-row-hovered',
  pinned: 'trajectory-row-pinned',
  best: 'trajectory-row-best',
} as const;
export const isInteractiveDescendant = (e: Event): boolean =>
  e.target instanceof Element &&
  e.target !== e.currentTarget &&
  !!e.target.closest('a, button, input, select, textarea');
export const buildRowClass = (hovered: boolean, pinned: boolean, best: boolean): string =>
  [
    'trajectory-row',
    hovered && ROW_CLASSES.hovered,
    pinned && ROW_CLASSES.pinned,
    best && ROW_CLASSES.best,
  ]
    .filter(Boolean)
    .join(' ');
export type SortDirection = 'asc' | 'desc';
export const buildRunKey = (xid: string, wid: string): string => `${xid}:${wid}`;
export const extractWidForXid = (key: string | null, xid: string): string | null =>
  key?.startsWith(`${xid}:`) ? key.slice(xid.length + 1) : null;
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
  const map = b.categories ? t.categoricalValues : t.numericValues;
  if (!map || !Object.hasOwn(map, axis.parameterId)) return false;
  const val = map[axis.parameterId];
  return b.categories ? b.categories.includes(val as string) : !!b.range && inRange(val, b.range);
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
    const d = BigInt(a) - BigInt(b);
    return d < 0n ? -1 : d > 0n ? 1 : 0;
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
    return diff || compareWidAsc(a.wid, b.wid);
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
  const rangeLabel = total ? `${start + 1}–${Math.min(total, start + size)} of ${total}` : '0 of 0';
  return { pageIndex, rows: items.slice(start, start + size), rangeLabel, nav };
}
export class StudyTrajectoryState {
  private syncing = false;
  readonly activeBrushes = signal<ReadonlyMap<number, AxisBrush>>(new Map());
  readonly sortDirOverride = signal<SortDirection | null>(null);
  readonly pageSize = signal<number>(10);
  readonly hoveredRunKey = signal<string | null>(null);
  readonly pinnedRunKey = signal<string | null>(null);
  private readonly rawPageIndex = signal<number>(0);
  readonly filteredRuns = computed(() => {
    const d = this.parallelData();
    return d ? filterRuns(d.trajectories, this.activeBrushes(), d) : [];
  });
  readonly filteredWidSet = computed<ReadonlySet<string>>(
    () => new Set(this.filteredRuns().map((t) => t.wid)),
  );
  readonly sortDir = computed<SortDirection>(
    () => this.sortDirOverride() ?? defaultSortDir(this.parallelData()?.objective?.goal),
  );
  readonly sortedRuns = computed(() => sortByObjective(this.filteredRuns(), this.sortDir()));
  readonly pageIndex = computed(() =>
    clampPageIndex(this.rawPageIndex(), this.filteredRuns().length, this.pageSize()),
  );
  readonly view = computed(() => {
    const brushes = [...this.activeBrushes().values()].sort((a, b) => a.dim - b.dim);
    const runs = this.sortedRuns();
    const matchedWids = brushes.length ? this.filteredWidSet() : undefined;
    const page = paginateRuns(runs, this.pageIndex(), this.pageSize());
    return { brushes, sortDir: this.sortDir(), matchedWids, page, filteredCount: runs.length };
  });
  constructor(private readonly parallelData: Signal<ParallelCoordinatesData | undefined>) {}
  toggleSort = () => this.sortDirOverride.set(this.sortDir() === 'asc' ? 'desc' : 'asc');
  setPage = (idx: number, size = this.pageSize()) => {
    this.pageSize.set(size);
    this.rawPageIndex.set(clampPageIndex(idx, this.filteredRuns().length, size));
  };
  setHover = (xid: string, wid: string): void => this.hoveredRunKey.set(buildRunKey(xid, wid));
  clearHover = (xid?: string, wid?: string): void => {
    if (!xid || !wid || this.hoveredRunKey() === buildRunKey(xid, wid))
      this.hoveredRunKey.set(null);
  };
  togglePin = (xid: string, wid: string): void => {
    const key = buildRunKey(xid, wid);
    this.pinnedRunKey.set(this.pinnedRunKey() === key ? null : key);
  };
  selectRun(xid: string, wid: string): void {
    if (!this.parallelData()?.trajectories.some((t) => t.wid === wid)) return;
    this.pinnedRunKey.set(buildRunKey(xid, wid));
    const idx = this.sortedRuns().findIndex((t) => t.wid === wid);
    if (idx >= 0) this.rawPageIndex.set(Math.floor(idx / this.pageSize()));
  }
  revealRun(xid: string, wid: string, chart?: echarts.ECharts): void {
    this.clear(chart);
    this.selectRun(xid, wid);
  }
  reconcileSelection(xid: string, data?: ParallelCoordinatesData): void {
    const wids = new Set(data?.trajectories.map((t) => t.wid));
    const missing = (k: string | null) => !!k && !wids.has(extractWidForXid(k, xid) ?? '');
    if (missing(this.pinnedRunKey())) this.pinnedRunKey.set(null);
    if (missing(this.hoveredRunKey())) this.hoveredRunKey.set(null);
  }
  clear(chart?: echarts.ECharts, dim?: number): void {
    const prev = this.activeBrushes();
    const targets = dim === undefined ? [...prev.values()] : prev.has(dim) ? [prev.get(dim)!] : [];
    if (!targets.length) return;
    const next = dim === undefined ? new Map<number, AxisBrush>() : new Map(prev);
    if (dim !== undefined) next.delete(dim);
    this.activeBrushes.set(next);
    for (const b of targets) this.dispatch(chart, b.axisId, []);
  }
  reset = (c?: echarts.ECharts) => {
    this.clear(c);
    this.sortDirOverride.set(null);
    this.rawPageIndex.set(0);
    this.hoveredRunKey.set(null);
    this.pinnedRunKey.set(null);
  };
  syncToChart = (c?: echarts.ECharts) =>
    this.activeBrushes().forEach((b) => this.dispatch(c, b.axisId, [[...b.rawInterval]]));
  pinnedTrajectory(xid: string): RunTrajectory | undefined {
    const wid = extractWidForXid(this.pinnedRunKey(), xid);
    return wid ? this.parallelData()?.trajectories.find((t) => t.wid === wid) : undefined;
  }
  renderState(xid: string, bestRunWid?: string) {
    return {
      matchedWids: this.view().matchedWids,
      hoveredWid: extractWidForXid(this.hoveredRunKey(), xid),
      pinnedWid: extractWidForXid(this.pinnedRunKey(), xid),
      bestRunWid: bestRunWid ?? null,
    };
  }
  rowClass = (wid: string, xid: string, bestRunWid?: string): string =>
    buildRowClass(
      extractWidForXid(this.hoveredRunKey(), xid) === wid,
      extractWidForXid(this.pinnedRunKey(), xid) === wid,
      bestRunWid === wid,
    );
  pinMeta = (wid: string, xid: string) =>
    PIN_STATE_META[extractWidForXid(this.pinnedRunKey(), xid) === wid ? 'pinned' : 'unpinned'];
  handleRowClick(event: Event, xid: string, wid: string): void {
    if (!isInteractiveDescendant(event)) this.togglePin(xid, wid);
  }
  handlePinButtonClick(event: Event, xid: string, wid: string): void {
    event.stopPropagation();
    this.togglePin(xid, wid);
  }
  handleRowKeydown(event: KeyboardEvent, xid: string, wid: string): void {
    if ((event.key !== 'Enter' && event.key !== ' ') || isInteractiveDescendant(event)) return;
    event.preventDefault();
    this.togglePin(xid, wid);
  }
  bindChartEvents(chart: echarts.ECharts, getXid: () => string): void {
    chart.on('axisareaselected', (raw: unknown) => this.onBrushEvent(raw, chart));
    const onWid = (fn: (x: string, w: string) => void) => (raw: unknown) => {
      const wid = extractParallelEventWid(raw);
      if (wid) fn(getXid(), wid);
    };
    chart.on('mouseover', onWid(this.setHover));
    chart.on('mouseout', onWid(this.clearHover));
    chart.on('click', onWid(this.togglePin));
  }
  onBrushEvent(raw: unknown, chart?: echarts.ECharts): void {
    const ev = raw as { parallelAxisId?: string; axisIndex?: number; intervals?: number[][] };
    const d = this.parallelData();
    const dim = !this.syncing && d ? parseParallelAxisDim(ev.parallelAxisId, ev.axisIndex) : null;
    if (!d || dim === null) return;
    if (!ev.intervals?.length) return this.clear(undefined, dim);
    const b = resolveAxisBrush(dim, ev.intervals.at(-1) as [number, number], d);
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
