// Copyright 2025 Google LLC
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

package validator

import (
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/prototest"
)

func TestValidateCreateWorkUnitRequest_JobSetExecutable(t *testing.T) {
	validReq := validCreateWorkUnitRequest()

	tests := []struct {
		name    string
		req     *essmsgpb.CreateWorkUnitRequest
		wantErr error
	}{
		{
			name: "nil_scheduling_constraints",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.SchedulingConstraints = nil
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "empty_queue_name",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.SchedulingConstraints.QueueName = ""
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "queue_name_too_long",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.SchedulingConstraints.QueueName = strings.Repeat("a", maxQueueNameLen+1)
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "nil_jobset",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.Type = nil
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "no_jobs",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs = []*essmsgpb.KubernetesJob{}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "too_many_jobs",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs = make([]*essmsgpb.KubernetesJob, 9)
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "jobset_no_jobs",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs = []*essmsgpb.KubernetesJob{}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "job_replicas_too_low",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Replicas = 0
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "job_spec_nil",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Spec = nil
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "job_name_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Name = ""
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCreateWorkUnitRequest(tc.req)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ValidateCreateWorkUnitRequest(%v) returned unexpected error: %v, want %v", tc.req, err, tc.wantErr)
			}
		})
	}
}

func TestValidateCreateWorkUnitRequest_Resources(t *testing.T) {
	validReq := validCreateWorkUnitRequest()

	tests := []struct {
		name    string
		req     *essmsgpb.CreateWorkUnitRequest
		wantErr error
	}{
		{
			name: "job_spec_docker_image_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Spec.DockerImage = ""
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "job_spec_resources_nil",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Spec.Resources = nil
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "job_spec_resources_resources_nil",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Spec.Resources.Resources = nil
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "cpu_millicores_too_low",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Spec.Resources.Resources = &essmsgpb.ResourceSet_CpuResources{
					CpuResources: &essmsgpb.CpuResources{
						CpuMillicores: 0,
						MemoryBytes:   1,
					},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "memory_bytes_too_low",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Spec.Resources.Resources = &essmsgpb.ResourceSet_CpuResources{
					CpuResources: &essmsgpb.CpuResources{
						CpuMillicores: 1,
						MemoryBytes:   0,
					},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "gpu_type_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Spec.Resources.Resources = &essmsgpb.ResourceSet_GpuResources{
					GpuResources: &essmsgpb.GpuResources{
						Type:  "",
						Count: 1,
					},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "gpu_count_too_low",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Spec.Resources.Resources = &essmsgpb.ResourceSet_GpuResources{
					GpuResources: &essmsgpb.GpuResources{
						Type:  "gpu",
						Count: 0,
					},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "tpu_type_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Spec.Resources.Resources = &essmsgpb.ResourceSet_TpuResources{
					TpuResources: &essmsgpb.TpuResources{
						Type:     "",
						Topology: "1x1",
					},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "tpu_topology_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Spec.Resources.Resources = &essmsgpb.ResourceSet_TpuResources{
					TpuResources: &essmsgpb.TpuResources{
						Type:     "tpu",
						Topology: "",
					},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "tpu_topology_invalid",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Spec.Resources.Resources = &essmsgpb.ResourceSet_TpuResources{
					TpuResources: &essmsgpb.TpuResources{
						Type:     "tpu",
						Topology: "invalid-topology",
					},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCreateWorkUnitRequest(tc.req)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ValidateCreateWorkUnitRequest(%v) returned unexpected error: %v, want %v", tc.req, err, tc.wantErr)
			}
		})
	}
}

func TestValidateCreateWorkUnitRequest_JobNamesAndDependencies(t *testing.T) {
	validReq := validCreateWorkUnitRequest()

	tests := []struct {
		name    string
		req     *essmsgpb.CreateWorkUnitRequest
		wantErr error
	}{
		{
			name: "job_name_too_long",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Name = strings.Repeat("a", 64)
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "job_name_invalid_format",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Name = "-job1"
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "job_name_duplicate",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				jobs := r.WorkUnit.Executable.GetJobset().Jobs
				r.WorkUnit.Executable.GetJobset().Jobs = append(jobs, proto.Clone(jobs[0]).(*essmsgpb.KubernetesJob))
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "job_dependency_name_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].DependencyOrder = &essmsgpb.KubernetesJob_DependencyOrder{
					JobName: "",
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "job_dependency_self",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].DependencyOrder = &essmsgpb.KubernetesJob_DependencyOrder{
					JobName: "job1",
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "job_dependency_not_found",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].DependencyOrder = &essmsgpb.KubernetesJob_DependencyOrder{
					JobName: "job2",
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "job_dependency_state_unspecified",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				jobs := r.WorkUnit.Executable.GetJobset().Jobs
				job2 := proto.Clone(jobs[0]).(*essmsgpb.KubernetesJob)
				job2.Name = "job2"
				job2.DependencyOrder = &essmsgpb.KubernetesJob_DependencyOrder{
					JobName:            "job1",
					JobDependencyState: essmsgpb.KubernetesJob_DependencyOrder_JOB_DEPENDENCY_STATE_UNSPECIFIED,
				}
				r.WorkUnit.Executable.GetJobset().Jobs = append(jobs, job2)
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "valid_request_with_dependency",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				jobs := r.WorkUnit.Executable.GetJobset().Jobs
				job2 := proto.Clone(jobs[0]).(*essmsgpb.KubernetesJob)
				job2.Name = "job2"
				job2.DependencyOrder = &essmsgpb.KubernetesJob_DependencyOrder{
					JobName:            "job1",
					JobDependencyState: essmsgpb.KubernetesJob_DependencyOrder_READY,
				}
				r.WorkUnit.Executable.GetJobset().Jobs = append(jobs, job2)
			}),
			wantErr: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCreateWorkUnitRequest(tc.req)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ValidateCreateWorkUnitRequest(%v) returned unexpected error: %v, want %v", tc.req, err, tc.wantErr)
			}
		})
	}
}

