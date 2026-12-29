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

package studysweep

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/encoding/protojson"
	taskpb "xmanager_cloud/api/protos/task_queue"
	"xmanager_cloud/internal/kubernetes/common/constants"
	"xmanager_cloud/internal/task_queue_redis/redisclient"
)

type fakeStore struct {
	mu      sync.Mutex
	pages   [][]int64
	err     error
	cutoffs []time.Time
	calls   int
}

func (f *fakeStore) ListStaleStudies(_ context.Context, cutoff time.Time, _ int, pageToken string) ([]int64, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.cutoffs = append(f.cutoffs, cutoff)
	if f.err != nil {
		return nil, "", f.err
	}
	idx := 0
	if pageToken != "" {
		for i := range f.pages {
			if pageToken == pageTokenFor(i) {
				idx = i
				break
			}
		}
	}
	if idx >= len(f.pages) {
		return nil, "", nil
	}
	var next string
	if idx+1 < len(f.pages) {
		next = pageTokenFor(idx + 1)
	}
	return f.pages[idx], next, nil
}

func pageTokenFor(i int) string {
	return string(rune('a' + i))
}

type fakeLockChecker struct {
	mu     sync.Mutex
	locked map[string]bool
	errs   map[string]error
	keys   []string
}

func (f *fakeLockChecker) IsLocked(_ context.Context, key string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, key)
	if err := f.errs[key]; err != nil {
		return false, err
	}
	return f.locked[key], nil
}

type fakeEnqueuer struct {
	mu       sync.Mutex
	enqueued []enqueuedTick
	dedup    map[string]bool
	errs     map[string]error
}

type enqueuedTick struct {
	experiment string
	delay      time.Duration
	dedupKey   string
}

func (f *fakeEnqueuer) AddDelayedMessage(_ context.Context, data string, delay time.Duration, dedupKey string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.errs[dedupKey]; err != nil {
		return false, err
	}
	if f.dedup[dedupKey] {
		return false, nil
	}
	var payload taskpb.StudyReconcilePayload
	if err := protojson.Unmarshal([]byte(data), &payload); err != nil {
		return false, err
	}
	f.enqueued = append(f.enqueued, enqueuedTick{
		experiment: payload.GetExperiment(),
		delay:      delay,
		dedupKey:   dedupKey,
	})
	return true, nil
}

func TestStartValidation(t *testing.T) {
	store := &fakeStore{}
	enq := &fakeEnqueuer{}
	locks := &fakeLockChecker{}

	tests := []struct {
		name   string
		params Params
	}{
		{name: "nil_store", params: Params{Enqueuer: enq, LockChecker: locks}},
		{name: "nil_enqueuer", params: Params{Store: store, LockChecker: locks}},
		{name: "nil_lock_checker", params: Params{Store: store, Enqueuer: enq}},
		{name: "negative_interval", params: Params{Store: store, Enqueuer: enq, LockChecker: locks, Interval: -time.Second}},
		{name: "negative_threshold", params: Params{Store: store, Enqueuer: enq, LockChecker: locks, StaleThreshold: -time.Second}},
		{name: "negative_batch_timeout", params: Params{Store: store, Enqueuer: enq, LockChecker: locks, BatchTimeout: -time.Second}},
		{name: "negative_page_size", params: Params{Store: store, Enqueuer: enq, LockChecker: locks, PageSize: -1}},
		{name: "negative_max_batches", params: Params{Store: store, Enqueuer: enq, LockChecker: locks, MaxBatchesPerSweep: -1}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Start(context.Background(), tc.params); err == nil {
				t.Errorf("Start(%s) = nil error, want validation error", tc.name)
			}
		})
	}
}

func TestStartFromRedisPublisher_NilNoop(t *testing.T) {
	s, err := StartFromRedisPublisher(context.Background(), &fakeStore{}, nil)
	if err != nil {
		t.Fatalf("StartFromRedisPublisher(nil) error = %v, want nil", err)
	}
	if s != nil {
		t.Fatalf("StartFromRedisPublisher(nil) = %v, want nil", s)
	}
	if err := s.Close(); err != nil {
		t.Errorf("nil.Close() error = %v, want nil", err)
	}
}

func TestNewRedisLockChecker_Validation(t *testing.T) {
	if _, err := NewRedisLockChecker(nil); err == nil {
		t.Errorf("NewRedisLockChecker(nil) = nil error, want error")
	}
	var typedNil *redis.Client
	if _, err := NewRedisLockChecker(typedNil); err == nil {
		t.Errorf("NewRedisLockChecker(typedNil) = nil error, want error")
	}
	if _, err := StartFromRedisPublisher(context.Background(), &fakeStore{}, &redisclient.PublisherClient{}); err == nil {
		t.Errorf("StartFromRedisPublisher(empty publisher) = nil error, want error")
	}
}

