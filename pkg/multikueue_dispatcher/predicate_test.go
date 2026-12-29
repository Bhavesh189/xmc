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
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/event"
	kueuev1beta2 "sigs.k8s.io/kueue/apis/kueue/v1beta2"
)

func TestWorkloadPredicateLifecycleEvents(t *testing.T) {
	pred := workloadPredicate()
	wl := eligibleWorkload("wl")
	if !pred.Create(event.CreateEvent{Object: wl}) {
		t.Error("Create() = false, want true")
	}
	if !pred.Delete(event.DeleteEvent{Object: wl}) {
		t.Error("Delete() = false, want true")
	}
	if pred.Generic(event.GenericEvent{Object: wl}) {
		t.Error("Generic() = true, want false")
	}
}

func TestWorkloadPredicateUpdateInvalidObjects(t *testing.T) {
	pred := workloadPredicate()
	wl := eligibleWorkload("wl")
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p"}}
	var typedNil *kueuev1beta2.Workload

	for _, tc := range []struct {
		name string
		ev   event.UpdateEvent
	}{
		{name: "nil old", ev: event.UpdateEvent{ObjectNew: wl}},
		{name: "nil new", ev: event.UpdateEvent{ObjectOld: wl}},
		{name: "typed nil old", ev: event.UpdateEvent{ObjectOld: typedNil, ObjectNew: wl}},
		{name: "typed nil new", ev: event.UpdateEvent{ObjectOld: wl, ObjectNew: typedNil}},
		{name: "non-workload old", ev: event.UpdateEvent{ObjectOld: pod, ObjectNew: wl}},
		{name: "non-workload new", ev: event.UpdateEvent{ObjectOld: wl, ObjectNew: pod}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if pred.Update(tc.ev) {
				t.Error("Update() = true, want false")
			}
		})
	}
}