func TestValidateCreateWorkUnitRequest_JobSecurityAndContainers(t *testing.T) {
	validReq := validCreateWorkUnitRequest()

	tests := []struct {
		name    string
		req     *essmsgpb.CreateWorkUnitRequest
		wantErr error
	}{
		{
			name: "valid_service_account",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].ServiceAccount = "my-service-account"
			}),
			wantErr: nil,
		},
		{
			name: "invalid_service_account_format",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].ServiceAccount = "invalid_name"
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "service_account_too_long",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].ServiceAccount = strings.Repeat("a", 254)
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "valid_priority_class_name",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].PriorityClassName = "very-high"
			}),
			wantErr: nil,
		},
		{
			name: "valid_priority_class_name_system_cluster_critical",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].PriorityClassName = "system-cluster-critical"
			}),
			wantErr: nil,
		},
		{
			name: "invalid_priority_class_name_format",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].PriorityClassName = "INVALID_UPPERCASE"
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "invalid_priority_class_name_prefix",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].PriorityClassName = "-invalid-prefix"
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "priority_class_name_too_long",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].PriorityClassName = strings.Repeat("a", 254)
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "valid_job_with_sidecars",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Spec.Name = "main-container"
				r.WorkUnit.Executable.GetJobset().Jobs[0].Sidecars = []*essmsgpb.ExecutableSpec{
					{
						Name:        "sidecar-container",
						DockerImage: "sidecar-image",
						Resources: &essmsgpb.ResourceSet{
							Resources: &essmsgpb.ResourceSet_CpuResources{CpuResources: &essmsgpb.CpuResources{
								CpuMillicores: 1,
								MemoryBytes:   1,
							}},
						},
					},
				}
			}),
			wantErr: nil,
		},
		{
			name: "valid_with_init_containers",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Spec.Name = "main-container"
				r.WorkUnit.Executable.GetJobset().Jobs[0].InitContainers = []*essmsgpb.ExecutableSpec{
					{
						Name:        "init-container",
						DockerImage: "init-image",
						Resources: &essmsgpb.ResourceSet{
							Resources: &essmsgpb.ResourceSet_CpuResources{CpuResources: &essmsgpb.CpuResources{
								CpuMillicores: 1,
								MemoryBytes:   1,
							}},
						},
					},
				}
			}),
			wantErr: nil,
		},
		{
			name: "invalid_sidecar_duplicate_container_name",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].Spec.Name = "same-name"
				r.WorkUnit.Executable.GetJobset().Jobs[0].Sidecars = []*essmsgpb.ExecutableSpec{
					{
						Name:        "same-name",
						DockerImage: "sidecar-image",
						Resources: &essmsgpb.ResourceSet{
							Resources: &essmsgpb.ResourceSet_CpuResources{CpuResources: &essmsgpb.CpuResources{
								CpuMillicores: 1,
								MemoryBytes:   1,
							}},
						},
					},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCreateWorkUnitRequest(tc.req)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ValidateCreateWorkUnitRequest(%v) returned unexpected error: %v, want %v", tc.req, err, tc.wantErr)
			}
		})
	}
}

