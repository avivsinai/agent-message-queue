package usage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHostUsageSnapshotBuildVerifyAndMonotonicMerge(t *testing.T) {
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	cost := 1.25
	view := HistoryViewSnapshot{
		Schema:     HistoryViewSchema,
		SourceTime: now.Add(-2 * time.Minute),
		Merge: HistoryMerge{
			Stats: HistoryMergeStats{Revision: 42, Rows: 2},
			Buckets: []HistoryBucket{
				{
					Time:     now.Add(-1 * time.Hour),
					Harness:  Claude,
					Model:    "claude-sonnet-4-6",
					Cwd:      "/home/worker/workspace/alpha-project",
					Session:  "native-secret-session-id-12345",
					CostKind: ListPrice,
					Counts:   Counts{In: 1000, Out: 500, CacheRead: 2000, Cost: &cost, CostKind: ListPrice},
				},
				{
					Time:     now.Add(-10 * 24 * time.Hour), // outside 7d window
					Harness:  Codex,
					Model:    "gpt-5.4",
					Cwd:      "/home/worker/workspace/old-project",
					Session:  "old-session",
					CostKind: ListPrice,
					Counts:   Counts{In: 500, Out: 100, Cost: &cost, CostKind: ListPrice},
				},
			},
		},
	}

	snap, err := BuildHostUsageSnapshot(view, "worker-box", "2026-12-01", now, "7d")
	if err != nil {
		t.Fatalf("BuildHostUsageSnapshot: %v", err)
	}
	if len(snap.Buckets) != 1 {
		t.Fatalf("buckets = %d, want 1 (7d window)", len(snap.Buckets))
	}
	if snap.Buckets[0].Project != "alpha-project" {
		t.Fatalf("project = %q, want alpha-project", snap.Buckets[0].Project)
	}
	if strings.Contains(snap.Buckets[0].SessionKey, "native-secret") {
		t.Fatalf("session_key leaked raw session id: %q", snap.Buckets[0].SessionKey)
	}
	if err := VerifyHostUsageSnapshot(snap); err != nil {
		t.Fatalf("VerifyHostUsageSnapshot: %v", err)
	}

	// Older snapshot never replaces a newer cached snapshot.
	older := snap
	older.SourceTime = snap.SourceTime.Add(-10 * time.Minute)
	older.Revision = 41
	merged := MergeRemoteHosts(
		[]RemoteHostRecord{{Name: "worker-1", Status: "ok", Snapshot: &snap}},
		[]RemoteHostRecord{{Name: "worker-1", Status: "ok", Snapshot: &older}},
	)
	if len(merged) != 1 || !merged[0].Snapshot.SourceTime.Equal(snap.SourceTime) {
		t.Fatalf("older snapshot replaced newer one: %+v", merged)
	}

	// Pull cadence: 5m after success; 10m -> 20m -> 30m after failures.
	if got := RemoteHostNextAttempt(now, 0).Sub(now); got != 5*time.Minute {
		t.Fatalf("success cadence = %s, want 5m", got)
	}
	if got := RemoteHostNextAttempt(now, 1).Sub(now); got != 10*time.Minute {
		t.Fatalf("1st failure backoff = %s, want 10m", got)
	}
	if got := RemoteHostNextAttempt(now, 2).Sub(now); got != 20*time.Minute {
		t.Fatalf("2nd failure backoff = %s, want 20m", got)
	}
	if got := RemoteHostNextAttempt(now, 5).Sub(now); got != 30*time.Minute {
		t.Fatalf("capped failure backoff = %s, want 30m", got)
	}
}

func TestLoadSettingsRemoteHostsRequiresArgList(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, ".amq", "board.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	raw := `{
		"usage": {
			"hosts": [
				{
					"name": "worker-1",
					"command": ["ssh", "worker-1", "amq-board", "usage-snapshot", "--json"],
					"timeout": "10s",
					"max_age": "45m"
				},
				{
					"name": "string-cmd",
					"command": "ssh worker-2 amq-board usage-snapshot --json"
				},
				{
					"name": "local",
					"command": ["echo"]
				}
			]
		}
	}`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := LoadSettings(cfgPath, home)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if len(st.Hosts) != 1 {
		t.Fatalf("hosts = %d, want 1 (warnings=%v)", len(st.Hosts), st.Warnings)
	}
	got := st.Hosts[0]
	if got.Name != "worker-1" || got.Timeout != 10*time.Second || got.MaxAge != 45*time.Minute {
		t.Fatalf("unexpected host config: %+v", got)
	}
	if len(st.Warnings) != 2 {
		t.Fatalf("warnings = %v, want 2", st.Warnings)
	}
}
