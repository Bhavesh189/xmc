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

import type { EChartsOption, ParallelSeriesOption } from 'echarts';

import { ParallelAxis, ParallelCoordinatesData, RunTrajectory } from 'app/service/dashboard_models';

import { XmcChartThemeConfig } from './echarts_theme';

export type ParallelValue = string | number | null;
export interface ParallelDataItem {
  readonly name: string;
  readonly value: ParallelValue[];
}
export interface ParallelCoordinatesRenderState {
  readonly matchedWids?: ReadonlySet<string>;
  readonly hoveredWid?: string | null;
  readonly pinnedWid?: string | null;
  readonly bestRunWid?: string | null;
}
const HTML_ESC: Record<string, string> = {
  '&': '&amp;',
  '<': '&lt;',
  '>': '&gt;',
  '"': '&quot;',
  "'": '&#39;',
};
export const escapeHtml = (v: string): string => v.replace(/[&<>"']/g, (c) => HTML_ESC[c]);

export function formatParameterValue(t: RunTrajectory, axis: ParallelAxis): string | null {
  const map = axis.categoricalValues != null ? t.categoricalValues : t.numericValues;
  if (!map || !Object.hasOwn(map, axis.parameterId) || map[axis.parameterId] == null) return null;
  const val = map[axis.parameterId];
  return axis.categoricalValues != null && val === '' ? '""' : String(val);
}

export function formatTrajectoryTooltip(t: RunTrajectory, data: ParallelCoordinatesData): string {
  const row = (k: string, v: string) => `<div>${escapeHtml(k)}: ${escapeHtml(v)}</div>`;
  const lines = [`<div><strong>WID ${escapeHtml(t.wid)}</strong></div>`];
  if (t.trialId) lines.push(row('Trial ID', t.trialId));
  for (const ax of data.axes ?? [])
    lines.push(row(ax.parameterId, formatParameterValue(t, ax) ?? '—'));
  if (data.objective) {
    const o = t.objectiveValue;
    lines.push(row(data.objective.metricId, o != null && Number.isFinite(o) ? String(o) : '—'));
  }
  return lines.join('');
}

export function extractParallelEventWid(params: unknown): string | null {
  const p = (Array.isArray(params) ? params[0] : params) as
    | { componentType?: string; name?: unknown; data?: { name?: unknown } }
    | undefined;
  if (!p || (p.componentType && p.componentType !== 'series')) return null;
  const wid = typeof p.name === 'string' && p.name ? p.name : p.data?.name;
  return typeof wid === 'string' && wid ? wid : null;
}

export function buildParallelTooltipOption(
  data: ParallelCoordinatesData,
  theme: XmcChartThemeConfig,
): EChartsOption['tooltip'] {
  const byWid = new Map((data.trajectories ?? []).map((t) => [t.wid, t]));
  return {
    trigger: 'item',
    confine: true,
    backgroundColor: theme.tooltipBgColor,
    borderColor: theme.tooltipBgColor,
    textStyle: { color: theme.tooltipTextColor, fontFamily: theme.fontFamily, fontSize: 12 },
    formatter: (params: unknown) => {
      const t = byWid.get(extractParallelEventWid(params) ?? '');
      return t ? formatTrajectoryTooltip(t, data) : '';
    },
  };
}

const SILENT_OVERLAY = {
  type: 'parallel' as const,
  silent: true,
  activeOpacity: 1,
  inactiveOpacity: 1,
};
const OVERLAYS = [
  ['bestRunWid', 'Best trial', 3, 2.5, 0.95, '#1e8e3e', 0],
  ['hoveredWid', 'Hovered trial', 4, 3, 0.95, '#1a73e8', 0],
  ['pinnedWid', 'Pinned trial', 5, 4, 1, '#174ea6', 8],
] as const;
export function buildHighlightSeries(
  activeByWid: ReadonlyMap<string, ParallelDataItem>,
  state?: ParallelCoordinatesRenderState,
): ParallelSeriesOption[] {
  return OVERLAYS.flatMap(([key, name, z, width, opacity, color, shadowBlur]) => {
    const item = state?.[key] ? activeByWid.get(state[key]!) : undefined;
    if (!item) return [];
    const lineStyle = shadowBlur
      ? { width, opacity, color, shadowBlur, shadowColor: 'rgba(23,78,166,0.45)' }
      : { width, opacity, color };
    return [{ ...SILENT_OVERLAY, id: name, name, z, lineStyle, data: [item] }];
  });
}

export function partitionParallelItems(
  trajectories: readonly RunTrajectory[],
  encode: (t: RunTrajectory) => { value: ParallelValue[]; hasObj: boolean },
  hasObjective: boolean,
  matchedWids?: ReadonlySet<string>,
) {
  const [measured, unmeasured, dimmed]: ParallelDataItem[][] = [[], [], []];
  const activeByWid = new Map<string, ParallelDataItem>();
  for (const t of trajectories) {
    const { value, hasObj } = encode(t);
    const item: ParallelDataItem = { name: t.wid, value };
    if (matchedWids && !matchedWids.has(t.wid)) dimmed.push(item);
    else {
      activeByWid.set(t.wid, item);
      (!hasObjective || hasObj ? measured : unmeasured).push(item);
    }
  }
  return { measured, unmeasured, dimmed, activeByWid };
}