func TestValidateCreateWorkUnitRequest_NodeSelector(t *testing.T) {
	baseReq := prototest.Modify(validCreateWorkUnitRequest(), func(r *essmsgpb.CreateWorkUnitRequest) {
		r.WorkUnit.Executable.GetJobset().Jobs[0].Spec.Name = "primary"
	})

	tests := []struct {
		name         string
		nodeSelector map[string]string
		wantErr      error
	}{
		{
			name:         "valid_node_selector",
			nodeSelector: map[string]string{"cloud.google.com/gke-nodepool": "cpups"},
			wantErr:      nil,
		},
		{
			name:         "invalid_node_selector_empty_key",
			nodeSelector: map[string]string{"": "cpups"},
			wantErr:      grpcerr.ErrInvalidArgument,
		},
		{
			name:         "invalid_node_selector_value_too_long",
			nodeSelector: map[string]string{"cloud.google.com/gke-nodepool": strings.Repeat("a", 64)},
			wantErr:      grpcerr.ErrInvalidArgument,
		},
		{
			name:         "invalid_node_selector_key_too_long",
			nodeSelector: map[string]string{strings.Repeat("a", 317): "cpups"},
			wantErr:      grpcerr.ErrInvalidArgument,
		},
		{
			name:         "valid_node_selector_no_slash_uppercase_dots",
			nodeSelector: map[string]string{"My_Label.1": "Valid-Value_1.0"},
			wantErr:      nil,
		},
		{
			name:         "invalid_node_selector_value_invalid_chars",
			nodeSelector: map[string]string{"cloud.google.com/gke-nodepool": "invalid@value"},
			wantErr:      grpcerr.ErrInvalidArgument,
		},
		{
			name:         "invalid_node_selector_multiple_slashes",
			nodeSelector: map[string]string{"a/b/c": "val"},
			wantErr:      grpcerr.ErrInvalidArgument,
		},
		{
			name:         "invalid_node_selector_empty_prefix",
			nodeSelector: map[string]string{"/name": "val"},
			wantErr:      grpcerr.ErrInvalidArgument,
		},
		{
			name:         "invalid_node_selector_prefix_too_long",
			nodeSelector: map[string]string{strings.Repeat("a", 254) + "/name": "val"},
			wantErr:      grpcerr.ErrInvalidArgument,
		},
		{
			name:         "invalid_node_selector_invalid_prefix",
			nodeSelector: map[string]string{"Invalid_Prefix.com/name": "val"},
			wantErr:      grpcerr.ErrInvalidArgument,
		},
		{
			name:         "invalid_node_selector_empty_name",
			nodeSelector: map[string]string{"cloud.google.com/": "val"},
			wantErr:      grpcerr.ErrInvalidArgument,
		},
		{
			name:         "invalid_node_selector_name_too_long",
			nodeSelector: map[string]string{"cloud.google.com/" + strings.Repeat("a", 64): "val"},
			wantErr:      grpcerr.ErrInvalidArgument,
		},
		{
			name:         "invalid_node_selector_invalid_name",
			nodeSelector: map[string]string{"cloud.google.com/name@invalid": "val"},
			wantErr:      grpcerr.ErrInvalidArgument,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := prototest.Modify(baseReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable.GetJobset().Jobs[0].NodeSelector = tc.nodeSelector
			})
			err := ValidateCreateWorkUnitRequest(req)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ValidateCreateWorkUnitRequest(%v) returned unexpected error: %v, want %v", req, err, tc.wantErr)
			}
		})
	}
}

