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

package metricsquery

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/go-cmp/cmp"

	"xmanager_cloud/test/metrics/infra"
)

type metricInsertRow struct {
	xid, workUnitID, executionID, step int64
	jobName, replicaID, metricName     string
	value                              float64
	timestamp                          time.Time
}

func locateClickHouseSchema(t *testing.T) string {
	t.Helper()
	if srcDir := os.Getenv("TEST_SRCDIR"); srcDir != "" {
		for _, ws := range []string{os.Getenv("TEST_WORKSPACE"), "_main", "xmanager_cloud"} {
			if p := filepath.Join(srcDir, ws, "deploy", "clickhouse", "schema.sql"); ws != "" {
				if _, err := os.Stat(p); err == nil {
					return p
				}
			}
		}
	}
	p := filepath.Join("..", "..", "deploy", "clickhouse", "schema.sql")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("schema.sql not found at %s: %v", p, err)
	}
	return p
}

func insertMetricRows(ctx context.Context, t *testing.T, conn driver.Conn, rows []metricInsertRow) {
	t.Helper()
	batch, err := conn.PrepareBatch(ctx,
		"INSERT INTO xmc_metrics (xid, work_unit_id, execution_id, job_name, replica_id, metric_name, metric_value, step, timestamp)")
	if err != nil {
		t.Fatalf("PrepareBatch() error = %v", err)
	}
	for _, r := range rows {
		if err := batch.Append(r.xid, r.workUnitID, r.executionID, r.jobName, r.replicaID, r.metricName, r.value, r.step, r.timestamp); err != nil {
			t.Fatalf("batch.Append() error = %v", err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatalf("batch.Send() error = %v", err)
	}
}

func TestQueryBestByWorkUnitClickHouseIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping ClickHouse integration test in short mode")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	chNode, err := infra.StartClickHouse(ctx, nil)
	if err != nil {
		t.Fatalf("StartClickHouse() error = %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		_ = chNode.Conn.Close()
		_ = chNode.Container.Terminate(cleanupCtx)
	})
	if err := infra.ExecuteSQLScript(ctx, chNode.Conn, locateClickHouseSchema(t), "localhost:9092"); err != nil {
		t.Fatalf("ExecuteSQLScript() error = %v", err)
	}

	baseTS := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	ts := func(sec int) time.Time { return baseTS.Add(time.Duration(sec) * time.Second) }
	row := func(xid, wid, exec int64, job, rep, metric string, val float64, step int64, sec int) metricInsertRow {
		return metricInsertRow{xid: xid, workUnitID: wid, executionID: exec, jobName: job, replicaID: rep, metricName: metric, value: val, step: step, timestamp: ts(sec)}
	}

	insertMetricRows(ctx, t, chNode.Conn, []metricInsertRow{
		// WU 1: conflicting executions across replicas (replica 1 stale exec=1 must not mix with exec=2).
		row(1, 1, 1, "worker", "0", "acc", 0.99, 10, 1),
		row(1, 1, 1, "worker", "1", "acc", 0.95, 10, 2),
		row(1, 1, 2, "worker", "0", "acc", 0.40, 10, 10),
		// WU 2: multi-replica + multi-job avg at step 5 -> 0.40 (max ts=22); step 10 -> 0.80.
		row(1, 2, 1, "worker", "0", "acc", 0.20, 5, 20),
		row(1, 2, 1, "worker", "1", "acc", 0.40, 5, 22),
		row(1, 2, 1, "eval", "0", "acc", 0.60, 5, 21),
		row(1, 2, 1, "worker", "0", "acc", 0.80, 10, 30),
		// WU 3: real zero (0.0) preserved vs missing.
		row(1, 3, 1, "worker", "0", "acc", 0.0, 1, 40),
		// WU 4: tie on equal value across steps -> highest step wins.
		row(1, 4, 1, "worker", "0", "acc", 0.50, 10, 55),
		row(1, 4, 1, "worker", "0", "acc", 0.50, 20, 50),
		// WU 5: exec=2 NaN masks stale exec=1 0.99; +Inf ignored; finite replica avg kept (0.60).
		row(1, 5, 1, "worker", "0", "acc", 0.99, 1, 60),
		row(1, 5, 2, "worker", "0", "acc", math.NaN(), 1, 61),
		row(1, 5, 1, "worker", "0", "acc", math.Inf(1), 2, 62),
		row(1, 5, 1, "worker", "0", "acc", math.NaN(), 3, 63),
		row(1, 5, 1, "worker", "1", "acc", 0.60, 3, 64),
		// WU 6: only non-finite values -> omitted.
		row(1, 6, 1, "worker", "0", "acc", math.NaN(), 1, 70),
		row(1, 6, 1, "worker", "0", "acc", math.Inf(-1), 2, 71),
		// Different metric on xid=1 and different study xid=2 -> isolated.
		row(1, 1, 3, "worker", "0", "loss", 0.01, 10, 80),
		row(2, 1, 1, "worker", "0", "acc", 0.99, 1, 90),
		// xid=3: latest step differs from maximize-best (step 5=0.95, step 10=0.35 averaged across replicas),
		// plus conflicting executions at highest step (exec=1 0.90 ignored when exec=2 logs 0.25) and real 0.0.
		row(3, 1, 1, "worker", "0", "acc", 0.95, 5, 100),
		row(3, 1, 1, "worker", "0", "acc", 0.20, 10, 105),
		row(3, 1, 1, "worker", "1", "acc", 0.50, 10, 106),
		row(3, 2, 1, "worker", "0", "acc", 0.90, 20, 110),
		row(3, 2, 2, "worker", "0", "acc", 0.25, 20, 111),
		row(3, 3, 1, "worker", "0", "acc", 0.0, 7, 115),
		// xid=3 WU 4: latest step has only NaN (exec=2 masks exec=1) -> falls back to previous finite step 4.
		row(3, 4, 1, "worker", "0", "acc", 0.65, 4, 120),
		row(3, 4, 1, "worker", "0", "acc", 0.99, 8, 121),
		row(3, 4, 2, "worker", "0", "acc", math.NaN(), 8, 122),
	})

	q, err := NewClickHouse(chNode.Conn)
	if err != nil {
		t.Fatalf("NewClickHouse() error = %v", err)
	}
	tests := []struct {
		name, metric string
		xid          int64
		goal         Goal
		want         []WorkUnitMetricValue
	}{
		{
			name: "xid 1 maximize", xid: 1, metric: "acc", goal: GoalMaximize,
			want: []WorkUnitMetricValue{
				{WorkUnitID: 1, Value: 0.40, Step: 10, Timestamp: ts(10)},
				{WorkUnitID: 2, Value: 0.80, Step: 10, Timestamp: ts(30)},
				{WorkUnitID: 3, Value: 0.0, Step: 1, Timestamp: ts(40)},
				{WorkUnitID: 4, Value: 0.50, Step: 20, Timestamp: ts(50)},
				{WorkUnitID: 5, Value: 0.60, Step: 3, Timestamp: ts(64)},
			},
		},
		{
			name: "xid 1 minimize", xid: 1, metric: "acc", goal: GoalMinimize,
			want: []WorkUnitMetricValue{
				{WorkUnitID: 1, Value: 0.40, Step: 10, Timestamp: ts(10)},
				{WorkUnitID: 2, Value: 0.40, Step: 5, Timestamp: ts(22)},
				{WorkUnitID: 3, Value: 0.0, Step: 1, Timestamp: ts(40)},
				{WorkUnitID: 4, Value: 0.50, Step: 20, Timestamp: ts(50)},
				{WorkUnitID: 5, Value: 0.60, Step: 3, Timestamp: ts(64)},
			},
		},
		{
			name: "xid 2 isolated", xid: 2, metric: "acc", goal: GoalMaximize,
			want: []WorkUnitMetricValue{{WorkUnitID: 1, Value: 0.99, Step: 1, Timestamp: ts(90)}},
		},
	}
	floatOpt := cmp.Comparer(func(a, b float64) bool { return math.Abs(a-b) < 1e-9 })
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := q.QueryBestByWorkUnit(ctx, tt.xid, tt.metric, tt.goal)
			if err != nil {
				t.Fatalf("QueryBestByWorkUnit() error = %v", err)
			}
			if diff := cmp.Diff(tt.want, got, floatOpt); diff != "" {
				t.Errorf("QueryBestByWorkUnit() mismatch (-want +got):\n%s", diff)
			}
		})
	}

	latestTests := []struct {
		name, metric string
		xid          int64
		want         []WorkUnitMetricValue
	}{
		{"latest xid 1 dedup avg zero and NaN masking", "acc", 1, []WorkUnitMetricValue{
			{WorkUnitID: 1, Value: 0.40, Step: 10, Timestamp: ts(10)},
			{WorkUnitID: 2, Value: 0.80, Step: 10, Timestamp: ts(30)},
			{WorkUnitID: 3, Value: 0.0, Step: 1, Timestamp: ts(40)},
			{WorkUnitID: 4, Value: 0.50, Step: 20, Timestamp: ts(50)},
			{WorkUnitID: 5, Value: 0.60, Step: 3, Timestamp: ts(64)},
		}},
		{"latest xid 3 highest step differs from best", "acc", 3, []WorkUnitMetricValue{
			{WorkUnitID: 1, Value: 0.35, Step: 10, Timestamp: ts(106)},
			{WorkUnitID: 2, Value: 0.25, Step: 20, Timestamp: ts(111)},
			{WorkUnitID: 3, Value: 0.0, Step: 7, Timestamp: ts(115)},
			{WorkUnitID: 4, Value: 0.65, Step: 4, Timestamp: ts(120)},
		}},
		{"latest xid 2 isolated", "acc", 2, []WorkUnitMetricValue{{WorkUnitID: 1, Value: 0.99, Step: 1, Timestamp: ts(90)}}},
	}
	for _, tt := range latestTests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := q.QueryLatestByWorkUnit(ctx, tt.xid, tt.metric)
			if err != nil {
				t.Fatalf("QueryLatestByWorkUnit() error = %v", err)
			}
			if diff := cmp.Diff(tt.want, got, floatOpt); diff != "" {
				t.Errorf("QueryLatestByWorkUnit() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}
