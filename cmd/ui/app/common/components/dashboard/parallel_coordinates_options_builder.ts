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

import {
  ObjectiveGoalType,
  ParallelAxis,
  ParallelCoordinatesData,
  ParallelObjective,
  RunTrajectory,
} from 'app/service/dashboard_models';

import {
  DEFAULT_XMC_THEME_CONFIG,
  getEmptyChartOption,
  VIRIDIS_COLOR_STOPS,
  XmcChartThemeConfig,
} from './echarts_theme';
import {
  buildHighlightSeries,
  buildParallelTooltipOption,
  ParallelCoordinatesRenderState,
  ParallelDataItem,
  ParallelValue,
  partitionParallelItems,
} from './parallel_coordinates_interaction';

export { VIRIDIS_COLOR_STOPS } from './echarts_theme';

type ParallelAxisOption = Exclude<NonNullable<EChartsOption['parallelAxis']>, unknown[]>;
export interface NumericDomain {
  min: number;
  max: number;
  useReverseLog: boolean;
}
export const buildParallelAxisId = (dim: number): string => `parallel-axis-${dim}`;

export const reverseLogForward = (value: number, min: number, max: number): number =>
  min > 0 && max > min ? Math.log10(max / Math.min(max, Math.max(min, min + max - value))) : 0;
export const reverseLogInverse = (u: number, min: number, max: number): number =>
  min > 0 && max > min ? min + max - max * Math.pow(10, -u) : min;

export function buildParallelCoordinatesOption(
  data?: ParallelCoordinatesData,
  theme: XmcChartThemeConfig = DEFAULT_XMC_THEME_CONFIG,
  state?: ParallelCoordinatesRenderState,
): EChartsOption {
  if (!data) {
    return getEmptyChartOption('No study parameters available');
  }
  const axes = data.axes ?? [];
  const obj = data.objective;
  if (axes.length === 0 && !obj) {
    return getEmptyChartOption('No study parameters available');
  }
  const domains = axes.map(extractNumericDomain);
  const parallelAxes = axes.map((axis, idx) => buildParameterAxis(axis, idx, domains[idx], theme));
  const hasMeasured = (data.trajectories ?? []).some(hasFiniteObjective);
  const objBounds = obj ? padBounds(obj.minValue, obj.maxValue) : undefined;
  if (obj && objBounds) {
    parallelAxes.push(buildObjectiveAxis(obj, axes.length, objBounds, hasMeasured, theme));
  }
  return buildChartConfig(data, axes, domains, parallelAxes, objBounds, hasMeasured, theme, state);
}

const hasFiniteObjective = (t: RunTrajectory): boolean =>
  t.objectiveValue != null && Number.isFinite(t.objectiveValue);

function buildChartConfig(
  data: ParallelCoordinatesData,
  axes: readonly ParallelAxis[],
  domains: ReadonlyArray<NumericDomain | undefined>,
  parallelAxes: ParallelAxisOption[],
  objBounds: readonly [number, number] | undefined,
  hasMeasured: boolean,
  theme: XmcChartThemeConfig,
  state?: ParallelCoordinatesRenderState,
): EChartsOption {
  const obj = data.objective;
  return {
    backgroundColor: theme.backgroundColor,
    textStyle: { fontFamily: theme.fontFamily },
    title: buildTitleOption(obj, theme),
    tooltip: buildParallelTooltipOption(data, theme),
    parallel: { left: 48, right: obj ? 96 : 48, top: 84, bottom: 32 },
    parallelAxis: parallelAxes.map((ax, i) => ({ id: buildParallelAxisId(i), ...ax })),
    visualMap:
      obj && objBounds && hasMeasured
        ? buildVisualMap(obj, axes.length, objBounds, theme)
        : undefined,
    series: buildParallelSeries(data.trajectories ?? [], axes, domains, obj, state),
  };
}

function buildTitleOption(
  obj: ParallelObjective | undefined,
  theme: XmcChartThemeConfig,
): EChartsOption['title'] {
  return {
    text: obj ? `${obj.metricId} (${formatGoalLabel(obj.goal)})` : 'Study Parameters',
    subtext: 'Drag along any axis to filter trials',
    left: 16,
    top: 8,
    textStyle: { fontSize: 14, fontWeight: 500 },
    subtextStyle: { fontSize: 12, color: theme.axisTextColor },
  };
}