var baseWorkUnitReqWithSuccessPolicy = &essmsgpb.CreateWorkUnitRequest{
	Parent: "experiments/123",
	WorkUnit: &essmsgpb.WorkUnit{
		Executable: &essmsgpb.Executable{
			SchedulingConstraints: &essmsgpb.SchedulingConstraints{QueueName: "queue"},
			Type: &essmsgpb.Executable_Jobset{Jobset: &essmsgpb.JobSetExecutable{
				Jobs: []*essmsgpb.KubernetesJob{{
					Name:     "pathways-head",
					Replicas: 1,
					Spec: &essmsgpb.ExecutableSpec{
						DockerImage: "image",
						Resources: &essmsgpb.ResourceSet{
							Resources: &essmsgpb.ResourceSet_CpuResources{CpuResources: &essmsgpb.CpuResources{CpuMillicores: 1, MemoryBytes: 1}},
						},
					},
				}},
			}},
		},
		WorkUnitType: essmsgpb.WorkUnit_STANDARD,
	},
}

func createValidReqWithSuccessPolicy(policy *essmsgpb.JobSetExecutable_SuccessPolicy) *essmsgpb.CreateWorkUnitRequest {
	return prototest.Modify(baseWorkUnitReqWithSuccessPolicy, func(req *essmsgpb.CreateWorkUnitRequest) {
		req.GetWorkUnit().GetExecutable().GetJobset().SuccessPolicy = policy
	})
}

