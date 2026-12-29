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
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"xmanager_cloud/cmd/ingestion_gateway/ingestiongateway"
	"xmanager_cloud/pkg/auth/oauth2"
	"xmanager_cloud/pkg/components/crreader/crreadertest"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type countingGetter struct {
	calls int
}

func (g *countingGetter) GetComponent(context.Context, string, string) (*unstructured.Unstructured, error) {
	g.calls++
	return nil, context.DeadlineExceeded
}

type stubProducer struct {
	calls atomic.Int64
}

func (s *stubProducer) Produce(ctx context.Context, record *ingestiongateway.MetricRecord, promise func(*ingestiongateway.MetricRecord, error)) {
	s.calls.Add(1)
	if promise != nil {
		promise(record, nil)
	}
}

func (s *stubProducer) Close() {}

func TestStartHTTPServerWithProducer(t *testing.T) {
	mp := &stubProducer{}
	cfg := &ingestiongateway.Config{Port: "0", TopicName: "xmc-metrics"}
	srv := startHTTPServer(context.Background(), cfg, nil, mp)
	defer srv.Close()

	if srv == nil {
		t.Fatalf("expected non-nil server from startHTTPServer")
	}
}

func TestStartHTTPServer_RequireAuth(t *testing.T) {
	const jwtSecret = "a-valid-32-byte-secret-for-start-http-server-tests"
	cliToken, err := oauth2.GenerateCLISessionToken("worker@example.com", "Worker", "jti-main", time.Hour, []byte(jwtSecret))
	if err != nil {
		t.Fatalf("GenerateCLISessionToken() failed: %v", err)
	}

	mp := &stubProducer{}
	cfg := &ingestiongateway.Config{
		Port:        "0",
		TopicName:   "xmc-metrics",
		RequireAuth: true,
		JWTSecret:   jwtSecret,
	}
	srv := startHTTPServer(context.Background(), cfg, ingestiongateway.NewGatewayMetrics(nil), mp)
	defer srv.Close()

	const validPayload = `[{"xid":1,"work_unit_id":1,"execution_id":1,"metric_name":"loss","metric_value":0.5,"step":1,"timestamp":1700000000}]`

	// Unauthenticated POST /api/v1/metrics must return 401 and never reach the producer.
	unauthReq := httptest.NewRequest(http.MethodPost, "/api/v1/metrics", strings.NewReader(validPayload))
	unauthRR := httptest.NewRecorder()
	srv.Handler.ServeHTTP(unauthRR, unauthReq)
	if unauthRR.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated POST /api/v1/metrics status = %d, want %d", unauthRR.Code, http.StatusUnauthorized)
	}
	if got := mp.calls.Load(); got != 0 {
		t.Fatalf("producer calls after unauthenticated request = %d, want 0", got)
	}

	// Authenticated POST /api/v1/metrics with a valid CLI token reaches the producer.
	authReq := httptest.NewRequest(http.MethodPost, "/api/v1/metrics", strings.NewReader(validPayload))
	authReq.Header.Set("Authorization", "Bearer "+cliToken)
	authRR := httptest.NewRecorder()
	srv.Handler.ServeHTTP(authRR, authReq)
	if authRR.Code != http.StatusAccepted {
		t.Fatalf("authenticated POST /api/v1/metrics status = %d, want %d (body: %s)", authRR.Code, http.StatusAccepted, authRR.Body.String())
	}
	if got := mp.calls.Load(); got != 1 {
		t.Fatalf("producer calls after authenticated request = %d, want 1", got)
	}

	// Probe and metrics endpoints remain unauthenticated.
	for _, path := range []string{"/healthz", "/readyz", "/metrics"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rr := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Errorf("GET %s without token status = %d, want %d", path, rr.Code, http.StatusOK)
		}
	}
}

