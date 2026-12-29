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

package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/go-cmp/cmp"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"xmanager_cloud/internal/logging"
	"xmanager_cloud/pkg/clickhouse"
	"xmanager_cloud/pkg/components/crreader"
	"xmanager_cloud/pkg/components/crreader/crreadertest"
	"xmanager_cloud/pkg/metricsquery"
	"xmanager_cloud/pkg/metricsquery/metricsquerytest"
)

type fakeCHConn struct {
	queryFn func(ctx context.Context, q string, args ...any) (driver.Rows, error)
	closed  atomic.Bool
}

func (f *fakeCHConn) Query(ctx context.Context, q string, args ...any) (driver.Rows, error) {
	return f.queryFn(ctx, q, args...)
}
func (f *fakeCHConn) Ping(context.Context) error { return nil }
func (f *fakeCHConn) Close() error               { f.closed.Store(true); return nil }

func chComponent(host string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "xmc.dev/v1alpha1", "kind": "Component",
		"metadata": map[string]any{"name": "clickhouse", "namespace": "xmc"},
		"spec":     map[string]any{"enabled": true, "parameters": map[string]any{"host": host, "nativePort": "9000", "defaultDatabase": "default", "user": "default"}},
	}}
}

func TestLazyClickHouseReader_LifecycleAndNoPasswordLeak(t *testing.T) {
	t.Parallel()
	const secretV1, secretV2 = "super-secret-ch-pw-v1", "super-secret-ch-pw-v2"
	ts := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	getter := &crreadertest.FakeGetter{Components: map[string]*unstructured.Unstructured{"xmc/clickhouse": chComponent("ch-1.xmc.svc")}}
	secrets := &crreadertest.FakeSecretReader{Secrets: map[string]map[string]string{"xmc/clickhouse-secret": {"clickhouse-password": secretV1}}}

	var initCalls, dialCalls int
	var seenOpts []*clickhouse.Options
	var conns []*fakeCHConn
	var failNext atomic.Bool
	inFlightEntered, releaseInFlight := make(chan struct{}), make(chan struct{})
	r := newLazyClickHouseReader("xmc", func() (crreader.Getter, error) { initCalls++; return getter, nil }, func() (crreader.SecretReader, error) { initCalls++; return secrets, nil })
	r.queryTimeout = 2 * time.Second
	r.connect = func(ctx context.Context, opts *clickhouse.Options) (metricsquery.ClickHouseConn, error) {
		dialCalls++
		if _, ok := ctx.Deadline(); !ok {
			t.Error("connect ctx missing deadline")
		}
		seenOpts = append(seenOpts, opts)
		c := &fakeCHConn{queryFn: func(qCtx context.Context, _ string, args ...any) (driver.Rows, error) {
			if dl, ok := qCtx.Deadline(); !ok || time.Until(dl) > 3*time.Second {
				t.Errorf("query deadline not bounded: ok=%v", ok)
			}
			if len(args) > 1 && args[1] == "hold" {
				close(inFlightEntered)
				<-releaseInFlight
			}
			if failNext.Swap(false) {
				return nil, errors.New("clickhouse restarted")
			}
			return &metricsquerytest.Rows{Data: [][]any{{int64(1), 0.75, int64(10), ts}}}, nil
		}}
		conns = append(conns, c)
		return c, nil
	}
	if _, err := r.QueryLatestByWorkUnit(context.Background(), 42, ""); err == nil || initCalls+dialCalls != 0 {
		t.Fatalf("empty metricName err=%v init=%d dial=%d", err, initCalls, dialCalls)
	}
	var logBuf bytes.Buffer
	ctx := logging.WithLogger(context.Background(), slog.New(slog.NewTextHandler(&logBuf, nil)))
	want := []metricsquery.WorkUnitMetricValue{{WorkUnitID: 1, Value: 0.75, Step: 10, Timestamp: ts}}
	for range 2 {
		if got, err := r.QueryLatestByWorkUnit(ctx, 42, "acc"); err != nil || cmp.Diff(want, got) != "" {
			t.Fatalf("QueryLatestByWorkUnit() = (%v, %v), want (%v, nil)", got, err, want)
		}
	}
	if _, err := r.QueryLatestByWorkUnit(ctx, 42, ""); err == nil || dialCalls != 1 || conns[0].closed.Load() {
		t.Fatalf("empty metricName invalidated pool: err=%v dials=%d closed=%v", err, dialCalls, conns[0].closed.Load())
	}
	inFlightErr := make(chan error, 1)
	go func() { _, err := r.QueryLatestByWorkUnit(ctx, 42, "hold"); inFlightErr <- err }()
	<-inFlightEntered
	failNext.Store(true)
	if _, err := r.QueryLatestByWorkUnit(ctx, 42, "acc"); err == nil || conns[0].closed.Load() {
		t.Fatalf("outage query err=%v closedWhileInFlight=%v", err, conns[0].closed.Load())
	}
	close(releaseInFlight)
	if err := <-inFlightErr; err != nil || !conns[0].closed.Load() {
		t.Fatalf("in-flight query err=%v closedAfterDrain=%v", err, conns[0].closed.Load())
	}
	getter.Components["xmc/clickhouse"] = chComponent("ch-2.xmc.svc")
	secrets.Secrets["xmc/clickhouse-secret"]["clickhouse-password"] = secretV2
	if _, err := r.QueryLatestByWorkUnit(ctx, 42, "acc"); err != nil || dialCalls != 2 || seenOpts[0].Auth.Password != secretV1 || seenOpts[1].Auth.Password != secretV2 || seenOpts[1].Addr[0] != "ch-2.xmc.svc:9000" {
		t.Fatalf("recovery err=%v dials=%d", err, dialCalls)
	}
	if logs := logBuf.String(); strings.Contains(logs, secretV1) || strings.Contains(logs, secretV2) {
		t.Fatal("logs leaked ClickHouse password")
	}
	if err := r.Close(); err != nil || !conns[1].closed.Load() {
		t.Fatalf("Close() err=%v closed=%v", err, conns[1].closed.Load())
	}
	if _, err := r.QueryLatestByWorkUnit(ctx, 42, "acc"); err == nil {
		t.Fatal("QueryLatestByWorkUnit() after Close() = nil, want error")
	}
}