func TestSweepOnce_OutcomesAndMetrics(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	store := &fakeStore{
		pages: [][]int64{
			{10, 20, 30},
			{40, 50},
		},
	}
	locks := &fakeLockChecker{
		locked: map[string]bool{
			constants.StudyReconcileLockKeyPrefix + "20": true,
		},
		errs: map[string]error{
			constants.StudyReconcileLockKeyPrefix + "40": errors.New("redis exists timeout"),
		},
	}
	enq := &fakeEnqueuer{
		dedup: map[string]bool{
			"30": true,
		},
		errs: map[string]error{
			"50": errors.New("redis script error"),
		},
	}

	cfg, err := normalizeParams(Params{
		Store:       store,
		Enqueuer:    enq,
		LockChecker: locks,
		Now:         func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("normalizeParams() failed: %v", err)
	}
	s := &Sweeper{cfg: cfg}

	beforeOK := testutil.ToFloat64(sweepsTotal.WithLabelValues(sweepStatusOK))
	beforeEnq := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeEnqueued))
	beforeDedup := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeDeduplicated))
	beforeLocked := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeLocked))
	beforeErr := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeError))

	if err := s.sweepOnce(context.Background()); err != nil {
		t.Fatalf("sweepOnce() failed: %v", err)
	}

	if DefaultStaleThreshold != 5*time.Minute {
		t.Fatalf("DefaultStaleThreshold = %v, want 5m", DefaultStaleThreshold)
	}
	wantCutoff := now.Add(-5 * time.Minute)
	if len(store.cutoffs) != 2 || !store.cutoffs[0].Equal(wantCutoff) || !store.cutoffs[1].Equal(wantCutoff) {
		t.Errorf("store cutoffs = %v, want two calls at %v", store.cutoffs, wantCutoff)
	}
	wantEnqueued := []enqueuedTick{{experiment: "experiments/10", delay: 0, dedupKey: "10"}}
	if diff := cmp.Diff(wantEnqueued, enq.enqueued, cmp.AllowUnexported(enqueuedTick{})); diff != "" {
		t.Errorf("enqueued mismatch (-want +got):\n%s", diff)
	}

	if got := testutil.ToFloat64(sweepsTotal.WithLabelValues(sweepStatusOK)) - beforeOK; got != 1 {
		t.Errorf("sweeps_total{ok} delta = %v, want 1", got)
	}
	if got := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeEnqueued)) - beforeEnq; got != 1 {
		t.Errorf("studies_total{enqueued} delta = %v, want 1", got)
	}
	if got := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeDeduplicated)) - beforeDedup; got != 1 {
		t.Errorf("studies_total{deduplicated} delta = %v, want 1", got)
	}
	if got := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeLocked)) - beforeLocked; got != 1 {
		t.Errorf("studies_total{locked} delta = %v, want 1", got)
	}
	if got := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeError)) - beforeErr; got != 2 {
		t.Errorf("studies_total{error} delta = %v, want 2", got)
	}
}

func TestSweepOnce_StoreErrorAndBatchLimit(t *testing.T) {
	t.Run("store_error_increments_error_sweep_metric", func(t *testing.T) {
		store := &fakeStore{err: errors.New("db unavailable")}
		cfg, err := normalizeParams(Params{
			Store:       store,
			Enqueuer:    &fakeEnqueuer{},
			LockChecker: &fakeLockChecker{},
		})
		if err != nil {
			t.Fatalf("normalizeParams() failed: %v", err)
		}
		s := &Sweeper{cfg: cfg}
		beforeErr := testutil.ToFloat64(sweepsTotal.WithLabelValues(sweepStatusError))
		if err := s.sweepOnce(context.Background()); err == nil {
			t.Fatalf("sweepOnce() = nil, want error")
		}
		if got := testutil.ToFloat64(sweepsTotal.WithLabelValues(sweepStatusError)) - beforeErr; got != 1 {
			t.Errorf("sweeps_total{error} delta = %v, want 1", got)
		}
	})

	t.Run("max_batches_per_sweep_caps_pagination", func(t *testing.T) {
		store := &fakeStore{pages: [][]int64{{1}, {2}, {3}}}
		enq := &fakeEnqueuer{}
		cfg, err := normalizeParams(Params{
			Store:              store,
			Enqueuer:           enq,
			LockChecker:        &fakeLockChecker{},
			MaxBatchesPerSweep: 2,
		})
		if err != nil {
			t.Fatalf("normalizeParams() failed: %v", err)
		}
		s := &Sweeper{cfg: cfg}
		if err := s.sweepOnce(context.Background()); err != nil {
			t.Fatalf("sweepOnce() failed: %v", err)
		}
		if store.calls != 2 {
			t.Errorf("store.calls = %d, want 2", store.calls)
		}
		if len(enq.enqueued) != 2 {
			t.Errorf("enqueued len = %d, want 2", len(enq.enqueued))
		}
	})
}

