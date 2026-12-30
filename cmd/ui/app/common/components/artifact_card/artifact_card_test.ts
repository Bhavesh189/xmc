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

import { getHarness } from '@angular/cdk/testing/catalyst/async';
import { Component, signal } from '@angular/core';
import { NoopAnimationsModule } from '@angular/platform-browser/animations';
import { provideRouter } from '@angular/router';

import {
  ChartArtifactPayload,
  ChartTypedArtifact,
  PayloadType,
  TypedArtifact,
} from 'app/common/artifacts/interfaces';
import { PlotType } from 'app/service/dashboard_models';
import { bootstrap, cleanState, setupModule } from 'app/testing/test';

import { ArtifactCard } from './artifact_card';
import { ArtifactCardHarness } from './testing/artifact_card_harness';

const makeStudyArt = (payload: Partial<ChartArtifactPayload> = {}): ChartTypedArtifact => ({
  type: PayloadType.CHART,
  artifact: {
    name: 'artifacts/10',
    parent: 'experiments/42',
    tags: ['study', 'parallel-coordinates'],
  },
  payload: {
    title: 'Parallel Coordinates',
    metricNames: ['accuracy'],
    status: 'SUCCESS',
    chart: {
      name: 'experiments/42/charts/study-42-parallel-coordinates',
      xid: 42,
      plots: [{ plotId: 'parallel_coordinates', type: PlotType.PARALLEL_COORDINATES }],
    },
    ...payload,
  },
});

@Component({
  standalone: true,
  imports: [ArtifactCard],
  template: `<xmc-artifact-card [artifact]="artifact()" [isOnExperimentPage]="true" />`,
})
class TestHostComponent {
  readonly artifact = signal<TypedArtifact>(makeStudyArt());
}

describe('ArtifactCard', () => {
  const state = cleanState(() => {
    setupModule({
      imports: [TestHostComponent, NoopAnimationsModule],
      providers: [provideRouter([])],
    });
    return {};
  }, beforeEach);

  it('renders Ready, Provisioning, and Failed statuses with error and Work Units link', async () => {
    expect(state).toBeDefined();
    const host = bootstrap(TestHostComponent);
    const harness = await getHarness(ArtifactCardHarness);

    expect(await harness.getTitle()).toContain('Parallel Coordinates');
    expect(await harness.getChartStatusText()).toBe('Ready');
    expect(await harness.getChartStatusClasses()).toContain('chart-status-success');
    expect(await harness.getChartErrorText()).toBeNull();
    expect(await harness.getViewInWorkUnitsHref()).toBe('/experiments/42?tab=work-units');

    const numStatus = (n: number) => n as unknown as ChartArtifactPayload['status'];
    host.artifact.set(makeStudyArt({ status: numStatus(1), chart: undefined }));
    expect(await harness.getChartStatusText()).toBe('Provisioning');
    expect(await harness.getChartStatusClasses()).toContain('chart-status-provisioning');

    host.artifact.set(makeStudyArt({ status: 'FAILED', errorMessage: 'down', chart: undefined }));
    expect(await harness.getChartStatusText()).toBe('Failed');
    expect(await harness.getChartErrorText()).toBe('down');

    host.artifact.set(makeStudyArt({ status: numStatus(3), chart: undefined }));
    expect(await harness.getChartErrorText()).toBe('Chart provisioning failed.');
  });

  it('omits View in Work Units link for work-unit scatter ChartArtifacts', async () => {
    const host = bootstrap(TestHostComponent);
    host.artifact.set({
      type: PayloadType.CHART,
      artifact: { name: 'artifacts/11', parent: 'experiments/42/workUnits/1' },
      payload: {
        title: 'Training Loss',
        status: 'SUCCESS',
        chart: {
          name: 'experiments/42/workUnits/1/charts/loss',
          xid: 42,
          wid: 1,
          plots: [{ plotId: 'loss', type: PlotType.SCATTER }],
        },
      },
    });
    const harness = await getHarness(ArtifactCardHarness);
    expect(await harness.getChartStatusText()).toBe('Ready');
    expect(await harness.getViewInWorkUnitsHref()).toBeNull();
  });
});