export function extractNumericDomain(axis: ParallelAxis): NumericDomain | undefined {
  if (axis.categoricalValues != null) return undefined;
  const raw = resolveRawMinMax(axis) ?? { min: 0, max: 1 };
  return {
    min: raw.min,
    max: raw.max,
    useReverseLog: axis.scaleType === 'REVERSE_LOG' && raw.min > 0 && raw.max > raw.min,
  };
}

function resolveRawMinMax(axis: ParallelAxis): { min: number; max: number } | undefined {
  if (axis.doubleRange) return { min: axis.doubleRange.minValue, max: axis.doubleRange.maxValue };
  if (axis.integerRange)
    return { min: Number(axis.integerRange.minValue), max: Number(axis.integerRange.maxValue) };
  const vals = axis.discreteValues;
  return vals && vals.length > 0 ? { min: Math.min(...vals), max: Math.max(...vals) } : undefined;
}

function buildParameterAxis(
  axis: ParallelAxis,
  dim: number,
  domain: NumericDomain | undefined,
  theme: XmcChartThemeConfig,
): ParallelAxisOption {
  const nameTextStyle = { color: theme.axisTextColor, fontSize: 11 };
  const axisLabel = { color: theme.axisTextColor };
  if (axis.categoricalValues != null) {
    return {
      dim,
      name: axis.parameterId,
      type: 'category',
      data: [...axis.categoricalValues],
      nameTextStyle,
      axisLabel,
    };
  }
  if (!domain) return { dim, name: axis.parameterId, type: 'value', nameTextStyle, axisLabel };
  if (domain.useReverseLog) {
    return buildReverseLogAxis(axis.parameterId, dim, domain, nameTextStyle, theme);
  }
  if (axis.scaleType === 'LOG' && domain.min > 0 && domain.max > domain.min) {
    return buildLogAxis(axis.parameterId, dim, domain, nameTextStyle, axisLabel);
  }
  const [min, max] = padBounds(domain.min, domain.max);
  return { dim, name: axis.parameterId, type: 'value', min, max, nameTextStyle, axisLabel };
}

function buildLogAxis(
  parameterId: string,
  dim: number,
  domain: NumericDomain,
  nameTextStyle: { color?: string; fontSize: number },
  axisLabel: { color?: string },
): ParallelAxisOption {
  return {
    dim,
    name: `${parameterId} (log)`,
    type: 'log',
    logBase: 10,
    min: domain.min,
    max: domain.max,
    nameTextStyle,
    axisLabel,
  };
}

function buildReverseLogAxis(
  parameterId: string,
  dim: number,
  domain: NumericDomain,
  nameTextStyle: { color?: string; fontSize: number },
  theme: XmcChartThemeConfig,
): ParallelAxisOption {
  return {
    dim,
    name: `${parameterId} (reverse-log)`,
    type: 'value',
    min: 0,
    max: Math.log10(domain.max / domain.min),
    nameTextStyle,
    axisLabel: {
      color: theme.axisTextColor,
      formatter: (u: number) => formatCompactNumber(reverseLogInverse(u, domain.min, domain.max)),
    },
  };
}

function buildObjectiveAxis(
  obj: ParallelObjective,
  dim: number,
  bounds: readonly [number, number],
  hasMeasured: boolean,
  theme: XmcChartThemeConfig,
): ParallelAxisOption {
  const [min, max] = hasMeasured ? bounds : [0, 1];
  return {
    dim,
    name: `${obj.metricId}\n(${formatGoalLabel(obj.goal)})`,
    type: 'value',
    min,
    max,
    nameTextStyle: { color: theme.axisTextColor, fontSize: 11, fontWeight: 500 },
    axisLabel: { color: theme.axisTextColor },
  };
}

