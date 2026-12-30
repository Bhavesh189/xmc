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
	"fmt"
	"regexp"
	"strconv"
	"strings"

	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/kubernetes/common/jobsetutil"
)

const (
	// maxQueueNameLen is the maximum allowed length of a queue name.
	maxQueueNameLen = 253
)

var (
	// jobNameRegex matches valid Kubernetes job names (RFC 1123 DNS Label).
	jobNameRegex = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	// labelNameRegex matches valid Kubernetes label values and label name segments.
	labelNameRegex = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-_.]*[a-zA-Z0-9])?$`)
	// dnsSubdomainRegex matches valid DNS subdomain names (RFC 1123).
	dnsSubdomainRegex = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
)

func validateJobSetExecutable(exec *essmsgpb.Executable, execPrefix string) error {
	if exec == nil {
		return fmt.Errorf("%s cannot be nil: %w", execPrefix, grpcerr.ErrInvalidArgument)
	}
	if exec.GetSchedulingConstraints() == nil {
		return fmt.Errorf("%s.scheduling_constraints cannot be nil: %w", execPrefix, grpcerr.ErrInvalidArgument)
	}
	if exec.GetJobset() == nil {
		return fmt.Errorf("%s.jobset cannot be nil: %w", execPrefix, grpcerr.ErrInvalidArgument)
	}
	jobset := exec.GetJobset()
	jobsetPrefix := execPrefix + ".jobset"
	if err := validateJobSetNetwork(jobset.GetNetwork(), jobsetPrefix); err != nil {
		return err
	}
	if err := validateJobSetSuccessPolicy(jobset.GetSuccessPolicy(), jobset.GetJobs(), jobsetPrefix); err != nil {
		return err
	}
	if len(jobset.Jobs) < 1 {
		return fmt.Errorf("%s.jobs cannot contain less than 1 job: %w", jobsetPrefix, grpcerr.ErrInvalidArgument)
	}
	if len(jobset.Jobs) > 8 {
		return fmt.Errorf("%s.jobs cannot contain more than 8 jobs: %w", jobsetPrefix, grpcerr.ErrInvalidArgument)
	}
	if err := validateJobSetJobs(jobset, jobsetPrefix); err != nil {
		return err
	}
	queueName := exec.GetSchedulingConstraints().GetQueueName()
	if queueName == "" {
		return fmt.Errorf("%s.scheduling_constraints.queue_name cannot be empty: %w", execPrefix, grpcerr.ErrInvalidArgument)
	}
	if len(queueName) > maxQueueNameLen {
		return fmt.Errorf("%s.scheduling_constraints.queue_name cannot be longer than %d characters: %w", execPrefix, maxQueueNameLen, grpcerr.ErrInvalidArgument)
	}
	return nil
}

func validateJobSetJobs(jobset *essmsgpb.JobSetExecutable, jobsetPrefix string) error {
	jobNames := make(map[string]bool)
	jobMap := make(map[string]*essmsgpb.KubernetesJob)
	jobsPrefix := jobsetPrefix + ".jobs"
	for _, job := range jobset.Jobs {
		if err := validateJobSpecAndMetadata(job, jobNames, jobsPrefix); err != nil {
			return err
		}
		jobNames[job.Name] = true
		jobMap[job.Name] = job
	}
	return validateJobSetCoordinator(jobset.GetCoordinator(), jobMap, jobsetPrefix)
}

func validateJobSpecAndMetadata(job *essmsgpb.KubernetesJob, jobNames map[string]bool, jobsPrefix string) error {
	if job.GetReplicas() < 1 {
		return fmt.Errorf("%s.replicas must be greater than 0: %w", jobsPrefix, grpcerr.ErrInvalidArgument)
	}
	if job.Spec == nil {
		return fmt.Errorf("%s.spec cannot be nil: %w", jobsPrefix, grpcerr.ErrInvalidArgument)
	}
	if job.Name == "" {
		return fmt.Errorf("%s.name cannot be empty: %w", jobsPrefix, grpcerr.ErrInvalidArgument)
	}
	if err := validateDNSLabel(job.Name, jobsPrefix+".name"); err != nil {
		return err
	}
	if jobNames[job.Name] {
		return fmt.Errorf("%s.name must be unique: %w", jobsPrefix, grpcerr.ErrInvalidArgument)
	}
	if err := validateJobDependencyOrder(job.GetDependencyOrder(), job.Name, jobNames, jobsPrefix); err != nil {
		return err
	}
	validVols, err := validateJobVolumes(job.GetVolumes(), jobsPrefix+".volumes")
	if err != nil {
		return err
	}
	if err := validateExecutableSpec(job.Spec, jobsPrefix+".spec", validVols); err != nil {
		return err
	}
	for i, sidecar := range job.GetSidecars() {
		prefix := fmt.Sprintf("%s.sidecars[%d]", jobsPrefix, i)
		if err := validateExecutableSpec(sidecar, prefix, validVols); err != nil {
			return err
		}
	}
	for i, initContainer := range job.GetInitContainers() {
		prefix := fmt.Sprintf("%s.init_containers[%d]", jobsPrefix, i)
		if err := validateExecutableSpec(initContainer, prefix, validVols); err != nil {
			return err
		}
	}
	if err := validateContainerNamesUnique(job, jobsPrefix); err != nil {
		return err
	}
	if err := validateNodeSelector(job, jobsPrefix); err != nil {
		return err
	}
	return validateJobSecurityAndDNS(job, jobsPrefix)
}

func validateJobSecurityAndDNS(job *essmsgpb.KubernetesJob, jobsPrefix string) error {
	if sa := job.GetServiceAccount(); sa != "" {
		if len(sa) > 253 {
			return fmt.Errorf("%s.service_account cannot be longer than 253 characters: %w", jobsPrefix, grpcerr.ErrInvalidArgument)
		}
		if !dnsSubdomainRegex.MatchString(sa) {
			return fmt.Errorf("%s.service_account %q must be a valid DNS subdomain (RFC 1123): %w", jobsPrefix, sa, grpcerr.ErrInvalidArgument)
		}
	}
	if pcn := job.GetPriorityClassName(); pcn != "" {
		if len(pcn) > 253 {
			return fmt.Errorf("%s.priority_class_name cannot be longer than 253 characters: %w", jobsPrefix, grpcerr.ErrInvalidArgument)
		}
		if !dnsSubdomainRegex.MatchString(pcn) {
			return fmt.Errorf("%s.priority_class_name %q must be a valid DNS subdomain (RFC 1123): %w", jobsPrefix, pcn, grpcerr.ErrInvalidArgument)
		}
	}
	if dp := job.GetDnsPolicy(); dp != "" {
		switch dp {
		case "ClusterFirst", "ClusterFirstWithHostNet", "Default", "None":
		default:
			return fmt.Errorf("%s.dns_policy %q must be one of ClusterFirst, ClusterFirstWithHostNet, Default, or None: %w", jobsPrefix, dp, grpcerr.ErrInvalidArgument)
		}
	}
	return nil
}

func validateJobDependencyOrder(dep *essmsgpb.KubernetesJob_DependencyOrder, jobName string, jobNames map[string]bool, jobsPrefix string) error {
	if dep == nil {
		return nil
	}
	if dep.GetJobName() == "" {
		return fmt.Errorf("%s.dependency_order.job_name cannot be empty: %w", jobsPrefix, grpcerr.ErrInvalidArgument)
	}
	if dep.GetJobName() == jobName {
		return fmt.Errorf("%s.dependency_order.job_name cannot be the same as the job name: %w", jobsPrefix, grpcerr.ErrInvalidArgument)
	}
	if !jobNames[dep.GetJobName()] {
		return fmt.Errorf("%s.dependency_order.job_name %q must be defined before the dependent job: %w", jobsPrefix, dep.GetJobName(), grpcerr.ErrInvalidArgument)
	}
	if dep.GetJobDependencyState() == essmsgpb.KubernetesJob_DependencyOrder_JOB_DEPENDENCY_STATE_UNSPECIFIED {
		return fmt.Errorf("%s.dependency_order.job_dependency_state cannot be unspecified: %w", jobsPrefix, grpcerr.ErrInvalidArgument)
	}
	return nil
}

func validateExecutableSpec(spec *essmsgpb.ExecutableSpec, prefix string, validVolumes ...map[string]bool) error {
	if spec == nil {
		return fmt.Errorf("%s cannot be nil: %w", prefix, grpcerr.ErrInvalidArgument)
	}
	if name := spec.GetName(); name != "" {
		if err := validateDNSLabel(name, prefix+".name"); err != nil {
			return err
		}
	}
	if spec.GetDockerImage() == "" {
		return fmt.Errorf("%s.docker_image cannot be empty: %w", prefix, grpcerr.ErrInvalidArgument)
	}
	if spec.GetResources() == nil || spec.GetResources().GetResources() == nil {
		return fmt.Errorf("%s.resources.resources cannot be nil: %w", prefix, grpcerr.ErrInvalidArgument)
	}
	var volMap map[string]bool
	if len(validVolumes) > 0 {
		volMap = validVolumes[0]
	}
	if err := validateVolumeMounts(spec.GetVolumeMounts(), prefix, volMap); err != nil {
		return err
	}
	return validateResourceSet(spec.GetResources(), prefix+".resources")
}

func validateResourceSet(res *essmsgpb.ResourceSet, prefix string) error {
	if cpu := res.GetCpuResources(); cpu != nil {
		if cpu.GetCpuMillicores() < 1 {
			return fmt.Errorf("%s.cpu_resources.cpu_millicores must be greater than 0: %w", prefix, grpcerr.ErrInvalidArgument)
		}
		if cpu.GetMemoryBytes() < 1 {
			return fmt.Errorf("%s.cpu_resources.memory_bytes must be greater than 0: %w", prefix, grpcerr.ErrInvalidArgument)
		}
	}
	if gpu := res.GetGpuResources(); gpu != nil {
		if gpu.GetType() == "" {
			return fmt.Errorf("%s.gpu_resources.type cannot be empty: %w", prefix, grpcerr.ErrInvalidArgument)
		}
		if gpu.GetCount() < 1 {
			return fmt.Errorf("%s.gpu_resources.count must be greater than 0: %w", prefix, grpcerr.ErrInvalidArgument)
		}
	}
	if tpu := res.GetTpuResources(); tpu != nil {
		if tpu.GetType() == "" {
			return fmt.Errorf("%s.tpu_resources.type cannot be empty: %w", prefix, grpcerr.ErrInvalidArgument)
		}
		if err := validateTPUTopology(tpu.GetTopology(), prefix); err != nil {
			return err
		}
	}
	return nil
}

// validateTPUTopology verifies that a TPU topology string has valid positive integer dimensions.
func validateTPUTopology(topology string, prefix string) error {
	if topology == "" {
		return fmt.Errorf("%s.tpu_resources.topology cannot be empty: %w", prefix, grpcerr.ErrInvalidArgument)
	}
	dims := strings.Split(topology, "x")
	for _, dim := range dims {
		val, err := strconv.Atoi(dim)
		if err != nil || val <= 0 {
			return fmt.Errorf("%s.tpu_resources.topology %q is invalid (each dimension must be a positive integer): %w", prefix, topology, grpcerr.ErrInvalidArgument)
		}
	}
	return nil
}

// validateNodeSelector validates all key-value pairs in a Kubernetes job's node_selector map.
func validateNodeSelector(job *essmsgpb.KubernetesJob, jobsPrefix string) error {
	for key, val := range job.GetNodeSelector() {
		if err := validateNodeSelectorLabel(key, val, jobsPrefix); err != nil {
			return err
		}
	}
	return nil
}

func validateNodeSelectorLabel(key, val, jobsPrefix string) error {
	if key == "" {
		return fmt.Errorf("%s.node_selector key cannot be empty: %w", jobsPrefix, grpcerr.ErrInvalidArgument)
	}
	if len(key) > 316 {
		return fmt.Errorf("%s.node_selector key %q exceeds maximum 316 characters: %w", jobsPrefix, key, grpcerr.ErrInvalidArgument)
	}
	if len(val) > 63 {
		return fmt.Errorf("%s.node_selector value %q for key %q exceeds 63 characters: %w", jobsPrefix, val, key, grpcerr.ErrInvalidArgument)
	}
	if val != "" && !labelNameRegex.MatchString(val) {
		return fmt.Errorf("%s.node_selector value %q for key %q must be a valid Kubernetes label value: %w", jobsPrefix, val, key, grpcerr.ErrInvalidArgument)
	}

	parts := strings.Split(key, "/")
	if len(parts) > 2 {
		return fmt.Errorf("%s.node_selector key %q cannot contain more than one slash: %w", jobsPrefix, key, grpcerr.ErrInvalidArgument)
	}

	name := key
	if len(parts) == 2 {
		prefix := parts[0]
		name = parts[1]
		if prefix == "" {
			return fmt.Errorf("%s.node_selector key %q prefix cannot be empty: %w", jobsPrefix, key, grpcerr.ErrInvalidArgument)
		}
		if len(prefix) > 253 {
			return fmt.Errorf("%s.node_selector key %q prefix exceeds 253 characters: %w", jobsPrefix, key, grpcerr.ErrInvalidArgument)
		}
		if !dnsSubdomainRegex.MatchString(prefix) {
			return fmt.Errorf("%s.node_selector key %q prefix must be a valid DNS subdomain: %w", jobsPrefix, key, grpcerr.ErrInvalidArgument)
		}
	}

	if name == "" {
		return fmt.Errorf("%s.node_selector key %q name segment cannot be empty: %w", jobsPrefix, key, grpcerr.ErrInvalidArgument)
	}
	if len(name) > 63 {
		return fmt.Errorf("%s.node_selector key %q name segment %q exceeds 63 characters: %w", jobsPrefix, key, name, grpcerr.ErrInvalidArgument)
	}
	if !labelNameRegex.MatchString(name) {
		return fmt.Errorf("%s.node_selector key %q name segment %q must be a valid Kubernetes label name: %w", jobsPrefix, key, name, grpcerr.ErrInvalidArgument)
	}
	return nil
}

func validateDNSLabel(name, desc string) error {
	if len(name) > 63 {
		return fmt.Errorf("%s %q cannot be longer than 63 characters: %w", desc, name, grpcerr.ErrInvalidArgument)
	}
	if !jobNameRegex.MatchString(name) {
		return fmt.Errorf("%s %q must be a valid DNS label (RFC 1123): %w", desc, name, grpcerr.ErrInvalidArgument)
	}
	return nil
}

func validateJobSetNetwork(net *essmsgpb.JobSetExecutable_Network, jobsetPrefix string) error {
	if net == nil {
		return nil
	}
	if sub := net.GetSubdomain(); sub != "" {
		if err := validateDNSLabel(sub, jobsetPrefix+".network.subdomain"); err != nil {
			return err
		}
	}
	return nil
}

func validateJobSetSuccessPolicy(policy *essmsgpb.JobSetExecutable_SuccessPolicy, jobs []*essmsgpb.KubernetesJob, jobsetPrefix string) error {
	if policy == nil {
		return nil
	}
	jobNames := make(map[string]bool, len(jobs))
	for _, j := range jobs {
		jobNames[j.GetName()] = true
	}
	for i, target := range policy.GetTargetReplicatedJobs() {
		if target == "" {
			return fmt.Errorf("%s.success_policy.target_replicated_jobs[%d] cannot be empty: %w", jobsetPrefix, i, grpcerr.ErrInvalidArgument)
		}
		if !jobNames[target] {
			return fmt.Errorf("%s.success_policy.target_replicated_jobs[%d] %q does not match any job in %s.jobs: %w", jobsetPrefix, i, target, jobsetPrefix, grpcerr.ErrInvalidArgument)
		}
	}
	return nil
}

func validateJobSetCoordinator(coord *essmsgpb.JobSetExecutable_Coordinator, jobs map[string]*essmsgpb.KubernetesJob, jobsetPrefix string) error {
	if coord == nil {
		return nil
	}
	if coord.GetReplicatedJob() == "" {
		return fmt.Errorf("%s.coordinator.replicated_job cannot be empty: %w", jobsetPrefix, grpcerr.ErrInvalidArgument)
	}
	job, ok := jobs[coord.GetReplicatedJob()]
	if !ok {
		return fmt.Errorf("%s.coordinator.replicated_job %q must match a valid job name in the JobSet: %w", jobsetPrefix, coord.GetReplicatedJob(), grpcerr.ErrInvalidArgument)
	}
	if coord.GetJobIndex() < 0 {
		return fmt.Errorf("%s.coordinator.job_index cannot be negative: %w", jobsetPrefix, grpcerr.ErrInvalidArgument)
	}
	if coord.GetJobIndex() >= job.GetReplicas() {
		return fmt.Errorf("%s.coordinator.job_index %d must be less than replicas (%d) for job %q: %w", jobsetPrefix, coord.GetJobIndex(), job.GetReplicas(), job.GetName(), grpcerr.ErrInvalidArgument)
	}
	if coord.GetPodIndex() < 0 {
		return fmt.Errorf("%s.coordinator.pod_index cannot be negative: %w", jobsetPrefix, grpcerr.ErrInvalidArgument)
	}
	return nil
}

func validateContainerName(names map[string]bool, name, containerType, jobsPrefix string) error {
	if err := validateDNSLabel(name, fmt.Sprintf("%s %s container name", jobsPrefix, containerType)); err != nil {
		return err
	}
	if names[name] {
		return fmt.Errorf("%s %s container name %q must be unique within the pod: %w", jobsPrefix, containerType, name, grpcerr.ErrInvalidArgument)
	}
	return nil
}

func validateContainerNamesUnique(job *essmsgpb.KubernetesJob, jobsPrefix string) error {
	names := make(map[string]bool)
	names[jobsetutil.PrimaryContainerName(job)] = true

	for i, sidecar := range job.GetSidecars() {
		name := jobsetutil.SidecarContainerName(job, sidecar, i)
		if err := validateContainerName(names, name, "sidecar", jobsPrefix); err != nil {
			return err
		}
		names[name] = true
	}
	for i, initContainer := range job.GetInitContainers() {
		name := jobsetutil.InitContainerName(job, initContainer, i)
		if err := validateContainerName(names, name, "init", jobsPrefix); err != nil {
			return err
		}
		names[name] = true
	}
	return nil
}
