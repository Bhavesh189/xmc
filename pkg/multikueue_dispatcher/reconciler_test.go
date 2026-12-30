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
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/google/go-cmp/cmp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	toolscache "k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	kueuev1beta2 "sigs.k8s.io/kueue/apis/kueue/v1beta2"
)

type syncedRegistration struct {
	toolscache.ResourceEventHandlerRegistration
}

func (syncedRegistration) HasSynced() bool { return true }

type recordingInformer struct {
	cache.Informer
	handlers chan toolscache.ResourceEventHandler
}

func (i *recordingInformer) AddEventHandlerWithOptions(h toolscache.ResourceEventHandler, _ toolscache.HandlerOptions) (toolscache.ResourceEventHandlerRegistration, error) {
	i.handlers <- h
	return syncedRegistration{}, nil
}

type recordingCache struct {
	cache.Cache
	mu               sync.Mutex
	informerTypes    []string
	blockUntilSynced []*bool
	informerErr      error
	workloadInformer *recordingInformer
}

func (c *recordingCache) GetInformer(_ context.Context, obj client.Object, opts ...cache.InformerGetOption) (cache.Informer, error) {
	o := &cache.InformerGetOptions{}
	for _, opt := range opts {
		opt(o)
	}
	c.mu.Lock()
	c.informerTypes = append(c.informerTypes, fmt.Sprintf("%T", obj))
	c.blockUntilSynced = append(c.blockUntilSynced, o.BlockUntilSynced)
	inf, err := c.workloadInformer, c.informerErr
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return inf, nil
}

func (*recordingCache) WaitForCacheSync(context.Context) bool { return true }

type recordingFieldIndexer struct {
	objTypes     []string
	fields       []string
	extractFuncs []client.IndexerFunc
	indexErr     error
}

func (f *recordingFieldIndexer) IndexField(_ context.Context, obj client.Object, field string, extract client.IndexerFunc) error {
	f.objTypes = append(f.objTypes, fmt.Sprintf("%T", obj))
	f.fields = append(f.fields, field)
	f.extractFuncs = append(f.extractFuncs, extract)
	return f.indexErr
}

type getObserverClient struct {
	client.Client
	gets chan types.NamespacedName
}

