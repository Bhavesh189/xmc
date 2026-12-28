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
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"xmanager_cloud/internal/kubernetes/common/constants"
	"xmanager_cloud/internal/task_queue_redis/redisclient"
)

const (
	redisTestAddrEnv = "REDIS_TEST_ADDR"
	redisImage       = "redis:6-alpine"
	redisPort        = "6379/tcp"
)

var sharedRedisAddr = sync.OnceValues(startRedisServer)

func startRedisServer() (string, error) {
	if addr := strings.TrimSpace(os.Getenv(redisTestAddrEnv)); addr != "" {
		return addr, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        redisImage,
			ExposedPorts: []string{redisPort},
			WaitingFor:   wait.ForLog("Ready to accept connections"),
		},
		Started: true,
	})
	if err != nil {
		return "", err
	}
	host, err := c.Host(ctx)
	if err != nil {
		return "", err
	}
	port, err := c.MappedPort(ctx, redisPort)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s:%s", host, port.Port()), nil
}

func setupRealRedis(t *testing.T) (*redis.Client, string) {
	t.Helper()
	addr, err := sharedRedisAddr()
	if err != nil {
		t.Fatalf("failed to start real-Redis container: %v", err)
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.FlushAll(ctx).Err(); err != nil {
		_ = client.Close()
		t.Fatalf("FlushAll() failed: %v", err)
	}
	t.Cleanup(func() {
		_ = client.Close()
	})
	return client, addr
}

func newIntegrationSweeper(t *testing.T, client *redis.Client, store StaleStudyStore, stream string) *Sweeper {
	t.Helper()
	lockChecker, err := NewRedisLockChecker(client)
	if err != nil {
		t.Fatalf("NewRedisLockChecker() failed: %v", err)
	}
	enq := redisclient.NewDelayedPublisherWithClient(client, stream)
	cfg, err := normalizeParams(Params{
		Store:       store,
		Enqueuer:    enq,
		LockChecker: lockChecker,
	})
	if err != nil {
		t.Fatalf("normalizeParams() failed: %v", err)
	}
	return &Sweeper{cfg: cfg}
}

type staticStore struct {
	xids []int64
}

func (s *staticStore) ListStaleStudies(_ context.Context, _ time.Time, _ int, _ string) ([]int64, string, error) {
	return s.xids, "", nil
}

func TestSweeper_RealRedis_LockSkipsAndRecoversAfterExpiry(t *testing.T) {
	client, _ := setupRealRedis(t)
	ctx := context.Background()
	stream := constants.RedisStudyReconcileStream
	const xid = int64(701)

	lockKey := constants.StudyReconcileLockKeyPrefix + strconv.FormatInt(xid, 10)
	if err := client.Set(ctx, lockKey, "worker-token", 30*time.Second).Err(); err != nil {
		t.Fatalf("SET lock key failed: %v", err)
	}

	store := &staticStore{xids: []int64{xid}}
	s := newIntegrationSweeper(t, client, store, stream)

	// While lock is held (simulating a slow 30s < t <= 60s reconcile), sweeper skips without enqueueing.
	beforeLocked := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeLocked))
	beforeEnq := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeEnqueued))
	if err := s.sweepOnce(ctx); err != nil {
		t.Fatalf("sweepOnce(locked) failed: %v", err)
	}
	if got := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeLocked)) - beforeLocked; got != 1 {
		t.Errorf("locked delta = %v, want 1", got)
	}
	if got := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeEnqueued)) - beforeEnq; got != 0 {
		t.Errorf("enqueued delta while locked = %v, want 0", got)
	}
	zsetKey := "delayed:" + stream + ":zset"
	if card, err := client.ZCard(ctx, zsetKey).Result(); err != nil || card != 0 {
		t.Fatalf("ZCard while locked = (%d, %v), want (0, nil)", card, err)
	}

	// Expire the lock deterministically via PEXPIRE and wait for Redis to evict it.
	if err := client.PExpire(ctx, lockKey, 1*time.Millisecond).Err(); err != nil {
		t.Fatalf("PExpire lock key failed: %v", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		n, err := client.Exists(waitCtx, lockKey).Result()
		if err != nil {
			t.Fatalf("Exists(%s) failed while waiting for expiry: %v", lockKey, err)
		}
		if n == 0 {
			break
		}
		select {
		case <-waitCtx.Done():
			t.Fatalf("timed out waiting for lock key %s to expire", lockKey)
		case <-time.After(5 * time.Millisecond):
		}
	}

	if err := s.sweepOnce(ctx); err != nil {
		t.Fatalf("sweepOnce(after expiry) failed: %v", err)
	}
	if got := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeEnqueued)) - beforeEnq; got != 1 {
		t.Errorf("enqueued delta after lock expiry = %v, want 1", got)
	}
	if card, err := client.ZCard(ctx, zsetKey).Result(); err != nil || card != 1 {
		t.Fatalf("ZCard after expiry = (%d, %v), want (1, nil)", card, err)
	}
}