func TestLazyClickHouseReader_FallbackAndErrors(t *testing.T) {
	t.Run("static env fallback", func(t *testing.T) {
		t.Setenv("CLICKHOUSE_HOST", "127.0.0.1")
		t.Setenv("CLICKHOUSE_PORT", "9000")
		var gotAddr []string
		r := newLazyClickHouseReader("xmc", func() (crreader.Getter, error) { return nil, errors.New("no k8s") }, nil)
		r.connect = func(_ context.Context, opts *clickhouse.Options) (metricsquery.ClickHouseConn, error) {
			gotAddr = opts.Addr
			return &fakeCHConn{queryFn: func(context.Context, string, ...any) (driver.Rows, error) { return &metricsquerytest.Rows{}, nil }}, nil
		}
		if _, err := r.QueryLatestByWorkUnit(context.Background(), 1, "loss"); err != nil || cmp.Diff([]string{"127.0.0.1:9000"}, gotAddr) != "" {
			t.Fatalf("fallback err=%v addr=%v", err, gotAddr)
		}
		_ = r.Close()
	})
	t.Run("errors without static config or secret reader", func(t *testing.T) {
		for _, k := range []string{"CLICKHOUSE_HOST", "CLICKHOUSE_DSN", "CLICKHOUSE_PASSWORD_FILE"} {
			t.Setenv(k, "")
		}
		for _, r := range []*lazyClickHouseReader{
			newLazyClickHouseReader("xmc", func() (crreader.Getter, error) { return nil, errors.New("no k8s") }, nil),
			newLazyClickHouseReader("xmc", func() (crreader.Getter, error) {
				return &crreadertest.FakeGetter{Component: chComponent("ch.xmc.svc")}, nil
			}, func() (crreader.SecretReader, error) { return nil, errors.New("rbac denied") }),
		} {
			if _, err := r.QueryLatestByWorkUnit(context.Background(), 1, "loss"); err == nil {
				t.Fatal("expected error")
			}
			_ = r.Close()
		}
	})
}
