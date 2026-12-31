package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func TestFetchRemoteUsageHostsHappyPathAndCadence(t *testing.T) {
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	cost := 0.50
	view := boardusage.HistoryViewSnapshot{
		Schema:     boardusage.HistoryViewSchema,
		SourceTime: now.Add(-1 * time.Minute),
		Merge: boardusage.HistoryMerge{
			Stats: boardusage.HistoryMergeStats{Revision: 3, Rows: 1},
			Buckets: []boardusage.HistoryBucket{
				{
					Time:     now.Add(-1 * time.Hour),
					Harness:  boardusage.Claude,
					Model:    "claude-sonnet-4-6",
					Cwd:      "/work/alpha",
					Session:  "sess-1",
					CostKind: boardusage.ListPrice,
					Counts:   boardusage.Counts{In: 100, Out: 50, Cost: &cost, CostKind: boardusage.ListPrice},
				},
			},
		},
	}
	snap, err := boardusage.BuildHostUsageSnapshot(view, "worker-1", "2026-12-01", now, "7d")
	if err != nil {
		t.Fatalf("BuildHostUsageSnapshot: %v", err)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	hosts := []boardusage.RemoteHostConfig{{
		Name:    "worker-1",
		Command: []string{"ssh", "worker-1", "amq-board", "usage-snapshot", "--json"},
		Timeout: 5 * time.Second,
		MaxAge:  30 * time.Minute,
	}}

	calls := 0
	runner := func(_ context.Context, _ []string) ([]byte, []byte, error) {
		calls++
		return raw, nil, nil
	}

	// First pull runs the command and schedules the next pull in 5 minutes.
	first := fetchRemoteUsageHosts(context.Background(), hosts, nil, now, runner)
	if calls != 1 || len(first) != 1 || first[0].Status != "ok" || first[0].Snapshot == nil {
		t.Fatalf("first pull = calls:%d rec:%+v", calls, first)
	}

	// Within 5 minutes, sync reuses the previous reading without running the command.
	cached := fetchRemoteUsageHosts(context.Background(), hosts, first, now.Add(2*time.Minute), runner)
	if calls != 1 || cached[0].Status != "ok" {
		t.Fatalf("expected cached reuse within 5m, got calls:%d rec:%+v", calls, cached)
	}

	// After 5 minutes, a failure doubles backoff to 10m.
	failRunner := func(_ context.Context, _ []string) ([]byte, []byte, error) {
		calls++
		return nil, []byte("connection refused"), errors.New("exit 255")
	}
	failed := fetchRemoteUsageHosts(context.Background(), hosts, cached, now.Add(6*time.Minute), failRunner)
	if calls != 2 || failed[0].Status != "unreachable" || failed[0].NextAttemptAt.Sub(now.Add(6*time.Minute)) != 10*time.Minute {
		t.Fatalf("unexpected failure backoff: calls:%d rec:%+v", calls, failed)
	}
}
