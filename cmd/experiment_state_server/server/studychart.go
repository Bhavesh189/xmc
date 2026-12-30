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

package server

import (
	"context"
	"fmt"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	msgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/experiment"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/logging"
	"xmanager_cloud/internal/validator"
)

const studyChartStageArtifact = "artifact"

var studyChartProvisioningFailuresTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "xmc_ess_study_chart_provisioning_failures_total",
	Help: "Number of STUDY experiment creations whose parallel coordinates chart artifact XID could not be provisioned, by stage: artifact (child XID allocation).",
}, []string{"stage"})

func init() {
	studyChartProvisioningFailuresTotal.WithLabelValues(studyChartStageArtifact)
}

// provisionStudyChartArtifactXID allocates the child artifact XID for a STUDY's parallel
// coordinates chart before the creation transaction when a Dashboard Service is configured.
// Failures increment the artifact-stage counter and fail CreateExperiment before commit.
func (h *ExperimentHandler) provisionStudyChartArtifactXID(ctx context.Context, creator string, rootXID int64, exp *msgpb.Experiment) ([]experiment.CreateOption, error) {
	if exp.GetExperimentType() != msgpb.Experiment_STUDY {
		return nil, nil
	}
	if !h.hasDashboardObserver {
		logging.Info(ctx, "No Dashboard Service configured; skipping study chart provisioning", "experiment_name", exp.GetName())
		return nil, nil
	}
	childEntry, err := h.createXid(ctx, creator, h.cfg.EndpointURL, nil, validator.ConstructXIDName(rootXID))
	if err != nil {
		studyChartProvisioningFailuresTotal.WithLabelValues(studyChartStageArtifact).Inc()
		logging.Error(ctx, "Failed to provision study chart artifact XID", "experiment_name", exp.GetName(), "error", err)
		return nil, xidProvisionError(err)
	}
	artifactID, err := validator.ValidateXIDName(childEntry.GetName())
	if err != nil {
		studyChartProvisioningFailuresTotal.WithLabelValues(studyChartStageArtifact).Inc()
		logging.Error(ctx, "Failed to validate study chart artifact XID name", "experiment_name", exp.GetName(), "xid_name", childEntry.GetName(), "error", err)
		return nil, fmt.Errorf("failed to validate study chart artifact XID name %s: %v: %w", childEntry.GetName(), err, grpcerr.ErrInternal)
	}
	return []experiment.CreateOption{experiment.WithStudyChartArtifactID(artifactID)}, nil
}