func (c *getObserverClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	select {
	case c.gets <- key:
	default:
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

type reconcilerTestManager struct {
	manager.Manager
	scheme    *runtime.Scheme
	cl        client.Client
	cache     *recordingCache
	indexer   *recordingFieldIndexer
	recorder  events.EventRecorder
	runnables []manager.Runnable
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := errors.Join(corev1.AddToScheme(s), kueuev1beta2.AddToScheme(s)); err != nil {
		t.Fatalf("add to scheme: %v", err)
	}
	return s
}

func newTestManager(t *testing.T) *reconcilerTestManager {
	t.Helper()
	s := testScheme(t)
	return &reconcilerTestManager{
		scheme:   s,
		cl:       fake.NewClientBuilder().WithScheme(s).Build(),
		cache:    &recordingCache{workloadInformer: &recordingInformer{handlers: make(chan toolscache.ResourceEventHandler, 1)}},
		indexer:  &recordingFieldIndexer{},
		recorder: events.NewFakeRecorder(8),
	}
}

func (m *reconcilerTestManager) GetScheme() *runtime.Scheme                     { return m.scheme }
func (m *reconcilerTestManager) GetClient() client.Client                       { return m.cl }
func (m *reconcilerTestManager) GetEventRecorder(_ string) events.EventRecorder { return m.recorder }
func (m *reconcilerTestManager) GetLogger() logr.Logger                         { return logr.Discard() }
func (m *reconcilerTestManager) Add(r manager.Runnable) error {
	m.runnables = append(m.runnables, r)
	return nil
}
func (m *reconcilerTestManager) GetCache() cache.Cache {
	if m.cache == nil {
		return nil
	}
	return m.cache
}
func (m *reconcilerTestManager) GetFieldIndexer() client.FieldIndexer {
	if m.indexer == nil {
		return nil
	}
	return m.indexer
}
func (m *reconcilerTestManager) GetControllerOptions() config.Controller {
	skip := true
	return config.Controller{SkipNameValidation: &skip}
}

type fakeCollaborators struct {
	byCluster map[string]WorkerSnapshot
	snapErrs  map[string]error
	snapCalls []string
	accKeys   []string
	patches   [][]string
	saved     []WorkloadState
	reserved  []string
	demands   []corev1.ResourceList
	released  []types.NamespacedName
	trace     []string
	loadErr   error
	saveErr   error
	patchErr  error
}

func healthySnapshot() WorkerSnapshot {
	return WorkerSnapshot{
		LocalQueue:   QueueStatus{Exists: true, StopPolicy: kueuev1beta2.None, Active: true},
		ClusterQueue: QueueStatus{Exists: true, StopPolicy: kueuev1beta2.None, Active: true},
	}
}

func (f *fakeCollaborators) Snapshot(_ context.Context, cluster, _, _, accKey string) (WorkerSnapshot, error) {
	f.snapCalls, f.accKeys = append(f.snapCalls, cluster), append(f.accKeys, accKey)
	if err := f.snapErrs[cluster]; err != nil {
		return WorkerSnapshot{}, err
	}
	if snap, ok := f.byCluster[cluster]; ok {
		return snap, nil
	}
	return healthySnapshot(), nil
}

func (f *fakeCollaborators) PatchNominatedClusters(_ context.Context, _ *kueuev1beta2.Workload, clusters []string) error {
	f.trace = append(f.trace, "patch")
	if f.patchErr != nil {
		return f.patchErr
	}
	f.patches = append(f.patches, append([]string(nil), clusters...))
	return nil
}

func (f *fakeCollaborators) Load(*kueuev1beta2.Workload) (WorkloadState, error) {
	return WorkloadState{}, f.loadErr
}

func (f *fakeCollaborators) Save(_ context.Context, _ *kueuev1beta2.Workload, st WorkloadState) error {
	f.trace = append(f.trace, "save")
	if f.saveErr != nil {
		return f.saveErr
	}
	f.saved = append(f.saved, st)
	return nil
}

func (f *fakeCollaborators) Reserve(key types.NamespacedName, cluster string, demand corev1.ResourceList) {
	f.reserved, f.demands = append(f.reserved, fmt.Sprintf("%s->%s", key, cluster)), append(f.demands, demand)
}

func (f *fakeCollaborators) Release(key types.NamespacedName) { f.released = append(f.released, key) }

type errClient struct {
	client.Client
	failKey types.NamespacedName
	err     error
	listErr error
}

func (e *errClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if key == e.failKey {
		return e.err
	}
	return e.Client.Get(ctx, key, obj, opts...)
}

func (e *errClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if e.listErr != nil {
		return e.listErr
	}
	return e.Client.List(ctx, list, opts...)
}

type testHarness struct {
	cfg      Config
	cl       client.Client
	collab   *fakeCollaborators
	recorder *events.FakeRecorder
	logs     bytes.Buffer
	now      time.Time
}

func newTestHarness(t *testing.T, objs ...client.Object) *testHarness {
	t.Helper()
	return &testHarness{
		cfg: defaultTestConfig(t),
		cl: fake.NewClientBuilder().
			WithScheme(testScheme(t)).
			WithIndex(&kueuev1beta2.Workload{}, WorkloadOwnerUIDIndex, ExtractWorkloadOwnerUIDs).
			WithObjects(objs...).
			Build(),
		collab:   &fakeCollaborators{byCluster: map[string]WorkerSnapshot{}, snapErrs: map[string]error{}},
		recorder: events.NewFakeRecorder(8),
		now:      time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
	}
}

func (h *testHarness) params(t *testing.T) ReconcilerParams {
	t.Helper()
	return ReconcilerParams{
		Config: h.cfg, Client: h.cl, Recorder: h.recorder, Now: func() time.Time { return h.now },
		Collaborators: Collaborators{Snapshots: h.collab, Patcher: h.collab, StateStore: h.collab, Ledger: h.collab, Logger: slog.New(slog.NewTextHandler(&h.logs, nil))},
	}
}

func (h *testHarness) reconciler(t *testing.T) *Reconciler {
	t.Helper()
	rec, err := NewReconciler(h.params(t))
	if err != nil {
		t.Fatalf("NewReconciler() error = %v", err)
	}
	return rec
}

func eligibleWorkload(name string) *kueuev1beta2.Workload {
	return &kueuev1beta2.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
		Spec:       kueuev1beta2.WorkloadSpec{QueueName: "lq"},
		Status: kueuev1beta2.WorkloadStatus{
			Conditions:      []metav1.Condition{{Type: kueuev1beta2.WorkloadQuotaReserved, Status: metav1.ConditionTrue}},
			AdmissionChecks: []kueuev1beta2.AdmissionCheckState{{Name: "mk-ac", State: kueuev1beta2.CheckStatePending}},
		},
	}
}

func mkCheck(name, cfgName string) *kueuev1beta2.AdmissionCheck {
	ac := &kueuev1beta2.AdmissionCheck{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: kueuev1beta2.AdmissionCheckSpec{ControllerName: kueuev1beta2.MultiKueueControllerName}}
	if cfgName != "" {
		ac.Spec.Parameters = &kueuev1beta2.AdmissionCheckParametersReference{APIGroup: kueuev1beta2.GroupVersion.Group, Kind: multiKueueConfigKind, Name: cfgName}
	}
	return ac
}

func mkConfig(name string, clusters ...string) *kueuev1beta2.MultiKueueConfig {
	return &kueuev1beta2.MultiKueueConfig{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: kueuev1beta2.MultiKueueConfigSpec{Clusters: clusters}}
}

func mkCluster(name string, active bool, labels map[string]string) *kueuev1beta2.MultiKueueCluster {
	st := metav1.ConditionFalse
	if active {
		st = metav1.ConditionTrue
	}
	return &kueuev1beta2.MultiKueueCluster{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Status:     kueuev1beta2.MultiKueueClusterStatus{Conditions: []metav1.Condition{{Type: kueuev1beta2.MultiKueueClusterActive, Status: st}}},
	}
}

func TestNewReconcilerValidation(t *testing.T) {
	h := newTestHarness(t)
	valid := h.params(t)
	valid.Logger, valid.Now = nil, nil
	valid.Config.AnnotationPrefix = " " + valid.Config.AnnotationPrefix + " "
	valid.Config.DispatcherName = " " + valid.Config.DispatcherName + " "
	rec, err := NewReconciler(valid)
	if err != nil {
		t.Fatalf("NewReconciler(valid) error = %v", err)
	}
	if rec.p.Logger == nil || rec.p.Now == nil || strings.Contains(rec.p.Config.AnnotationPrefix, " ") || strings.Contains(rec.p.Config.DispatcherName, " ") {
		t.Fatalf("defaults/trim not applied: %+v", rec.p)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*ReconcilerParams)
	}{
		{"invalid config", func(p *ReconcilerParams) { p.Config.OrderingMode = "bad" }},
		{"nil client", func(p *ReconcilerParams) { p.Client = nil }},
		{"nil snapshots", func(p *ReconcilerParams) { p.Snapshots = nil }},
		{"nil patcher", func(p *ReconcilerParams) { p.Patcher = nil }},
		{"nil stateStore", func(p *ReconcilerParams) { p.StateStore = nil }},
		{"nil ledger", func(p *ReconcilerParams) { p.Ledger = nil }},
		{"nil recorder", func(p *ReconcilerParams) { p.Recorder = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := h.params(t)
			tc.mutate(&p)
			if _, err := NewReconciler(p); err == nil {
				t.Fatal("NewReconciler() = nil, want error")
			}
		})
	}
}

