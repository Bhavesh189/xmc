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

import { StudyConfig, StudyParameterSpec } from 'app/protos/experiment_state_server';

export type StudyParameterKind = 'double' | 'integer' | 'categorical' | 'discrete' | 'unknown';
export interface StudySearchSpaceParameter {
  readonly index: number;
  readonly name: string;
  readonly kind: StudyParameterKind;
  readonly scaleLabel: string;
  readonly domainText: string;
  readonly isFixed: boolean;
}

export const UNKNOWN_DOMAIN = 'Unknown domain';
export const UNNAMED_PARAMETER = 'Unnamed parameter';
export const MAX_PREVIEW_VALUES = 5;

const INT64_PATTERN = /^-?\d+$/;
const SCALE_LABELS: Readonly<Record<string, string>> = {
  LINEAR: 'Linear',
  LOG: 'Log',
  REVERSE_LOG: 'Reverse log',
};
type DecodedDomain = Pick<StudySearchSpaceParameter, 'kind' | 'domainText' | 'isFixed'>;

const isRecord = (v: unknown): v is Record<string, unknown> =>
  typeof v === 'object' && v !== null && !Array.isArray(v);
const isFiniteNum = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v);
const isStr = (v: unknown): v is string => typeof v === 'string';
const formatNum = (v: number): string => (Object.is(v, -0) ? '0' : String(v));
const parseFiniteNum = (v: unknown): number | null => (isFiniteNum(v) ? v : null);
const parseInt64 = (v: unknown): bigint | null => {
  if (typeof v === 'bigint') return v;
  if (typeof v === 'number') return Number.isSafeInteger(v) ? BigInt(v) : null;
  return typeof v === 'string' && INT64_PATTERN.test(v) ? BigInt(v) : null;
};
const unknownDomain = (kind: StudyParameterKind): DecodedDomain => ({
  kind,
  domainText: UNKNOWN_DOMAIN,
  isFixed: false,
});

function formatValuePreview<T>(values: readonly T[], format: (value: T) => string): string {
  if (values.length <= MAX_PREVIEW_VALUES) {
    return values.map(format).join(', ');
  }
  const preview = values.slice(0, MAX_PREVIEW_VALUES).map(format).join(', ');
  return `${values.length} values: ${preview}, \u2026`;
}

function decodeRange<T extends number | bigint>(
  kind: 'double' | 'integer',
  spec: unknown,
  parse: (raw: unknown) => T | null,
  format: (value: T) => string,
  defaultZero: T,
): DecodedDomain {
  if (!isRecord(spec)) return unknownDomain(kind);
  const min = spec['minValue'] === undefined ? defaultZero : parse(spec['minValue']);
  const max = spec['maxValue'] === undefined ? defaultZero : parse(spec['maxValue']);
  if (min === null || max === null || min > max) return unknownDomain(kind);
  return { kind, domainText: `[${format(min)}, ${format(max)}]`, isFixed: min === max };
}

function decodeList<T>(
  kind: 'categorical' | 'discrete',
  spec: unknown,
  guard: (raw: unknown) => raw is T,
  format: (value: T) => string,
): DecodedDomain {
  if (!isRecord(spec) || !Array.isArray(spec['values']) || spec['values'].length === 0) {
    return unknownDomain(kind);
  }
  const values = spec['values'];
  if (!values.every(guard)) return unknownDomain(kind);
  return { kind, domainText: formatValuePreview(values, format), isFixed: values.length === 1 };
}

const DOMAIN_DECODERS: ReadonlyArray<
  readonly [keyof StudyParameterSpec, (spec: unknown) => DecodedDomain]
> = [
  ['doubleValueSpec', (s) => decodeRange('double', s, parseFiniteNum, formatNum, 0)],
  ['integerValueSpec', (s) => decodeRange('integer', s, parseInt64, (v) => v.toString(), 0n)],
  [
    'categoricalValueSpec',
    (s) => decodeList('categorical', s, isStr, (v) => (v === '' ? '""' : v)),
  ],
  ['discreteValueSpec', (s) => decodeList('discrete', s, isFiniteNum, formatNum)],
];

function decodeDomain(param: StudyParameterSpec): DecodedDomain {
  const matched = DOMAIN_DECODERS.filter(([k]) => param[k] !== undefined && param[k] !== null);
  return matched.length === 1 ? matched[0][1](param[matched[0][0]]) : unknownDomain('unknown');
}

function formatScaleLabel(kind: StudyParameterKind, rawScale: unknown): string {
  if (kind === 'categorical') return 'Not applicable';
  const trimmed = typeof rawScale === 'string' ? rawScale.trim() : '';
  return !trimmed || trimmed === 'SCALE_TYPE_UNSPECIFIED'
    ? 'Unspecified'
    : (SCALE_LABELS[trimmed] ?? trimmed);
}

function decodeParameter(
  rawParam: StudyParameterSpec | null | undefined,
  index: number,
): StudySearchSpaceParameter {
  const param = isRecord(rawParam) ? rawParam : {};
  const rawName = param.parameterId;
  const name = typeof rawName === 'string' && rawName.trim() ? rawName.trim() : UNNAMED_PARAMETER;
  const domain = decodeDomain(param);
  return { index, name, scaleLabel: formatScaleLabel(domain.kind, param.scaleType), ...domain };
}

/** Extracts only allowlisted search-space parameter specs; never reads trialTemplate. */
export function decodeStudySearchSpace(
  studyConfig: StudyConfig | null | undefined,
): readonly StudySearchSpaceParameter[] {
  return Array.isArray(studyConfig?.parameters)
    ? studyConfig.parameters.map((param, index) => decodeParameter(param, index))
    : [];
}