func TestWorkloadPredicateUpdate(t *testing.T) {
	pred := workloadPredicate()
	tBool, fBool := true, false
	now := metav1.Now()
	later := metav1.NewTime(now.Add(time.Minute))
	c1, c2, empty := "c1", "c2", ""
	count := int32(1)

	base := func() *kueuev1beta2.Workload {
		w := eligibleWorkload("wl")
		w.Annotations = map[string]string{
			"multikueue-dispatcher.xmc.google.com/state": `{"nominatedClusters":["c1"]}`,
		}
		w.Status.Conditions[0].LastTransitionTime = now
		w.Status.Conditions[0].Reason = "QuotaReserved"
		w.Status.Conditions[0].Message = "reserved"
		w.Status.AdmissionChecks = []kueuev1beta2.AdmissionCheckState{
			{Name: "mk-ac", State: kueuev1beta2.CheckStatePending, LastTransitionTime: now, Message: "waiting"},
			{Name: "other", State: kueuev1beta2.CheckStateReady, LastTransitionTime: now, Message: "ok"},
		}
		return w
	}

	tests := []struct {
		name      string
		mutateOld func(*kueuev1beta2.Workload)
		mutateNew func(*kueuev1beta2.Workload)
		want      bool
	}{
		// Dispatcher-relevant changes.
		{name: "deletion timestamp set", mutateNew: func(w *kueuev1beta2.Workload) { w.DeletionTimestamp = &now }, want: true},
		{name: "spec active nil to false", mutateNew: func(w *kueuev1beta2.Workload) { w.Spec.Active = &fBool }, want: true},
		{name: "spec active false to true", mutateOld: func(w *kueuev1beta2.Workload) { w.Spec.Active = &fBool }, mutateNew: func(w *kueuev1beta2.Workload) { w.Spec.Active = &tBool }, want: true},
		{name: "spec queueName changed", mutateNew: func(w *kueuev1beta2.Workload) { w.Spec.QueueName = "lq-2" }, want: true},
		{name: "status clusterName set", mutateNew: func(w *kueuev1beta2.Workload) { w.Status.ClusterName = &c1 }, want: true},
		{name: "status clusterName changed", mutateOld: func(w *kueuev1beta2.Workload) { w.Status.ClusterName = &c1 }, mutateNew: func(w *kueuev1beta2.Workload) { w.Status.ClusterName = &c2 }, want: true},
		{name: "status clusterName cleared", mutateOld: func(w *kueuev1beta2.Workload) { w.Status.ClusterName = &c1 }, want: true},
		{name: "nominated clusters changed", mutateNew: func(w *kueuev1beta2.Workload) { w.Status.NominatedClusterNames = []string{"c1"} }, want: true},
		{name: "quota reserved status changed", mutateNew: func(w *kueuev1beta2.Workload) { w.Status.Conditions[0].Status = metav1.ConditionFalse }, want: true},
		{name: "evicted condition added", mutateNew: func(w *kueuev1beta2.Workload) {
			w.Status.Conditions = append(w.Status.Conditions, metav1.Condition{Type: kueuev1beta2.WorkloadEvicted, Status: metav1.ConditionTrue})
		}, want: true},
		{name: "finished condition added", mutateNew: func(w *kueuev1beta2.Workload) {
			w.Status.Conditions = append(w.Status.Conditions, metav1.Condition{Type: kueuev1beta2.WorkloadFinished, Status: metav1.ConditionTrue})
		}, want: true},
		{name: "admission check state changed", mutateNew: func(w *kueuev1beta2.Workload) { w.Status.AdmissionChecks[0].State = kueuev1beta2.CheckStateRejected }, want: true},
		{name: "admission check added", mutateNew: func(w *kueuev1beta2.Workload) {
			w.Status.AdmissionChecks = append(w.Status.AdmissionChecks, kueuev1beta2.AdmissionCheckState{Name: "extra", State: kueuev1beta2.CheckStatePending})
		}, want: true},
		{name: "admission check name changed", mutateNew: func(w *kueuev1beta2.Workload) { w.Status.AdmissionChecks[1].Name = "renamed" }, want: true},
		{name: "slice replacement annotation added", mutateNew: func(w *kueuev1beta2.Workload) { w.Annotations[workloadSliceReplacementForAnnotation] = "prev" }, want: true},
		{name: "component index annotation added empty", mutateNew: func(w *kueuev1beta2.Workload) { w.Annotations[componentWorkloadIndexAnnotation] = "" }, want: true},
		{name: "component index annotation changed", mutateOld: func(w *kueuev1beta2.Workload) { w.Annotations[componentWorkloadIndexAnnotation] = "0" }, mutateNew: func(w *kueuev1beta2.Workload) { w.Annotations[componentWorkloadIndexAnnotation] = "1" }, want: true},
		{name: "job owner gvk annotation added", mutateNew: func(w *kueuev1beta2.Workload) { w.Annotations[jobOwnerGVKAnnotation] = "apps/v1, Kind=StatefulSet" }, want: true},

		// Ignored noise updates.
		{name: "identical workload resync", want: false},
		{name: "self-induced state annotation write", mutateNew: func(w *kueuev1beta2.Workload) {
			w.Annotations["multikueue-dispatcher.xmc.google.com/state"] = `{"nominatedClusters":["c1","c2"]}`
			w.Annotations["other.example.io/note"] = "ignored"
			w.ResourceVersion = "42"
		}, want: false},
		{name: "requeue state updated", mutateNew: func(w *kueuev1beta2.Workload) {
			w.Status.RequeueState = &kueuev1beta2.RequeueState{Count: &count, RequeueAt: &later}
		}, want: false},
		{name: "spec active nil equivalent to true", mutateNew: func(w *kueuev1beta2.Workload) { w.Spec.Active = &tBool }, want: false},
		{name: "clusterName nil equivalent to empty", mutateNew: func(w *kueuev1beta2.Workload) { w.Status.ClusterName = &empty }, want: false},
		{name: "nominated clusters nil equivalent to empty slice", mutateNew: func(w *kueuev1beta2.Workload) { w.Status.NominatedClusterNames = []string{} }, want: false},
		{name: "condition message reason and timestamp only", mutateNew: func(w *kueuev1beta2.Workload) {
			w.Status.Conditions[0].LastTransitionTime = later
			w.Status.Conditions[0].Reason = "StillReserved"
			w.Status.Conditions[0].Message = "updated message"
		}, want: false},
		{name: "unrelated condition status changed", mutateNew: func(w *kueuev1beta2.Workload) {
			w.Status.Conditions = append(w.Status.Conditions, metav1.Condition{Type: kueuev1beta2.WorkloadPodsReady, Status: metav1.ConditionTrue})
		}, want: false},
		{name: "admission check message timestamp and order only", mutateNew: func(w *kueuev1beta2.Workload) {
			w.Status.AdmissionChecks[0].Message = "new msg"
			w.Status.AdmissionChecks[0].LastTransitionTime = later
			w.Status.AdmissionChecks[0], w.Status.AdmissionChecks[1] = w.Status.AdmissionChecks[1], w.Status.AdmissionChecks[0]
		}, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oldWL, newWL := base(), base()
			if tc.mutateOld != nil {
				tc.mutateOld(oldWL)
			}
			if tc.mutateNew != nil {
				tc.mutateNew(newWL)
			}
			if got := pred.Update(event.UpdateEvent{ObjectOld: oldWL, ObjectNew: newWL}); got != tc.want {
				t.Errorf("Update() = %v, want %v", got, tc.want)
			}
		})
	}
}