func TestExtractWorkloadOwnerUIDs(t *testing.T) {
	var typedNil *kueuev1beta2.Workload
	tests := []struct {
		name string
		obj  client.Object
		want []string
	}{
		{name: "non-workload", obj: &corev1.Pod{}},
		{name: "typed nil workload", obj: typedNil},
		{name: "no owner references", obj: &kueuev1beta2.Workload{}},
		{name: "deduplicates and ignores empty UIDs", obj: &kueuev1beta2.Workload{
			ObjectMeta: metav1.ObjectMeta{OwnerReferences: []metav1.OwnerReference{
				{UID: ""}, {UID: "uid-1"}, {UID: "uid-1"}, {UID: "uid-2"},
			}},
		}, want: []string{"uid-1", "uid-2"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if diff := cmp.Diff(tc.want, ExtractWorkloadOwnerUIDs(tc.obj)); diff != "" {
				t.Errorf("ExtractWorkloadOwnerUIDs() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestSetupWithManager(t *testing.T) {
	rec := newTestHarness(t).reconciler(t)
	if err := (*Reconciler)(nil).SetupWithManager(context.Background(), newTestManager(t)); err == nil {
		t.Fatal("nil receiver: want error")
	}
	if err := rec.SetupWithManager(context.Background(), nil); err == nil {
		t.Fatal("nil manager: want error")
	}
	if err := rec.SetupWithManager(context.Background(), &reconcilerTestManager{}); err == nil {
		t.Fatal("nil cache: want error")
	}
	noIndexerMgr := newTestManager(t)
	noIndexerMgr.indexer = nil
	if err := rec.SetupWithManager(context.Background(), noIndexerMgr); err == nil {
		t.Fatal("nil field indexer: want error")
	}
	indexErrMgr := newTestManager(t)
	indexErrMgr.indexer.indexErr = errors.New("index failed")
	if err := rec.SetupWithManager(context.Background(), indexErrMgr); err == nil {
		t.Fatal("field indexer error: want error")
	}
	errMgr := newTestManager(t)
	errMgr.cache.informerErr = errors.New("rbac denied")
	if err := rec.SetupWithManager(context.Background(), errMgr); err == nil {
		t.Fatal("informer error: want error")
	}
	h := newTestHarness(t)
	gets := make(chan types.NamespacedName, 4)
	h.cl = &getObserverClient{Client: h.cl, gets: gets}
	obsRec := h.reconciler(t)
	mgr := newTestManager(t)
	if err := obsRec.SetupWithManager(context.Background(), mgr); err != nil {
		t.Fatalf("SetupWithManager() error = %v", err)
	}
	if len(mgr.runnables) != 1 {
		t.Fatalf("runnables = %d, want 1", len(mgr.runnables))
	}
	if diff := cmp.Diff([]string{"*v1beta2.Workload"}, mgr.indexer.objTypes); diff != "" {
		t.Errorf("indexed objTypes mismatch (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{WorkloadOwnerUIDIndex}, mgr.indexer.fields); diff != "" {
		t.Errorf("indexed fields mismatch (-want +got):\n%s", diff)
	}
	if len(mgr.indexer.extractFuncs) != 1 || mgr.indexer.extractFuncs[0] == nil {
		t.Fatalf("extractFuncs = %v, want 1 non-nil extractor", mgr.indexer.extractFuncs)
	}
	sampleWL := &kueuev1beta2.Workload{ObjectMeta: metav1.ObjectMeta{OwnerReferences: []metav1.OwnerReference{{UID: ""}, {UID: "uid-1"}, {UID: "uid-1"}, {UID: "uid-2"}}}}
	if diff := cmp.Diff([]string{"uid-1", "uid-2"}, mgr.indexer.extractFuncs[0](sampleWL)); diff != "" {
		t.Errorf("registered IndexerFunc output mismatch (-want +got):\n%s", diff)
	}
	wantInformers := []string{"*v1beta2.AdmissionCheck", "*v1beta2.MultiKueueConfig", "*v1beta2.MultiKueueCluster"}
	if diff := cmp.Diff(wantInformers, mgr.cache.informerTypes); diff != "" {
		t.Errorf("informers mismatch (-want +got):\n%s", diff)
	}
	for i, b := range mgr.cache.blockUntilSynced {
		if b == nil || *b {
			t.Errorf("informer[%d] BlockUntilSynced = %v, want false", i, b)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	startErr := make(chan error, 1)
	go func() { startErr <- mgr.runnables[0].Start(ctx) }()
	var handler toolscache.ResourceEventHandler
	select {
	case handler = <-mgr.cache.workloadInformer.handlers:
	case <-ctx.Done():
		t.Fatal("timed out waiting for Workload event handler registration")
	}
	noiseOld := eligibleWorkload("noise-wl")
	noiseNew := noiseOld.DeepCopy()
	noiseNew.Annotations = map[string]string{defaultTestConfig(t).AnnotationPrefix + "/state": `{"nominatedClusters":["c1"]}`}
	handler.OnUpdate(noiseOld, noiseNew)

	relOld := eligibleWorkload("relevant-wl")
	relNew := relOld.DeepCopy()
	relNew.Spec.QueueName = "lq-2"
	handler.OnUpdate(relOld, relNew)

	select {
	case got := <-gets:
		if want := (types.NamespacedName{Namespace: "ns", Name: "relevant-wl"}); got != want {
			t.Errorf("first reconciled workload = %s, want %s (irrelevant update was not filtered)", got, want)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for relevant Workload reconcile")
	}
	cancel()
	if err := <-startErr; err != nil {
		t.Errorf("controller Start() error = %v", err)
	}
}

func TestReconcileGuards(t *testing.T) {
	cfg := defaultTestConfig(t)
	requeue := reconcile.Result{RequeueAfter: cfg.WorkloadRetryDelay}
	fBool, now, cluster := false, metav1.Now(), "worker-1"
	otherAC := &kueuev1beta2.AdmissionCheck{ObjectMeta: metav1.ObjectMeta{Name: "other"}, Spec: kueuev1beta2.AdmissionCheckSpec{ControllerName: "example.io/other"}}

	tests := []struct {
		name        string
		noWL        bool
		mutateWL    func(*kueuev1beta2.Workload)
		extra       []client.Object
		stale       bool
		wantRes     reconcile.Result
		wantRelease bool
		wantPatch   [][]string
	}{
		{name: "not found releases ledger", noWL: true, wantRelease: true},
		{name: "deleting releases ledger", mutateWL: func(w *kueuev1beta2.Workload) { w.DeletionTimestamp, w.Finalizers = &now, []string{"x"} }, wantRelease: true},
		{name: "inactive releases ledger", mutateWL: func(w *kueuev1beta2.Workload) { w.Spec.Active = &fBool }, wantRelease: true},
		{name: "finished releases ledger", mutateWL: func(w *kueuev1beta2.Workload) {
			w.Status.Conditions = append(w.Status.Conditions, metav1.Condition{Type: kueuev1beta2.WorkloadFinished, Status: metav1.ConditionTrue})
		}, wantRelease: true},
		{name: "admitted releases ledger", mutateWL: func(w *kueuev1beta2.Workload) { w.Status.ClusterName = &cluster }, wantRelease: true},
		{name: "missing quota reserved releases ledger", mutateWL: func(w *kueuev1beta2.Workload) { w.Status.Conditions = nil }, wantRelease: true},
		{name: "evicted releases ledger", mutateWL: func(w *kueuev1beta2.Workload) {
			w.Status.Conditions = append(w.Status.Conditions, metav1.Condition{Type: kueuev1beta2.WorkloadEvicted, Status: metav1.ConditionTrue})
		}, wantRelease: true},
		{name: "existing nomination is idempotent no-op", mutateWL: func(w *kueuev1beta2.Workload) { w.Status.NominatedClusterNames = []string{"c1"} }, extra: []client.Object{mkCheck("mk-ac", "mk-cfg")}},
		{name: "guard 4 releases ledger on rejected multikueue check with existing nomination", mutateWL: func(w *kueuev1beta2.Workload) {
			w.Status.NominatedClusterNames = []string{"c1"}
			w.Status.AdmissionChecks[0].State = kueuev1beta2.CheckStateRejected
		}, extra: []client.Object{mkCheck("mk-ac", "mk-cfg")}, wantRelease: true},
		{name: "guard 4 releases ledger on ready multikueue check", mutateWL: func(w *kueuev1beta2.Workload) { w.Status.AdmissionChecks[0].State = kueuev1beta2.CheckStateReady }, extra: []client.Object{mkCheck("mk-ac", "mk-cfg")}, wantRelease: true},
		{name: "guard 4 releases ledger and requeues on missing admission check", wantRes: requeue, wantRelease: true},
		{name: "guard 4 releases ledger on pending non-multikueue check", mutateWL: func(w *kueuev1beta2.Workload) {
			w.Status.AdmissionChecks = append(w.Status.AdmissionChecks, kueuev1beta2.AdmissionCheckState{Name: "other", State: kueuev1beta2.CheckStatePending})
		}, extra: []client.Object{mkCheck("mk-ac", "mk-cfg"), otherAC}, wantRelease: true},
		{name: "guard 4 releases ledger on duplicate multikueue check", mutateWL: func(w *kueuev1beta2.Workload) {
			w.Status.AdmissionChecks = append(w.Status.AdmissionChecks, kueuev1beta2.AdmissionCheckState{Name: "mk-ac-2", State: kueuev1beta2.CheckStatePending})
		}, extra: []client.Object{mkCheck("mk-ac", "mk-cfg"), mkCheck("mk-ac-2", "mk-cfg")}, wantRelease: true},
		{name: "guard 4 proceeds when non-multikueue check ready", mutateWL: func(w *kueuev1beta2.Workload) {
			w.Status.AdmissionChecks = append(w.Status.AdmissionChecks, kueuev1beta2.AdmissionCheckState{Name: "other", State: kueuev1beta2.CheckStateReady})
		}, extra: []client.Object{mkCheck("mk-ac", "mk-cfg"), otherAC, mkConfig("mk-cfg", "c1"), mkCluster("c1", true, nil)}, wantPatch: [][]string{{"c1"}}},
		{name: "guard 6 requeues when check parameters missing", extra: []client.Object{mkCheck("mk-ac", "")}, wantRes: requeue},
		{name: "guard 6 requeues when config missing", extra: []client.Object{mkCheck("mk-ac", "missing-cfg")}, wantRes: requeue},
		{name: "guard 6 requeues when all clusters inactive cordoned or missing", extra: []client.Object{mkCheck("mk-ac", "mk-cfg"), mkConfig("mk-cfg", "inact", "cord", "miss"), mkCluster("inact", false, nil), mkCluster("cord", true, map[string]string{cfg.AnnotationPrefix + "/cordon": "true"})}, wantRes: requeue},
		{name: "stale worker cache requeues with WorkloadRetryDelay", extra: []client.Object{mkCheck("mk-ac", "mk-cfg"), mkConfig("mk-cfg", "c1"), mkCluster("c1", true, nil)}, stale: true, wantRes: requeue},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			objs := append([]client.Object(nil), tc.extra...)
			if !tc.noWL {
				w := eligibleWorkload("wl")
				if tc.mutateWL != nil {
					tc.mutateWL(w)
				}
				objs = append(objs, w)
			}
			h := newTestHarness(t, objs...)
			if tc.stale {
				h.collab.byCluster["c1"] = WorkerSnapshot{CacheStale: true}
			}
			res, err := h.reconciler(t).Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "ns", Name: "wl"}})
			if err != nil {
				t.Fatalf("Reconcile() error = %v", err)
			}
			if diff := cmp.Diff(tc.wantRes, res); diff != "" {
				t.Errorf("Result mismatch (-want +got):\n%s", diff)
			}
			if got := len(h.collab.released) > 0; got != tc.wantRelease {
				t.Errorf("released = %v, want %v", got, tc.wantRelease)
			}
			if diff := cmp.Diff(tc.wantPatch, h.collab.patches); diff != "" {
				t.Errorf("patches mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestReconcileSelectionPriorityAndSideEffects(t *testing.T) {
	prioKey := defaultTestConfig(t).AnnotationPrefix + "/priority"
	h := newTestHarness(t,
		eligibleWorkload("wl"), mkCheck("mk-ac", "mk-cfg"),
		mkConfig("mk-cfg", "us-west1", "us-east1", "us-east1", "asia-northeast1", "broken"),
		mkCluster("us-west1", true, map[string]string{prioKey: "2"}),
		mkCluster("us-east1", true, map[string]string{prioKey: "0"}),
		mkCluster("asia-northeast1", true, map[string]string{prioKey: "0"}),
		mkCluster("broken", true, map[string]string{prioKey: "not-a-number"}),
	)
	h.collab.snapErrs["broken"] = errors.New("worker timeout")

	res, err := h.reconciler(t).Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "ns", Name: "wl"}})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if diff := cmp.Diff(reconcile.Result{}, res); diff != "" {
		t.Errorf("Result mismatch (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"us-west1", "us-east1", "asia-northeast1", "broken"}, h.collab.snapCalls); diff != "" {
		t.Errorf("snapshot calls mismatch (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"cpu", "cpu", "cpu", "cpu"}, h.collab.accKeys); diff != "" {
		t.Errorf("accelerator keys mismatch (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"save", "patch"}, h.collab.trace); diff != "" {
		t.Errorf("side-effect order mismatch (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([][]string{{"asia-northeast1"}}, h.collab.patches); diff != "" {
		t.Errorf("patched clusters mismatch (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]WorkloadState{{NominatedClusters: []string{"asia-northeast1"}, NominatedAt: h.now}}, h.collab.saved); diff != "" {
		t.Errorf("saved state mismatch (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"ns/wl->asia-northeast1"}, h.collab.reserved); diff != "" || len(h.collab.demands) != 1 || h.collab.demands[0] != nil {
		t.Errorf("ledger mismatch: reserved=%v demands=%v", h.collab.reserved, h.collab.demands)
	}
	select {
	case ev := <-h.recorder.Events:
		if !strings.Contains(ev, EventReasonClusterNominated) || !strings.Contains(ev, "asia-northeast1") {
			t.Errorf("unexpected event: %q", ev)
		}
	default:
		t.Fatal("expected ClusterNominated event")
	}
	for _, want := range []string{"workload=ns/wl", "reconcileID=", "worker snapshot failed", "invalid cluster priority label"} {
		if !strings.Contains(h.logs.String(), want) {
			t.Errorf("logs missing %q: %s", want, h.logs.String())
		}
	}

	var prioLogs bytes.Buffer
	if got := parseClusterPriority(slog.New(slog.NewTextHandler(&prioLogs, nil)), "c-neg", prioKey, map[string]string{prioKey: "-1"}); got != 0 || !strings.Contains(prioLogs.String(), "value=-1") {
		t.Errorf("parseClusterPriority(-1) = %d, logs=%s; want 0 + WARN", got, prioLogs.String())
	}
}

func TestReconcileGuard5MultiComponentAndSlice(t *testing.T) {
	cfg := defaultTestConfig(t)
	requeue := reconcile.Result{RequeueAfter: cfg.WorkloadRetryDelay}
	const (
		lwsGVK   = "leaderworkerset.x-k8s.io/v1, Kind=LeaderWorkerSet"
		stsGVK   = "apps/v1, Kind=StatefulSet"
		sliceAnn = "kueue.x-k8s.io/workload-slice-replacement-for"
	)
	lwsOwner := metav1.OwnerReference{APIVersion: "leaderworkerset.x-k8s.io/v1", Kind: "LeaderWorkerSet", Name: "lws", UID: "lws-uid"}
	stsOwner := metav1.OwnerReference{APIVersion: "apps/v1", Kind: "StatefulSet", Name: "sts", UID: "sts-uid"}
	jobOwner := metav1.OwnerReference{APIVersion: "batch/v1", Kind: "Job", Name: "job", UID: "job-uid"}
	assigned, now := "c1", metav1.Now()

	componentWL := func(name string, owners []metav1.OwnerReference, ann map[string]string) *kueuev1beta2.Workload {
		w := eligibleWorkload(name)
		w.OwnerReferences, w.Annotations = owners, ann
		return w
	}
	withCluster := func(w *kueuev1beta2.Workload) *kueuev1beta2.Workload {
		w.Status.ClusterName = &assigned
		return w
	}
	lwsAnn := func(idx string) map[string]string {
		return map[string]string{jobOwnerGVKAnnotation: lwsGVK, componentWorkloadIndexAnnotation: idx}
	}
	lwsOwners := []metav1.OwnerReference{lwsOwner}
	jobOwners := []metav1.OwnerReference{jobOwner}
	stsOwners := []metav1.OwnerReference{stsOwner}
	c1Patch := [][]string{{"c1"}}

	tests := []struct {
		name        string
		wl          *kueuev1beta2.Workload
		siblings    []client.Object
		wantRes     reconcile.Result
		wantRelease bool
		wantPatch   [][]string
	}{
		{name: "elastic replacement slice without clusterName is nominated", wl: componentWL("wl", nil, map[string]string{sliceAnn: "prev-wl"}), wantPatch: c1Patch},
		{name: "elastic replacement slice with inherited clusterName is not patched", wl: withCluster(componentWL("wl", nil, map[string]string{sliceAnn: "prev-wl"})), wantRelease: true},
		{name: "invalid index without job-owner-gvk proceeds", wl: componentWL("wl", lwsOwners, map[string]string{componentWorkloadIndexAnnotation: "bad"}), wantPatch: c1Patch},
		{name: "invalid index with job-owner-gvk and no matching owner reference proceeds", wl: componentWL("wl", jobOwners, lwsAnn("bad")), wantPatch: c1Patch},
		{name: "arbitrary owner without job-owner-gvk ignores sibling", wl: componentWL("wl", jobOwners, nil), siblings: []client.Object{withCluster(componentWL("sib", jobOwners, nil))}, wantPatch: c1Patch},
		{name: "multiple owners matches only job-owner-gvk owner", wl: componentWL("wl", []metav1.OwnerReference{jobOwner, lwsOwner}, lwsAnn("0")), siblings: []client.Object{withCluster(componentWL("job-sib", jobOwners, nil))}, wantPatch: c1Patch},
		{name: "invalid index inside component set skips without requeue", wl: componentWL("wl", lwsOwners, lwsAnn("abc"))},
		{name: "empty index inside component set skips without requeue", wl: componentWL("wl", lwsOwners, lwsAnn(""))},
		{name: "negative index inside component set skips without requeue", wl: componentWL("wl", lwsOwners, lwsAnn("-1"))},
		{name: "non-zero lowest active index is primary", wl: componentWL("wl", lwsOwners, lwsAnn("2")), siblings: []client.Object{componentWL("sib-5", lwsOwners, lwsAnn("5"))}, wantPatch: c1Patch},
		{name: "lower-index active sibling requeues", wl: componentWL("wl", lwsOwners, lwsAnn("2")), siblings: []client.Object{componentWL("sib-1", lwsOwners, lwsAnn("1"))}, wantRes: requeue},
		{name: "active sibling with invalid index does not block primary", wl: componentWL("wl", lwsOwners, lwsAnn("1")), siblings: []client.Object{componentWL("sib-bad", lwsOwners, lwsAnn("bad"))}, wantPatch: c1Patch},
		{name: "unindexed statefulset component workload proceeds when active sibling unassigned", wl: componentWL("wl", stsOwners, map[string]string{jobOwnerGVKAnnotation: stsGVK}), siblings: []client.Object{componentWL("sib", stsOwners, map[string]string{jobOwnerGVKAnnotation: stsGVK})}, wantPatch: c1Patch},
		{name: "active assigned sibling requeues", wl: componentWL("wl", lwsOwners, lwsAnn("0")), siblings: []client.Object{withCluster(componentWL("sib-assigned", lwsOwners, lwsAnn("1")))}, wantRes: requeue},
		{name: "finished sibling with clusterName and lower index is ignored", wl: componentWL("wl", lwsOwners, lwsAnn("1")), siblings: []client.Object{func() *kueuev1beta2.Workload {
			s := withCluster(componentWL("sib-done", lwsOwners, lwsAnn("0")))
			s.Status.Conditions = append(s.Status.Conditions, metav1.Condition{Type: kueuev1beta2.WorkloadFinished, Status: metav1.ConditionTrue})
			return s
		}()}, wantPatch: c1Patch},
		{name: "deleting sibling with clusterName and lower index is ignored", wl: componentWL("wl", lwsOwners, lwsAnn("1")), siblings: []client.Object{func() *kueuev1beta2.Workload {
			s := withCluster(componentWL("sib-del", lwsOwners, lwsAnn("0")))
			s.DeletionTimestamp, s.Finalizers = &now, []string{"x"}
			return s
		}()}, wantPatch: c1Patch},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			objs := append([]client.Object{tc.wl, mkCheck("mk-ac", "mk-cfg"), mkConfig("mk-cfg", "c1"), mkCluster("c1", true, nil)}, tc.siblings...)
			h := newTestHarness(t, objs...)
			res, err := h.reconciler(t).Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "ns", Name: "wl"}})
			if err != nil {
				t.Fatalf("Reconcile() error = %v", err)
			}
			if diff := cmp.Diff(tc.wantRes, res); diff != "" {
				t.Errorf("Result mismatch (-want +got):\n%s", diff)
			}
			if got := len(h.collab.released) > 0; got != tc.wantRelease {
				t.Errorf("released = %v, want %v", got, tc.wantRelease)
			}
			if diff := cmp.Diff(tc.wantPatch, h.collab.patches); diff != "" {
				t.Errorf("patches mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestReconcileGuard7WorkerQueues(t *testing.T) {
	cfg := defaultTestConfig(t)
	requeue := reconcile.Result{RequeueAfter: cfg.WorkloadRetryDelay}
	qStatus := func(sp kueuev1beta2.StopPolicy, active bool) QueueStatus {
		return QueueStatus{Exists: true, StopPolicy: sp, Active: active}
	}
	healthyQ := qStatus(kueuev1beta2.None, true)

	tests := []struct {
		name      string
		snap      WorkerSnapshot
		wantCount int
		wantHeld  bool
		wantRes   reconcile.Result
		wantPatch [][]string
	}{
		{name: "cache stale kept not held and requeues", snap: WorkerSnapshot{CacheStale: true}, wantCount: 1, wantRes: requeue},
		{name: "localQueue Hold with Active=False sets QueueHeld", snap: WorkerSnapshot{LocalQueue: qStatus(kueuev1beta2.Hold, false), ClusterQueue: healthyQ}, wantCount: 1, wantHeld: true, wantRes: requeue},
		{name: "clusterQueue Hold propagates Active=False to localQueue and sets QueueHeld", snap: WorkerSnapshot{LocalQueue: qStatus(kueuev1beta2.None, false), ClusterQueue: qStatus(kueuev1beta2.Hold, false)}, wantCount: 1, wantHeld: true, wantRes: requeue},
		{name: "localQueue Hold with inactive clusterQueue on None excludes worker", snap: WorkerSnapshot{LocalQueue: qStatus(kueuev1beta2.Hold, false), ClusterQueue: qStatus(kueuev1beta2.None, false)}, wantRes: requeue},
		{name: "localQueue Hold with clusterQueue HoldAndDrain excludes worker", snap: WorkerSnapshot{LocalQueue: qStatus(kueuev1beta2.Hold, false), ClusterQueue: qStatus(kueuev1beta2.HoldAndDrain, false)}, wantRes: requeue},
		{name: "localQueue HoldAndDrain excludes worker", snap: WorkerSnapshot{LocalQueue: qStatus(kueuev1beta2.HoldAndDrain, false), ClusterQueue: healthyQ}, wantRes: requeue},
		{name: "missing localQueue excludes worker", snap: WorkerSnapshot{ClusterQueue: healthyQ}, wantRes: requeue},
		{name: "missing clusterQueue excludes worker", snap: WorkerSnapshot{LocalQueue: healthyQ}, wantRes: requeue},
		{name: "inactive localQueue with StopPolicy None excludes worker", snap: WorkerSnapshot{LocalQueue: qStatus(kueuev1beta2.None, false), ClusterQueue: healthyQ}, wantRes: requeue},
		{name: "inactive clusterQueue with empty StopPolicy excludes worker", snap: WorkerSnapshot{LocalQueue: qStatus("", true), ClusterQueue: qStatus("", false)}, wantRes: requeue},
		{name: "active queues with empty StopPolicy nominate worker", snap: WorkerSnapshot{LocalQueue: qStatus("", true), ClusterQueue: qStatus("", true)}, wantCount: 1, wantPatch: [][]string{{"c1"}}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wl, ac := eligibleWorkload("wl"), mkCheck("mk-ac", "mk-cfg")
			h := newTestHarness(t, wl, ac, mkConfig("mk-cfg", "c1"), mkCluster("c1", true, nil))
			h.collab.byCluster["c1"] = tc.snap
			rec := h.reconciler(t)

			cands, err := rec.resolveCandidates(context.Background(), rec.p.Logger, wl, ac)
			if err != nil {
				t.Fatalf("resolveCandidates() error = %v", err)
			}
			if len(cands) != tc.wantCount {
				t.Fatalf("len(candidates) = %d, want %d", len(cands), tc.wantCount)
			}
			if tc.wantCount == 1 && cands[0].QueueHeld != tc.wantHeld {
				t.Errorf("QueueHeld = %v, want %v", cands[0].QueueHeld, tc.wantHeld)
			}

			res, err := rec.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "ns", Name: "wl"}})
			if err != nil {
				t.Fatalf("Reconcile() error = %v", err)
			}
			if diff := cmp.Diff(tc.wantRes, res); diff != "" {
				t.Errorf("Result mismatch (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(tc.wantPatch, h.collab.patches); diff != "" {
				t.Errorf("patches mismatch (-want +got):\n%s", diff)
			}
		})
	}

	t.Run("selectCandidateCluster skips QueueHeld primary and selects healthy spillover", func(t *testing.T) {
		prioKey := cfg.AnnotationPrefix + "/priority"
		h := newTestHarness(t,
			eligibleWorkload("wl"), mkCheck("mk-ac", "mk-cfg"),
			mkConfig("mk-cfg", "primary-held", "spillover-ok"),
			mkCluster("primary-held", true, map[string]string{prioKey: "0"}),
			mkCluster("spillover-ok", true, map[string]string{prioKey: "1"}),
		)
		h.collab.byCluster["primary-held"] = WorkerSnapshot{
			LocalQueue:   QueueStatus{Exists: true, StopPolicy: kueuev1beta2.Hold, Active: false},
			ClusterQueue: healthyQ,
		}
		res, err := h.reconciler(t).Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "ns", Name: "wl"}})
		if err != nil {
			t.Fatalf("Reconcile() error = %v", err)
		}
		if diff := cmp.Diff(reconcile.Result{}, res); diff != "" {
			t.Errorf("Result mismatch (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff([][]string{{"spillover-ok"}}, h.collab.patches); diff != "" {
			t.Errorf("patches mismatch (-want +got):\n%s", diff)
		}
	})
}

func TestReconcileErrors(t *testing.T) {
	for _, tc := range []struct {
		name                                string
		failKey                             types.NamespacedName
		listErr, loadErr, saveErr, patchErr bool
	}{
		{name: "workload get", failKey: types.NamespacedName{Namespace: "ns", Name: "wl"}},
		{name: "admission check get", failKey: types.NamespacedName{Name: "mk-ac"}},
		{name: "sibling workload list", listErr: true},
		{name: "multikueue config get", failKey: types.NamespacedName{Name: "mk-cfg"}},
		{name: "multikueue cluster get", failKey: types.NamespacedName{Name: "c1"}},
		{name: "state load", loadErr: true},
		{name: "state save", saveErr: true},
		{name: "patch", patchErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wl := eligibleWorkload("wl")
			if tc.listErr {
				wl.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "StatefulSet", Name: "sts", UID: "sts-uid"}}
				wl.Annotations = map[string]string{jobOwnerGVKAnnotation: "apps/v1, Kind=StatefulSet"}
			}
			h := newTestHarness(t, wl, mkCheck("mk-ac", "mk-cfg"), mkConfig("mk-cfg", "c1"), mkCluster("c1", true, nil))
			if tc.failKey.Name != "" || tc.listErr {
				ec := &errClient{Client: h.cl, failKey: tc.failKey, err: errors.New("apiserver")}
				if tc.listErr {
					ec.listErr = errors.New("list failed")
				}
				h.cl = ec
			}
			if tc.loadErr {
				h.collab.loadErr = errors.New("load")
			}
			if tc.saveErr {
				h.collab.saveErr = errors.New("save")
			}
			if tc.patchErr {
				h.collab.patchErr = errors.New("patch")
			}
			if _, err := h.reconciler(t).Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "ns", Name: "wl"}}); err == nil {
				t.Fatal("Reconcile() = nil, want error")
			}
			if len(h.collab.released) != 0 || len(h.collab.reserved) != 0 || len(h.collab.patches) != 0 || len(h.recorder.Events) != 0 {
				t.Errorf("unexpected side effects: released=%v reserved=%v patches=%v events=%d", h.collab.released, h.collab.reserved, h.collab.patches, len(h.recorder.Events))
			}
		})
	}
}
