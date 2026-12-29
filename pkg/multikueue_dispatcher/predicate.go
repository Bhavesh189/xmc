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

package multikueue_dispatcher

import (
	"slices"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	kueuev1beta2 "sigs.k8s.io/kueue/apis/kueue/v1beta2"
)

var relevantWorkloadConditions = [...]string{
	kueuev1beta2.WorkloadQuotaReserved,
	kueuev1beta2.WorkloadEvicted,
	kueuev1beta2.WorkloadFinished,
}

var relevantGuard5Annotations = [...]string{
	workloadSliceReplacementForAnnotation,
	componentWorkloadIndexAnnotation,
	jobOwnerGVKAnnotation,
}

func workloadPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return true },
		DeleteFunc:  func(event.DeleteEvent) bool { return true },
		GenericFunc: func(event.GenericEvent) bool { return false },
		UpdateFunc:  workloadUpdateRelevant,
	}
}

func workloadUpdateRelevant(e event.UpdateEvent) bool {
	oldWL, oldOK := e.ObjectOld.(*kueuev1beta2.Workload)
	newWL, newOK := e.ObjectNew.(*kueuev1beta2.Workload)
	if !oldOK || !newOK || oldWL == nil || newWL == nil {
		return false
	}
	if oldWL.DeletionTimestamp.IsZero() != newWL.DeletionTimestamp.IsZero() ||
		workloadActive(oldWL) != workloadActive(newWL) ||
		oldWL.Spec.QueueName != newWL.Spec.QueueName ||
		assignedClusterName(oldWL) != assignedClusterName(newWL) ||
		!slices.Equal(oldWL.Status.NominatedClusterNames, newWL.Status.NominatedClusterNames) {
		return true
	}
	return relevantConditionsChanged(oldWL.Status.Conditions, newWL.Status.Conditions) ||
		admissionChecksChanged(oldWL.Status.AdmissionChecks, newWL.Status.AdmissionChecks) ||
		guard5AnnotationsChanged(oldWL.Annotations, newWL.Annotations)
}

func workloadActive(wl *kueuev1beta2.Workload) bool {
	return wl.Spec.Active == nil || *wl.Spec.Active
}

func assignedClusterName(wl *kueuev1beta2.Workload) string {
	if wl.Status.ClusterName == nil {
		return ""
	}
	return *wl.Status.ClusterName
}

func relevantConditionsChanged(oldConds, newConds []metav1.Condition) bool {
	for _, condType := range relevantWorkloadConditions {
		if conditionStatus(oldConds, condType) != conditionStatus(newConds, condType) {
			return true
		}
	}
	return false
}

func conditionStatus(conds []metav1.Condition, condType string) metav1.ConditionStatus {
	if c := meta.FindStatusCondition(conds, condType); c != nil {
		return c.Status
	}
	return ""
}

func admissionChecksChanged(oldChecks, newChecks []kueuev1beta2.AdmissionCheckState) bool {
	if len(oldChecks) != len(newChecks) {
		return true
	}
	for _, c := range oldChecks {
		if countCheckState(oldChecks, c.Name, c.State) != countCheckState(newChecks, c.Name, c.State) {
			return true
		}
	}
	return false
}

func countCheckState(checks []kueuev1beta2.AdmissionCheckState, name kueuev1beta2.AdmissionCheckReference, state kueuev1beta2.CheckState) int {
	n := 0
	for _, c := range checks {
		if c.Name == name && c.State == state {
			n++
		}
	}
	return n
}

func guard5AnnotationsChanged(oldAnn, newAnn map[string]string) bool {
	for _, key := range relevantGuard5Annotations {
		oldVal, oldOK := oldAnn[key]
		newVal, newOK := newAnn[key]
		if oldOK != newOK || oldVal != newVal {
			return true
		}
	}
	return false
}
