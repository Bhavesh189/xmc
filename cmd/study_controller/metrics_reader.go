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
	"fmt"
	"sync"
	"time"

	"xmanager_cloud/cmd/study_controller/worker"
	"xmanager_cloud/internal/logging"
	"xmanager_cloud/pkg/clickhouse"
	"xmanager_cloud/pkg/clickhouse/componentconfig"
	"xmanager_cloud/pkg/components/crreader"
	"xmanager_cloud/pkg/metricsquery"
)

const defaultClickHouseQueryTimeout = 10 * time.Second

type pooledQuerier struct {
	q       *metricsquery.Querier
	inUse   int
	retired bool
}

// lazyClickHouseReader resolves ClickHouse options lazily on first query and re-resolves after any
// query failure so restarts, endpoint updates, and Secret rotations recover without restarting.
type lazyClickHouseReader struct {
	namespace       string
	newGetter       func() (crreader.Getter, error)
	newSecretReader func() (crreader.SecretReader, error)
	connect         func(context.Context, *clickhouse.Options) (metricsquery.ClickHouseConn, error)
	queryTimeout    time.Duration
	mu              sync.Mutex
	getter          crreader.Getter
	secrets         crreader.SecretReader
	querier         *pooledQuerier
	closed          bool
}

var _ worker.ObjectiveMetricsReader = (*lazyClickHouseReader)(nil)

func newLazyClickHouseReader(ns string, newGetter func() (crreader.Getter, error), newSecrets func() (crreader.SecretReader, error)) *lazyClickHouseReader {
	return &lazyClickHouseReader{
		namespace: ns, newGetter: newGetter, newSecretReader: newSecrets, queryTimeout: defaultClickHouseQueryTimeout,
		connect: func(ctx context.Context, opts *clickhouse.Options) (metricsquery.ClickHouseConn, error) {
			return clickhouse.ConnectWithOptions(ctx, opts)
		},
	}
}

func (r *lazyClickHouseReader) QueryLatestByWorkUnit(ctx context.Context, xid int64, metricName string) ([]metricsquery.WorkUnitMetricValue, error) {
	if metricName == "" {
		return nil, errors.New("metric name must not be empty")
	}
	qCtx, cancel := context.WithTimeout(ctx, r.queryTimeout)
	defer cancel()
	entry, err := r.acquire(qCtx)
	if err != nil {
		return nil, err
	}
	var invalidate bool
	defer func() { r.release(entry, invalidate) }()
	vals, err := entry.q.QueryLatestByWorkUnit(qCtx, xid, metricName)
	invalidate = err != nil && ctx.Err() == nil
	return vals, err
}

func (r *lazyClickHouseReader) acquire(ctx context.Context) (*pooledQuerier, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, errors.New("clickhouse metrics reader is closed")
	}
	if r.querier != nil {
		r.querier.inUse++
		return r.querier, nil
	}
	opts, err := r.resolveOptions(ctx)
	if err != nil {
		return nil, err
	}
	conn, err := r.connect(ctx, opts)
	if err != nil {
		return nil, err
	}
	q, err := metricsquery.NewClickHouse(conn)
	if err != nil {
		return nil, err
	}
	r.querier = &pooledQuerier{q: q, inUse: 1}
	return r.querier, nil
}

func (r *lazyClickHouseReader) resolveOptions(ctx context.Context) (*clickhouse.Options, error) {
	if r.getter == nil && r.newGetter != nil {
		var err error
		if r.getter, err = r.newGetter(); err != nil && !clickhouse.Configured() {
			return nil, fmt.Errorf("failed to initialize component CR getter: %w", err)
		}
	}
	if r.getter == nil {
		if clickhouse.Configured() {
			logging.Warn(ctx, "Kubernetes component client unavailable; falling back to static ClickHouse configuration")
			return componentconfig.ResolveOptions(ctx, componentconfig.Source{Enabled: false})
		}
		return nil, errors.New("component getter constructor is nil")
	}
	return componentconfig.ResolveOptions(ctx, componentconfig.Source{Enabled: true, Namespace: r.namespace, Getter: r.getter, Secrets: r})
}

func (r *lazyClickHouseReader) GetSecretValue(ctx context.Context, ns, name, key string) (string, error) {
	if r.secrets == nil {
		if r.newSecretReader == nil {
			return "", errors.New("secret reader constructor is nil")
		}
		var err error
		if r.secrets, err = r.newSecretReader(); err != nil {
			return "", fmt.Errorf("failed to initialize kubernetes secret reader: %w", err)
		}
	}
	return r.secrets.GetSecretValue(ctx, ns, name, key)
}

func (r *lazyClickHouseReader) release(entry *pooledQuerier, invalidate bool) {
	r.mu.Lock()
	entry.inUse--
	if invalidate && r.querier == entry {
		r.querier, entry.retired = nil, true
	}
	closeNow := entry.retired && entry.inUse == 0
	r.mu.Unlock()
	if closeNow {
		_ = entry.q.Close()
	}
}

func (r *lazyClickHouseReader) Close() error {
	r.mu.Lock()
	entry := r.querier
	r.closed, r.querier = true, nil
	if entry != nil {
		entry.retired = true
	}
	closeNow := entry != nil && entry.inUse == 0
	r.mu.Unlock()
	if !closeNow {
		return nil
	}
	return entry.q.Close()
}