func TestResolveComponentConfig(t *testing.T) {
	ctx := context.Background()

	// 1. Nil config is a safe no-op.
	resolveComponentConfig(ctx, nil)

	// 2. Pub/Sub mode skips getter initialization and Component CR lookup completely.
	t.Run("pubsub skips getter initialization", func(t *testing.T) {
		origFactory := newComponentGetter
		getterInits := 0
		newComponentGetter = func() (ingestiongateway.ComponentGetter, error) {
			getterInits++
			return nil, errors.New("unexpected getter initialization in Pub/Sub mode")
		}
		t.Cleanup(func() { newComponentGetter = origFactory })

		pubsubCfg := &ingestiongateway.Config{
			Port:       "8080",
			MessageBus: ingestiongateway.MessageBusPubSub,
			ProjectID:  "test-project",
			TopicName:  "pubsub-topic",
		}
		resolveComponentConfig(ctx, pubsubCfg)
		if getterInits != 0 {
			t.Fatalf("newComponentGetter() calls in Pub/Sub mode = %d, want 0", getterInits)
		}
		if pubsubCfg.TopicName != "pubsub-topic" {
			t.Fatalf("TopicName changed in Pub/Sub mode: %q", pubsubCfg.TopicName)
		}

		spy := &countingGetter{}
		resolveComponentConfig(ctx, pubsubCfg, spy)
		if spy.calls != 0 {
			t.Errorf("GetComponent calls in Pub/Sub mode = %d, want 0", spy.calls)
		}
	})

	// 3. Redpanda config resolves from ComponentGetter.
	redpandaCfg := &ingestiongateway.Config{
		Port:                "8080",
		MessageBus:          ingestiongateway.MessageBusRedpanda,
		RedpandaBrokers:     []string{"static:9092"},
		TopicName:           "static-topic",
		MinPartitions:       1,
		MinReplicas:         1,
		ComponentsNamespace: "xmc",
	}
	comp := &unstructured.Unstructured{
		Object: map[string]any{
			"spec": map[string]any{
				"enabled": true,
				"parameters": map[string]any{
					"brokerEndpoints": "dynamic-broker:9092",
					"defaultTopic":    "dynamic-topic",
				},
			},
		},
	}
	resolveComponentConfig(ctx, redpandaCfg, &crreadertest.FakeGetter{Component: comp})
	if len(redpandaCfg.RedpandaBrokers) != 1 || redpandaCfg.RedpandaBrokers[0] != "dynamic-broker:9092" {
		t.Errorf("RedpandaBrokers = %v, want [dynamic-broker:9092]", redpandaCfg.RedpandaBrokers)
	}
	if redpandaCfg.TopicName != "dynamic-topic" {
		t.Errorf("TopicName = %q, want dynamic-topic", redpandaCfg.TopicName)
	}

	// Whitespace-only MessageBus defaults to Redpanda and resolves Component CR.
	wsBusCfg := &ingestiongateway.Config{
		Port:                "8080",
		MessageBus:          "   ",
		RedpandaBrokers:     []string{"static:9092"},
		TopicName:           "static-topic",
		MinPartitions:       1,
		MinReplicas:         1,
		ComponentsNamespace: "xmc",
	}
	resolveComponentConfig(ctx, wsBusCfg, &crreadertest.FakeGetter{Component: comp})
	if wsBusCfg.TopicName != "dynamic-topic" {
		t.Errorf("whitespace MessageBus TopicName = %q, want dynamic-topic", wsBusCfg.TopicName)
	}

	// 4. Getter error logs warning and retains static config.
	fallbackCfg := &ingestiongateway.Config{
		Port:            "8080",
		MessageBus:      ingestiongateway.MessageBusRedpanda,
		RedpandaBrokers: []string{"static:9092"},
		TopicName:       "static-topic",
		MinPartitions:   1,
		MinReplicas:     1,
	}
	resolveComponentConfig(ctx, fallbackCfg, &crreadertest.FakeGetter{Err: context.DeadlineExceeded})
	if fallbackCfg.TopicName != "static-topic" {
		t.Errorf("TopicName = %q, want static-topic on fallback", fallbackCfg.TopicName)
	}

	t.Run("redpanda falls back to static config when kubeconfig is unavailable", func(t *testing.T) {
		crreadertest.IsolateInvalidKubeconfig(t)
		origFactory := newComponentGetter
		getterInits := 0
		newComponentGetter = func() (ingestiongateway.ComponentGetter, error) {
			getterInits++
			return origFactory()
		}
		t.Cleanup(func() { newComponentGetter = origFactory })

		noKubeCfg := &ingestiongateway.Config{
			Port:            "8080",
			MessageBus:      ingestiongateway.MessageBusRedpanda,
			RedpandaBrokers: []string{"static:9092"},
			TopicName:       "static-topic",
			MinPartitions:   1,
			MinReplicas:     1,
		}

		resolveComponentConfig(ctx, noKubeCfg)
		if getterInits != 1 {
			t.Errorf("newComponentGetter() calls in Redpanda mode = %d, want 1", getterInits)
		}
		if len(noKubeCfg.RedpandaBrokers) != 1 || noKubeCfg.RedpandaBrokers[0] != "static:9092" {
			t.Errorf("RedpandaBrokers = %v, want [static:9092] when kubeconfig is unavailable", noKubeCfg.RedpandaBrokers)
		}
		if noKubeCfg.TopicName != "static-topic" {
			t.Errorf("TopicName = %q, want static-topic when kubeconfig is unavailable", noKubeCfg.TopicName)
		}
	})
}