func TestValidateCreateWorkUnitRequest_SuccessPolicy(t *testing.T) {
	tests := []struct {
		name    string
		policy  *essmsgpb.JobSetExecutable_SuccessPolicy
		wantErr error
	}{
		{"valid_policy", &essmsgpb.JobSetExecutable_SuccessPolicy{Operator: essmsgpb.JobSetExecutable_SuccessPolicy_ALL, TargetReplicatedJobs: []string{"pathways-head"}}, nil},
		{"empty_target", &essmsgpb.JobSetExecutable_SuccessPolicy{TargetReplicatedJobs: []string{""}}, grpcerr.ErrInvalidArgument},
		{"unknown_job", &essmsgpb.JobSetExecutable_SuccessPolicy{TargetReplicatedJobs: []string{"non-existent"}}, grpcerr.ErrInvalidArgument},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCreateWorkUnitRequest(createValidReqWithSuccessPolicy(tc.policy))
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ValidateCreateWorkUnitRequest() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateCreateWorkUnitRequest_DNSPolicy(t *testing.T) {
	tests := []struct {
		name      string
		dnsPolicy string
		wantErr   error
	}{
		{"valid_cluster_first", "ClusterFirst", nil},
		{"valid_cluster_first_with_host_net", "ClusterFirstWithHostNet", nil},
		{"valid_default", "Default", nil},
		{"valid_none", "None", nil},
		{"invalid_dns_policy", "InvalidPolicy", grpcerr.ErrInvalidArgument},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := prototest.Modify(baseWorkUnitReqWithSuccessPolicy, func(req *essmsgpb.CreateWorkUnitRequest) {
				req.GetWorkUnit().GetExecutable().GetJobset().GetJobs()[0].DnsPolicy = proto.String(tc.dnsPolicy)
			})
			err := ValidateCreateWorkUnitRequest(req)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ValidateCreateWorkUnitRequest() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateExecutableSpec_RFC1123Name(t *testing.T) {
	validRes := &essmsgpb.ResourceSet{
		Resources: &essmsgpb.ResourceSet_CpuResources{
			CpuResources: &essmsgpb.CpuResources{
				CpuMillicores: 100,
				MemoryBytes:   1024,
			},
		},
	}
	tests := []struct {
		name    string
		spec    *essmsgpb.ExecutableSpec
		wantErr bool
	}{
		{
			name: "valid_name",
			spec: &essmsgpb.ExecutableSpec{
				Name:        "worker-1",
				DockerImage: "gcr.io/test",
				Resources:   validRes,
			},
			wantErr: false,
		},
		{
			name: "invalid_name_uppercase",
			spec: &essmsgpb.ExecutableSpec{
				Name:        "Worker_1",
				DockerImage: "gcr.io/test",
				Resources:   validRes,
			},
			wantErr: true,
		},
		{
			name: "invalid_name_too_long",
			spec: &essmsgpb.ExecutableSpec{
				Name:        "a1234567890123456789012345678901234567890123456789012345678901234",
				DockerImage: "gcr.io/test",
				Resources:   validRes,
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateExecutableSpec(tc.spec, "spec")
			if (err != nil) != tc.wantErr {
				t.Errorf("validateExecutableSpec() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateContainerNamesUnique_ResolvedSidecarName(t *testing.T) {
	tests := []struct {
		name    string
		job     *essmsgpb.KubernetesJob
		wantErr bool
	}{
		{
			name: "valid_resolved_sidecar_name",
			job: &essmsgpb.KubernetesJob{
				Name: "worker",
				Spec: &essmsgpb.ExecutableSpec{Name: "main"},
				Sidecars: []*essmsgpb.ExecutableSpec{
					{},
				},
			},
			wantErr: false,
		},
		{
			name: "resolved_default_sidecar_name_too_long",
			job: &essmsgpb.KubernetesJob{
				Name: "a1234567890123456789012345678901234567890123456789012345678",
				Spec: &essmsgpb.ExecutableSpec{Name: "main"},
				Sidecars: []*essmsgpb.ExecutableSpec{
					{},
				},
			},
			wantErr: true,
		},
		{
			name: "valid_init_container_name",
			job: &essmsgpb.KubernetesJob{
				Name: "worker",
				Spec: &essmsgpb.ExecutableSpec{Name: "main"},
				InitContainers: []*essmsgpb.ExecutableSpec{
					{Name: "init-db"},
				},
			},
			wantErr: false,
		},
		{
			name: "init_container_name_conflicts_with_primary",
			job: &essmsgpb.KubernetesJob{
				Name: "worker",
				Spec: &essmsgpb.ExecutableSpec{Name: "main"},
				InitContainers: []*essmsgpb.ExecutableSpec{
					{Name: "main"},
				},
			},
			wantErr: true,
		},
		{
			name: "init_container_name_conflicts_with_sidecar",
			job: &essmsgpb.KubernetesJob{
				Name: "worker",
				Spec: &essmsgpb.ExecutableSpec{Name: "main"},
				Sidecars: []*essmsgpb.ExecutableSpec{
					{Name: "sidecar-a"},
				},
				InitContainers: []*essmsgpb.ExecutableSpec{
					{Name: "sidecar-a"},
				},
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateContainerNamesUnique(tc.job, "work_unit.executable.jobset.jobs")
			if (err != nil) != tc.wantErr {
				t.Errorf("validateContainerNamesUnique() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateJobSetNetwork(t *testing.T) {
	tests := []struct {
		name    string
		network *essmsgpb.JobSetExecutable_Network
		wantErr bool
	}{
		{
			name:    "nil network",
			network: nil,
			wantErr: false,
		},
		{
			name: "valid subdomain",
			network: &essmsgpb.JobSetExecutable_Network{
				Subdomain: "valid-subdomain-123",
			},
			wantErr: false,
		},
		{
			name: "invalid subdomain with uppercase",
			network: &essmsgpb.JobSetExecutable_Network{
				Subdomain: "Invalid-Subdomain",
			},
			wantErr: true,
		},
		{
			name: "invalid subdomain with special characters",
			network: &essmsgpb.JobSetExecutable_Network{
				Subdomain: "invalid_subdomain",
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateJobSetNetwork(tc.network, "work_unit.executable.jobset")
			if (err != nil) != tc.wantErr {
				t.Errorf("validateJobSetNetwork() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
func TestValidateTPUTopology(t *testing.T) {
	tests := []struct {
		name     string
		topology string
		wantErr  bool
	}{
		{name: "valid 2x2", topology: "2x2", wantErr: false},
		{name: "valid 2x2x4", topology: "2x2x4", wantErr: false},
		{name: "valid 8x8", topology: "8x8", wantErr: false},
		{name: "valid single dimension", topology: "4", wantErr: false},
		{name: "empty topology", topology: "", wantErr: true},
		{name: "invalid characters", topology: "abc", wantErr: true},
		{name: "negative dimension", topology: "-2x2", wantErr: true},
		{name: "zero dimension", topology: "0x4", wantErr: true},
		{name: "trailing x", topology: "2x", wantErr: true},
		{name: "leading x", topology: "x2", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateTPUTopology(tc.topology, "prefix")
			if (err != nil) != tc.wantErr {
				t.Errorf("validateTPUTopology(%q) error = %v, wantErr %v", tc.topology, err, tc.wantErr)
			}
		})
	}
}

func TestValidateJobSetCoordinator(t *testing.T) {
	jobs := map[string]*essmsgpb.KubernetesJob{
		"worker": {
			Name:     "worker",
			Replicas: 2,
		},
	}

	tests := []struct {
		name        string
		coordinator *essmsgpb.JobSetExecutable_Coordinator
		wantErr     bool
	}{
		{
			name:        "nil coordinator",
			coordinator: nil,
			wantErr:     false,
		},
		{
			name: "valid coordinator (default indexes)",
			coordinator: &essmsgpb.JobSetExecutable_Coordinator{
				ReplicatedJob: "worker",
			},
			wantErr: false,
		},
		{
			name: "valid coordinator (explicit indexes)",
			coordinator: &essmsgpb.JobSetExecutable_Coordinator{
				ReplicatedJob: "worker",
				JobIndex:      proto.Int32(1),
				PodIndex:      proto.Int32(0),
			},
			wantErr: false,
		},
		{
			name: "empty replicated_job",
			coordinator: &essmsgpb.JobSetExecutable_Coordinator{
				ReplicatedJob: "",
			},
			wantErr: true,
		},
		{
			name: "unknown replicated_job",
			coordinator: &essmsgpb.JobSetExecutable_Coordinator{
				ReplicatedJob: "non-existent-job",
			},
			wantErr: true,
		},
		{
			name: "negative job_index",
			coordinator: &essmsgpb.JobSetExecutable_Coordinator{
				ReplicatedJob: "worker",
				JobIndex:      proto.Int32(-1),
			},
			wantErr: true,
		},
		{
			name: "out-of-bounds job_index",
			coordinator: &essmsgpb.JobSetExecutable_Coordinator{
				ReplicatedJob: "worker",
				JobIndex:      proto.Int32(2),
			},
			wantErr: true,
		},
		{
			name: "negative pod_index",
			coordinator: &essmsgpb.JobSetExecutable_Coordinator{
				ReplicatedJob: "worker",
				PodIndex:      proto.Int32(-1),
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateJobSetCoordinator(tc.coordinator, jobs, "work_unit.executable.jobset")
			if (err != nil) != tc.wantErr {
				t.Errorf("validateJobSetCoordinator() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