func TestSweeper_RealRedis_PreservesPostponedRetry(t *testing.T) {
	client, _ := setupRealRedis(t)
	ctx := context.Background()
	stream := constants.RedisStudyReconcileStream
	const xid = int64(702)
	dedupKey := strconv.FormatInt(xid, 10)

	// Study controller postponed retry to 75s on lease-release failure.
	delayed := redisclient.NewDelayedPublisherWithClient(client, stream)
	ok, err := delayed.PostponeDelayedMessage(ctx, `{"experiment":"experiments/702"}`, 75*time.Second, dedupKey)
	if err != nil || !ok {
		t.Fatalf("PostponeDelayedMessage() = (%v, %v), want (true, nil)", ok, err)
	}
	zsetKey := "delayed:" + stream + ":zset"
	origScore, err := client.ZScore(ctx, zsetKey, dedupKey).Result()
	if err != nil {
		t.Fatalf("ZScore() before sweep failed: %v", err)
	}

	store := &staticStore{xids: []int64{xid}}
	s := newIntegrationSweeper(t, client, store, stream)

	beforeDedup := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeDeduplicated))
	if err := s.sweepOnce(ctx); err != nil {
		t.Fatalf("sweepOnce() failed: %v", err)
	}
	if got := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeDeduplicated)) - beforeDedup; got != 1 {
		t.Errorf("deduplicated delta = %v, want 1", got)
	}
	afterScore, err := client.ZScore(ctx, zsetKey, dedupKey).Result()
	if err != nil {
		t.Fatalf("ZScore() after sweep failed: %v", err)
	}
	if afterScore != origScore {
		t.Errorf("postponed retry ZSET score changed: got %v, want %v", afterScore, origScore)
	}
}

func TestSweeper_RealRedis_ConcurrentReplicasDeduplicate(t *testing.T) {
	client, _ := setupRealRedis(t)
	ctx := context.Background()
	stream := constants.RedisStudyReconcileStream
	const xid = int64(703)

	s1 := newIntegrationSweeper(t, client, &staticStore{xids: []int64{xid}}, stream)
	s2 := newIntegrationSweeper(t, client, &staticStore{xids: []int64{xid}}, stream)

	beforeEnq := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeEnqueued))
	beforeDedup := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeDeduplicated))

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, s := range []*Sweeper{s1, s2} {
		wg.Add(1)
		go func(sw *Sweeper) {
			defer wg.Done()
			errs <- sw.sweepOnce(ctx)
		}(s)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent sweepOnce() failed: %v", err)
		}
	}

	if got := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeEnqueued)) - beforeEnq; got != 1 {
		t.Errorf("enqueued delta across 2 replicas = %v, want 1", got)
	}
	if got := testutil.ToFloat64(studiesTotal.WithLabelValues(outcomeDeduplicated)) - beforeDedup; got != 1 {
		t.Errorf("deduplicated delta across 2 replicas = %v, want 1", got)
	}
}

func TestSweeper_RealRedis_NoTerminalReschedule(t *testing.T) {
	client, _ := setupRealRedis(t)
	ctx := context.Background()
	stream := constants.RedisStudyReconcileStream

	// Storage returns no stale studies (e.g., INACTIVE + study_finalization_pending = false excluded).
	s := newIntegrationSweeper(t, client, &staticStore{}, stream)
	if err := s.sweepOnce(ctx); err != nil {
		t.Fatalf("sweepOnce() failed: %v", err)
	}
	zsetKey := "delayed:" + stream + ":zset"
	if card, err := client.ZCard(ctx, zsetKey).Result(); err != nil || card != 0 {
		t.Fatalf("ZCard with no stale studies = (%d, %v), want (0, nil)", card, err)
	}
}
