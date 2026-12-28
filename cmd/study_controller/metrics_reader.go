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
	"io"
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
	querier         *metricsquery.Querier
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
	qCtx, cancel := context.WithTimeout(ctx, r.queryTimeout)
	defer cancel()
	q, err := r.getOrConnect(qCtx)
	if err != nil {
		return nil, err
	}
	vals, err := q.QueryLatestByWorkUnit(qCtx, xid, metricName)
	if err != nil && ctx.Err() == nil {
		r.invalidate(q)
	}
	return vals, err
}

func (r *lazyClickHouseReader) getOrConnect(ctx context.Context) (*metricsquery.Querier, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, errors.New("clickhouse metrics reader is closed")
	}
	if r.querier != nil {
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
		if c, ok := conn.(io.Closer); ok {
			_ = c.Close()
		}
		return nil, err
	}
	r.querier = q
	return q, nil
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

func (r *lazyClickHouseReader) invalidate(failed *metricsquery.Querier) {
	r.mu.Lock()
	same := r.querier == failed
	if same {
		r.querier = nil
	}
	r.mu.Unlock()
	if same {
		_ = failed.Close()
	}
}

func (r *lazyClickHouseReader) Close() error {
	r.mu.Lock()
	q := r.querier
	r.closed, r.querier = true, nil
	r.mu.Unlock()
	if q == nil {
		return nil
	}
	return q.Close()
}
