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

import { DEFAULT_XMC_THEME_CONFIG } from './echarts_theme';
import {
  buildHighlightSeries,
  buildParallelTooltipOption,
  escapeHtml,
  extractParallelEventWid,
  formatParameterValue,
  formatTrajectoryTooltip,
  partitionParallelItems,
} from './parallel_coordinates_interaction';

describe('parallel_coordinates_interaction', () => {
  const DATA: ParallelCoordinatesData = {
    axes: [
      { parameterId: 'lr<0>', scaleType: 'LINEAR', doubleRange: { minValue: 0, maxValue: 1 } },
      {
        parameterId: 'opt&id',
        scaleType: 'SCALE_TYPE_UNSPECIFIED',
        categoricalValues: ['', '<b>adam</b>'],
      },
    ],
    objective: { metricId: 'loss"x"', goal: 'MINIMIZE', minValue: 0, maxValue: 1 },
    trajectories: [
      {
        wid: '9007199254740993',
        trialId: '<trial>&1',
        state: 'COMPLETED',
        numericValues: { 'lr<0>': 0 },
        categoricalValues: { 'opt&id': '' },
        objectiveValue: 0,
      },
      {
        wid: '2',
        state: 'RUNNING',
        numericValues: {},
        categoricalValues: { 'opt&id': '<b>adam</b>' },
      },
    ],
  };

  it('escapes HTML and formats parameter values, tooltips, event wids, and highlight overlays', () => {
    expect(escapeHtml(`<a href="x">&'test'</a>`)).toBe(
      '&lt;a href=&quot;x&quot;&gt;&amp;&#39;test&#39;&lt;/a&gt;',
    );
    expect(formatParameterValue(DATA.trajectories[0], DATA.axes[0])).toBe('0');
    expect(formatParameterValue(DATA.trajectories[0], DATA.axes[1])).toBe('""');
    expect(formatParameterValue(DATA.trajectories[1], DATA.axes[0])).toBeNull();
    expect(
      formatParameterValue(
        {
          wid: '3',
          state: 'RUNNING',
          numericValues: { 'lr<0>': null as unknown as number },
          categoricalValues: {},
        },
        DATA.axes[0],
      ),
    ).toBeNull();

    const tooltip = buildParallelTooltipOption(DATA, DEFAULT_XMC_THEME_CONFIG) as {
      formatter: (p: unknown) => string;
    };
    const html = tooltip.formatter({ componentType: 'series', name: '9007199254740993' });
    expect(html).toContain('WID 9007199254740993');
    expect(html).toContain('Trial ID: &lt;trial&gt;&amp;1');
    expect(html).toContain('lr&lt;0&gt;: 0');
    expect(html).toContain('opt&amp;id: &quot;&quot;');
    expect(html).toContain('loss&quot;x&quot;: 0');
    expect(html).not.toContain('<trial>');

    const absent = formatTrajectoryTooltip(DATA.trajectories[1], DATA);
    expect(absent).not.toContain('Trial ID:');
    expect(absent).toContain('lr&lt;0&gt;: —');
    expect(absent).toContain('opt&amp;id: &lt;b&gt;adam&lt;/b&gt;');
    expect(absent).toContain('loss&quot;x&quot;: —');
    expect(tooltip.formatter({ componentType: 'visualMap', name: '2' })).toBe('');
    expect(extractParallelEventWid({ componentType: 'series', data: { name: '2' } })).toBe('2');
    expect(extractParallelEventWid([{ componentType: 'series', name: '9007199254740993' }])).toBe(
      '9007199254740993',
    );
    expect(extractParallelEventWid({ componentType: 'parallelAxis', name: '2' })).toBeNull();

    const active = new Map([['1', { name: '1', value: [0.1, 0.2] }]]);
    const overlays = buildHighlightSeries(active, { hoveredWid: '1', pinnedWid: '1' });
    expect(overlays.map((s) => ({ id: s.id, name: s.name, z: s.z, silent: s.silent }))).toEqual([
      { id: 'Hovered trial', name: 'Hovered trial', z: 4, silent: true },
      { id: 'Pinned trial', name: 'Pinned trial', z: 5, silent: true },
    ]);
  });

  it('partitions trajectories by objective presence, matchedWids filtering, and empty input', () => {
    const encode = (t: (typeof DATA.trajectories)[number]) => ({
      value: [t.objectiveValue ?? null],
      hasObj: t.objectiveValue != null,
    });

    const withObj = partitionParallelItems(DATA.trajectories, encode, true);
    expect(withObj.measured.map((i) => i.name)).toEqual(['9007199254740993']);
    expect(withObj.unmeasured.map((i) => i.name)).toEqual(['2']);
    expect(withObj.dimmed).toEqual([]);
    expect([...withObj.activeByWid.keys()]).toEqual(['9007199254740993', '2']);

    const withoutObj = partitionParallelItems(DATA.trajectories, encode, false);
    expect(withoutObj.measured.map((i) => i.name)).toEqual(['9007199254740993', '2']);
    expect(withoutObj.unmeasured).toEqual([]);

    const filtered = partitionParallelItems(DATA.trajectories, encode, true, new Set(['2']));
    expect(filtered.measured).toEqual([]);
    expect(filtered.unmeasured.map((i) => i.name)).toEqual(['2']);
    expect(filtered.dimmed.map((i) => i.name)).toEqual(['9007199254740993']);
    expect(filtered.activeByWid.has('9007199254740993')).toBe(false);
    expect(filtered.activeByWid.has('2')).toBe(true);

    const empty = partitionParallelItems([], encode, true);
    expect(empty.measured).toEqual([]);
    expect(empty.unmeasured).toEqual([]);
    expect(empty.dimmed).toEqual([]);
    expect(empty.activeByWid.size).toBe(0);
  });
});