function buildVisualMap(
  obj: ParallelObjective,
  dimension: number,
  bounds: readonly [number, number],
  theme: XmcChartThemeConfig,
): EChartsOption['visualMap'] {
  const color =
    obj.goal === 'MINIMIZE' ? [...VIRIDIS_COLOR_STOPS].reverse() : [...VIRIDIS_COLOR_STOPS];
  return {
    type: 'continuous',
    dimension,
    seriesIndex: [0],
    min: bounds[0],
    max: bounds[1],
    calculable: true,
    orient: 'vertical',
    right: 12,
    top: 'middle',
    inRange: { color },
    textStyle: { color: theme.axisTextColor, fontSize: 11 },
  };
}

const MEASURED_LINE = { width: 1.5, opacity: 0.75 };
const UNMEASURED_LINE = { width: 1.2, opacity: 0.45, color: '#9aa0a6', type: 'dashed' as const };
const parallelSeries = (
  name: string,
  lineStyle: ParallelSeriesOption['lineStyle'],
  data: ParallelDataItem[],
): ParallelSeriesOption => ({ id: name, name, type: 'parallel', z: 2, lineStyle, data });

function buildParallelSeries(
  trajectories: readonly RunTrajectory[],
  axes: readonly ParallelAxis[],
  domains: ReadonlyArray<NumericDomain | undefined>,
  obj?: ParallelObjective,
  state?: ParallelCoordinatesRenderState,
): ParallelSeriesOption[] {
  const { measured, unmeasured, dimmed, activeByWid } = partitionParallelItems(
    trajectories,
    (t) => {
      const value = axes.map((ax, i) => encodeAxisValue(t, ax, domains[i]));
      const hasObj = hasFiniteObjective(t);
      if (obj) value.push(hasObj ? t.objectiveValue! : null);
      return { value, hasObj };
    },
    !!obj,
    state?.matchedWids,
  );
  const s = [parallelSeries(obj ? 'Measured trials' : 'Trials', MEASURED_LINE, measured)];
  if (unmeasured.length) s.push(parallelSeries('Unmeasured trials', UNMEASURED_LINE, unmeasured));
  if (dimmed.length) s.push(buildDimmedSeries(dimmed));
  return [...s, ...buildHighlightSeries(activeByWid, state)];
}
const buildDimmedSeries = (data: ParallelDataItem[]): ParallelSeriesOption => ({
  id: 'Filtered-out trials',
  name: 'Filtered-out trials',
  type: 'parallel',
  silent: true,
  z: 1,
  activeOpacity: 0.12,
  inactiveOpacity: 0.12,
  lineStyle: { width: 1, opacity: 0.12, color: '#dadce0' },
  data,
});

function encodeAxisValue(
  t: RunTrajectory,
  axis: ParallelAxis,
  domain: NumericDomain | undefined,
): ParallelValue {
  if (axis.categoricalValues != null) {
    return t.categoricalValues != null &&
      Object.prototype.hasOwnProperty.call(t.categoricalValues, axis.parameterId)
      ? t.categoricalValues[axis.parameterId]
      : null;
  }
  if (
    t.numericValues == null ||
    !Object.prototype.hasOwnProperty.call(t.numericValues, axis.parameterId)
  ) {
    return null;
  }
  const raw = t.numericValues[axis.parameterId];
  if (typeof raw !== 'number' || !Number.isFinite(raw)) return null;
  return domain?.useReverseLog ? reverseLogForward(raw, domain.min, domain.max) : raw;
}

function padBounds(min: number, max: number): readonly [number, number] {
  if (!Number.isFinite(min) || !Number.isFinite(max)) return [0, 1];
  const realMin = Math.min(min, max);
  const realMax = Math.max(min, max);
  if (realMin !== realMax) return [realMin, realMax];
  const pad = Math.abs(realMin) * 0.1 || 1;
  return [realMin - pad, realMax + pad];
}

function formatGoalLabel(goal: ObjectiveGoalType): string {
  if (goal === 'MAXIMIZE') return 'Goal: Maximize';
  if (goal === 'MINIMIZE') return 'Goal: Minimize';
  return 'Goal: Unspecified';
}

export function formatCompactNumber(value: number): string {
  if (!Number.isFinite(value)) return '';
  return value === 0 ? '0' : Number(value.toPrecision(3)).toString();
}