func TestStartAndClose_Lifecycle(t *testing.T) {
	var calls atomic.Int32
	swept := make(chan struct{}, 4)
	store := &countingStore{
		onList: func() {
			if calls.Add(1) <= 2 {
				swept <- struct{}{}
			}
		},
	}

	s, err := Start(context.Background(), Params{
		Store:       store,
		Enqueuer:    &fakeEnqueuer{},
		LockChecker: &fakeLockChecker{},
		Interval:    20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Start() failed: %v", err)
	}

	for range 2 {
		select {
		case <-swept:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for periodic sweeps")
		}
	}

	if err := s.Close(); err != nil {
		t.Errorf("Close() first call error = %v, want nil", err)
	}
	if err := s.Close(); err != nil {
		t.Errorf("Close() second call error = %v, want nil", err)
	}
}

type countingStore struct {
	onList func()
}

func (c *countingStore) ListStaleStudies(_ context.Context, _ time.Time, _ int, _ string) ([]int64, string, error) {
	if c.onList != nil {
		c.onList()
	}
	return nil, "", nil
}

type fakeExistsClient struct {
	val int64
	err error
}

func (f *fakeExistsClient) Exists(_ context.Context, _ ...string) *redis.IntCmd {
	return redis.NewIntResult(f.val, f.err)
}

func TestRedisLockChecker_IsLocked(t *testing.T) {
	t.Run("held", func(t *testing.T) {
		c, err := NewRedisLockChecker(&fakeExistsClient{val: 1})
		if err != nil {
			t.Fatalf("NewRedisLockChecker() failed: %v", err)
		}
		locked, err := c.IsLocked(context.Background(), "xmc:study-reconcile-lock:1")
		if err != nil || !locked {
			t.Errorf("IsLocked(held) = (%v, %v), want (true, nil)", locked, err)
		}
	})

	t.Run("absent", func(t *testing.T) {
		c, err := NewRedisLockChecker(&fakeExistsClient{val: 0})
		if err != nil {
			t.Fatalf("NewRedisLockChecker() failed: %v", err)
		}
		locked, err := c.IsLocked(context.Background(), "xmc:study-reconcile-lock:1")
		if err != nil || locked {
			t.Errorf("IsLocked(absent) = (%v, %v), want (false, nil)", locked, err)
		}
	})

	t.Run("redis_error", func(t *testing.T) {
		boom := errors.New("redis connection refused")
		c, err := NewRedisLockChecker(&fakeExistsClient{err: boom})
		if err != nil {
			t.Fatalf("NewRedisLockChecker() failed: %v", err)
		}
		locked, err := c.IsLocked(context.Background(), "xmc:study-reconcile-lock:1")
		if !errors.Is(err, boom) || locked {
			t.Errorf("IsLocked(error) = (%v, %v), want (false, wrapping %v)", locked, err, boom)
		}
	})
}

type cancelingLockChecker struct {
	cancel context.CancelFunc
	keys   []string
}

func (c *cancelingLockChecker) IsLocked(_ context.Context, key string) (bool, error) {
	c.keys = append(c.keys, key)
	c.cancel()
	return false, nil
}

func TestSweepOnce_MidBatchCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := &fakeStore{pages: [][]int64{{10, 20, 30}}}
	locks := &cancelingLockChecker{cancel: cancel}
	enq := &fakeEnqueuer{}
	cfg, err := normalizeParams(Params{
		Store:       store,
		Enqueuer:    enq,
		LockChecker: locks,
	})
	if err != nil {
		t.Fatalf("normalizeParams() failed: %v", err)
	}
	s := &Sweeper{cfg: cfg}

	beforeErr := testutil.ToFloat64(sweepsTotal.WithLabelValues(sweepStatusError))
	err = s.sweepOnce(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("sweepOnce(mid-batch cancel) error = %v, want %v", err, context.Canceled)
	}
	if len(locks.keys) != 1 {
		t.Errorf("checked lock keys = %v, want only first study before aborting batch", locks.keys)
	}
	if got := testutil.ToFloat64(sweepsTotal.WithLabelValues(sweepStatusError)) - beforeErr; got != 1 {
		t.Errorf("sweeps_total{error} delta = %v, want 1", got)
	}
}
