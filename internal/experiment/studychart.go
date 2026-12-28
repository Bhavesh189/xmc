// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package experiment

import (
	"fmt"
	"time"

	"google.golang.org/protobuf/proto"
	timestamppb "google.golang.org/protobuf/types/known/timestamppb"
	dpb "xmanager_cloud/api/protos/dashboard"
	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/validator"
)

const (
	studyChartTitle  = "Parallel Coordinates"
	studyChartPlotID = "parallel_coordinates"
)

type createOptions struct {
	studyChartArtifactID    int64
	hasStudyChartArtifactID bool
}

// CreateOption configures optional behavior of CreateExperiment.
type CreateOption func(*createOptions)

// WithStudyChartArtifactID inserts a STUDY's parallel-coordinates chart and SUCCESS ChartArtifact
// under artifactID in the same transaction as the experiment.
func WithStudyChartArtifactID(artifactID int64) CreateOption {
	return func(o *createOptions) { o.studyChartArtifactID, o.hasStudyChartArtifactID = artifactID, true }
}

func resolveStudyChartRows(exp *essmsgpb.Experiment, xid int64, opts []CreateOption, now time.Time) (*dpb.Chart, *essmsgpb.Artifact, error) {
	var cfg createOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if !cfg.hasStudyChartArtifactID {
		return nil, nil, nil
	}
	if exp.GetExperimentType() != essmsgpb.Experiment_STUDY {
		return nil, nil, fmt.Errorf("study chart artifact ID is only valid for STUDY experiments: %w", grpcerr.ErrInvalidArgument)
	}
	if cfg.studyChartArtifactID <= 0 {
		return nil, nil, fmt.Errorf("study chart artifact ID must be positive: %w", grpcerr.ErrInvalidArgument)
	}
	chart := BuildStudyChart(xid)
	return chart, BuildStudyChartArtifact(exp, xid, cfg.studyChartArtifactID, chart, now), nil
}

// BuildStudyChart builds the canonical experiment-level parallel-coordinates chart for STUDY xid.
func BuildStudyChart(xid int64) *dpb.Chart {
	return &dpb.Chart{
		Name:       validator.ConstructCanonicalChartName(validator.StudyChartID(xid), xid, 0),
		Title:      studyChartTitle,
		Xid:        xid,
		Plots:      []*dpb.PlotSpec{{PlotId: studyChartPlotID, Title: studyChartTitle, Type: dpb.PlotType_PARALLEL_COORDINATES}},
		PlotLayout: &dpb.LayoutSpec{Type: dpb.LayoutSpec_GRID, Columns: 1},
	}
}

// BuildStudyChartArtifact builds the SUCCESS ChartArtifact referencing chart for STUDY xid under artifactID.
func BuildStudyChartArtifact(exp *essmsgpb.Experiment, xid, artifactID int64, chart *dpb.Chart, now time.Time) *essmsgpb.Artifact {
	var metricNames []string
	for _, m := range exp.GetStudyConfig().GetMetrics() {
		metricNames = append(metricNames, m.GetMetricId())
	}
	ts := timestamppb.New(now.UTC().Truncate(time.Microsecond))
	return validator.FillArtifactNullValues(&essmsgpb.Artifact{
		Name: validator.ConstructArtifactName(artifactID), Parent: validator.ConstructExperimentName(xid),
		Url:  &essmsgpb.Url{Url: "/v1/" + validator.ConstructExperimentChartName(xid, validator.StudyChartID(xid)), DisplayName: studyChartTitle},
		Tags: []string{"study", "parallel-coordinates"}, LifecyclePhase: essmsgpb.Artifact_OUTPUT,
		CreateTime: ts, UpdateTime: ts,
		Payload: &essmsgpb.ArtifactPayload{Type: &essmsgpb.ArtifactPayload_Chart{Chart: &essmsgpb.ChartArtifact{
			Title: studyChartTitle, MetricNames: metricNames, Status: essmsgpb.ChartArtifact_SUCCESS, Chart: proto.Clone(chart).(*dpb.Chart),
		}}},
	})
}
