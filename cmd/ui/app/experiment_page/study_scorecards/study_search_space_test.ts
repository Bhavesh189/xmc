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

import { StudyParameterSpec } from 'app/protos/experiment_state_server';

import { decodeStudySearchSpace, UNKNOWN_DOMAIN, UNNAMED_PARAMETER } from './study_search_space';

describe('decodeStudySearchSpace', () => {
  it('returns an empty list for missing studyConfig or empty parameters', () => {
    for (const cfg of [undefined, null, {}, { parameters: [] }]) {
      expect(decodeStudySearchSpace(cfg)).toEqual([]);
    }
  });

  it('decodes double, integer, discrete, and categorical parameters in server order with scale labels', () => {
    const result = decodeStudySearchSpace({
      parameters: [
        {
          parameterId: 'lr',
          scaleType: 'LOG',
          doubleValueSpec: { minValue: 0.0001, maxValue: 0.1 },
        },
        {
          parameterId: 'layers',
          scaleType: 'LINEAR',
          integerValueSpec: { minValue: '2', maxValue: '16' },
        },
        {
          parameterId: 'batch',
          scaleType: 'REVERSE_LOG',
          discreteValueSpec: { values: [64, 16, 32] },
        },
        {
          parameterId: 'opt',
          scaleType: 'SCALE_TYPE_UNSPECIFIED',
          categoricalValueSpec: { values: ['adam', 'sgd'] },
        },
      ],
    });
    expect(
      result.map((p) => [p.index, p.name, p.kind, p.scaleLabel, p.domainText, p.isFixed]),
    ).toEqual([
      [0, 'lr', 'double', 'Log', '[0.0001, 0.1]', false],
      [1, 'layers', 'integer', 'Linear', '[2, 16]', false],
      [2, 'batch', 'discrete', 'Reverse log', '64, 16, 32', false],
      [3, 'opt', 'categorical', 'Not applicable', 'adam, sgd', false],
    ]);
  });

  it('handles emitted unspecified, omitted, and unrecognized scale strings without assuming linear', () => {
    const dbl = { minValue: 1, maxValue: 2 };
    const result = decodeStudySearchSpace({
      parameters: [
        { parameterId: 'emitted', scaleType: 'SCALE_TYPE_UNSPECIFIED', doubleValueSpec: dbl },
        { parameterId: 'omitted', integerValueSpec: { minValue: '1', maxValue: '2' } },
        { parameterId: 'blank', scaleType: '   ', discreteValueSpec: { values: [1, 2] } },
        { parameterId: 'custom', scaleType: 'CUSTOM_POWER_SCALE', doubleValueSpec: dbl },
        { parameterId: 'cat', categoricalValueSpec: { values: ['a', 'b'] } },
      ],
    });
    expect(result.map((e) => e.scaleLabel)).toEqual([
      'Unspecified',
      'Unspecified',
      'Unspecified',
      'CUSTOM_POWER_SCALE',
      'Not applicable',
    ]);
  });

  it('derives Fixed from equal bounds and single-value domains, preserving zeros, negatives, and empty strings', () => {
    const u = 'SCALE_TYPE_UNSPECIFIED';
    const result = decodeStudySearchSpace({
      parameters: [
        { parameterId: 'z0', scaleType: 'LINEAR', doubleValueSpec: { minValue: 0, maxValue: 0 } },
        { parameterId: 'z1', scaleType: u, integerValueSpec: { minValue: '0', maxValue: '0' } },
        { parameterId: 'z2', scaleType: u, discreteValueSpec: { values: [0] } },
        { parameterId: 'c1', scaleType: u, categoricalValueSpec: { values: ['relu'] } },
        { parameterId: 'n0', doubleValueSpec: { minValue: -1.5, maxValue: -0 } },
        { parameterId: 'n1', integerValueSpec: { minValue: '-100', maxValue: '0' } },
        { parameterId: 'n2', discreteValueSpec: { values: [-2.5, 0, 2.5] } },
        { parameterId: 'e1', categoricalValueSpec: { values: [''] } },
        { parameterId: 'e2', categoricalValueSpec: { values: ['', 'adam'] } },
      ],
    });
    expect(result.map(({ domainText, isFixed }) => [domainText, isFixed])).toEqual([
      ['[0, 0]', true],
      ['[0, 0]', true],
      ['0', true],
      ['relu', true],
      ['[-1.5, 0]', false],
      ['[-100, 0]', false],
      ['-2.5, 0, 2.5', false],
      ['""', true],
      ['"", adam', false],
    ]);
  });

  it('handles int64 bounds beyond 2^53 via BigInt, bigint/safe-int inputs, and omitted proto3 zero bounds', () => {
    const result = decodeStudySearchSpace({
      parameters: [
        {
          parameterId: 'big_range',
          integerValueSpec: { minValue: '9007199254740992', maxValue: '9007199254740993' },
        },
        {
          parameterId: 'big_fixed',
          integerValueSpec: { minValue: '9007199254740993', maxValue: '9007199254740993' },
        },
        {
          parameterId: 'big_rev',
          integerValueSpec: { minValue: '9007199254740993', maxValue: '9007199254740992' },
        },
        {
          parameterId: 'bigint_num',
          integerValueSpec: { minValue: 1n as unknown as string, maxValue: 5 as unknown as string },
        },
        { parameterId: 'omit_dbl_min', doubleValueSpec: { maxValue: 0.5 } },
        { parameterId: 'omit_dbl_max', doubleValueSpec: { minValue: -1 } },
        { parameterId: 'omit_int_min', integerValueSpec: { maxValue: '10' } },
        { parameterId: 'omit_dbl_both', doubleValueSpec: {} },
        { parameterId: 'omit_int_both', integerValueSpec: {} },
        { parameterId: 'omit_dbl_bad', doubleValueSpec: { minValue: 5 } },
      ],
    });
    expect(result.map(({ domainText, isFixed }) => [domainText, isFixed])).toEqual([
      ['[9007199254740992, 9007199254740993]', false],
      ['[9007199254740993, 9007199254740993]', true],
      [UNKNOWN_DOMAIN, false],
      ['[1, 5]', false],
      ['[0, 0.5]', false],
      ['[-1, 0]', false],
      ['[0, 10]', false],
      ['[0, 0]', true],
      ['[0, 0]', true],
      [UNKNOWN_DOMAIN, false],
    ]);
  });

  it('handles malformed bounds, missing value specs, and blank names without throwing or breaking siblings', () => {
    const malformed: StudyParameterSpec[] = [
      { parameterId: 'bad_int_float', integerValueSpec: { minValue: '1.5', maxValue: '2' } },
      { parameterId: 'bad_int_text', integerValueSpec: { minValue: 'abc', maxValue: '5' } },
      {
        parameterId: 'bad_int_unsafe',
        integerValueSpec: { minValue: 1.5 as unknown as string, maxValue: '5' },
      },
      {
        parameterId: 'bad_dbl_null',
        doubleValueSpec: { minValue: null as unknown as number, maxValue: 1 },
      },
      { parameterId: 'bad_dbl_nan', doubleValueSpec: { minValue: Number.NaN, maxValue: 1 } },
      { parameterId: 'bad_dbl_order', doubleValueSpec: { minValue: 5, maxValue: 1 } },
      { parameterId: 'empty_cat', categoricalValueSpec: { values: [] } },
      {
        parameterId: 'bad_cat_item',
        categoricalValueSpec: { values: ['ok', 42 as unknown as string] },
      },
      { parameterId: 'empty_disc', discreteValueSpec: { values: [] } },
      { parameterId: 'bad_disc_inf', discreteValueSpec: { values: [1, Number.POSITIVE_INFINITY] } },
      { parameterId: 'missing_spec', scaleType: 'LOG' },
      {
        parameterId: 'dual_spec',
        doubleValueSpec: { minValue: 0, maxValue: 1 },
        integerValueSpec: { minValue: '0', maxValue: '1' },
      },
      null as unknown as StudyParameterSpec,
      { parameterId: 'valid_sibling', doubleValueSpec: { minValue: 0.1, maxValue: 0.9 } },
    ];
    const result = decodeStudySearchSpace({ parameters: malformed });
    expect(result.slice(0, -1).every((e) => e.domainText === UNKNOWN_DOMAIN && !e.isFixed)).toBe(
      true,
    );
    expect(result[10]).toMatchObject({ kind: 'unknown', scaleLabel: 'Log' });
    expect(result[12]).toMatchObject({ name: UNNAMED_PARAMETER, kind: 'unknown' });
    expect(result[13]).toMatchObject({
      index: 13,
      name: 'valid_sibling',
      domainText: '[0.1, 0.9]',
      isFixed: false,
    });
  });

  it('bounds large categorical and discrete value lists (> 5 values) to size plus 5-item preview', () => {
    const result = decodeStudySearchSpace({
      parameters: [
        {
          parameterId: 'cat',
          categoricalValueSpec: { values: Array.from({ length: 1000 }, (_, i) => `opt_${i}`) },
        },
        {
          parameterId: 'disc',
          scaleType: 'LINEAR',
          discreteValueSpec: { values: Array.from({ length: 1000 }, (_, i) => i * 0.5) },
        },
      ],
    });
    expect(result[0].domainText).toBe('1000 values: opt_0, opt_1, opt_2, opt_3, opt_4, \u2026');
    expect(result[0].domainText).not.toContain('opt_999');
    expect(result[1].domainText).toBe('1000 values: 0, 0.5, 1, 1.5, 2, \u2026');
    expect(result[1].domainText).not.toContain('499.5');
  });
});
