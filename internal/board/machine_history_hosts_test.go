package board

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func TestMultiHostUsageAggregationDeduplicatesAndReportsUnreachable(t *testing.T) {
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	hour := now.Add(-1 * time.Hour).Truncate(time.Hour)
	localCost := 1.00
	remoteLargerCost := 1.50
	remoteOnlyCost := 2.50

	localSnap := usage.HistoryViewSnapshot{
		Schema:     usage.HistoryViewSchema,
		SourceTime: now.Add(-1 * time.Minute),
		Merge: usage.HistoryMerge{
			Stats: usage.HistoryMergeStats{Revision: 10, Rows: 1},
			Buckets: []usage.HistoryBucket{
				{
					Time:     hour,
					Harness:  usage.Claude,
					Model:    "claude-sonnet-4-6",
					Cwd:      "/work/alpha",
					Session:  "shared-copied-session",
					CostKind: usage.ListPrice,
					Counts:   usage.Counts{In: 1000, Out: 500, Cost: &localCost, CostKind: usage.ListPrice},
				},
			},
		},
	}

	remoteSnap := usage.HostUsageSnapshot{
		Schema:      usage.HostUsageSchema,
		HostID:      "worker-1",
		GeneratedAt: now.Add(-2 * time.Minute),
		SourceTime:  now.Add(-2 * time.Minute),
		Revision:    5,
		Buckets: []usage.HostUsageBucket{
			// Copied session with a LARGER count on the remote host: larger count wins (2000, $1.50).
			{
				Time:       hour,
				Harness:    usage.Claude,
				Model:      "claude-sonnet-4-6",
				Project:    "alpha",
				SessionKey: usage.HostSessionKey(usage.Claude, "shared-copied-session"),
				CostKind:   usage.ListPrice,
				Counts:     usage.Counts{In: 1400, Out: 600, Cost: &remoteLargerCost, CostKind: usage.ListPrice},
			},
			// Unique remote session: summed into fleet + By host + By model.
			{
				Time:       hour,
				Harness:    usage.Codex,
				Model:      "gpt-5.4",
				Project:    "beta",
				SessionKey: usage.HostSessionKey(usage.Codex, "remote-only-session"),
				CostKind:   usage.ListPrice,
				Counts:     usage.Counts{In: 4000, Out: 1000, Cost: &remoteOnlyCost, CostKind: usage.ListPrice},
			},
		},
	}

	m := Model{
		labelKey:    testLabelKey,
		GeneratedAt: now,
		UsageState:  "ready",
		RemoteUsage: []usage.RemoteHostRecord{
			{Name: "worker-1", Status: "ok", FetchedAt: now, MaxAge: 30 * time.Minute, Snapshot: &remoteSnap},
			{Name: "worker-2", Status: "unreachable", FetchedAt: now, MaxAge: 30 * time.Minute, Error: "ssh timeout"},
		},
	}
	m = WithMachineHistorySnapshot(m, &localSnap)

	if m.MachineHistory == nil {
		t.Fatal("expected MachineHistory to be populated")
	}
	if !m.MachineHistory.Partial {
		t.Fatal("expected Partial=true when worker-2 is unreachable")
	}
	// Combined tokens: max(1500, 2000) + 5000 = 7000; combined cost: $1.50 + $2.50 = $4.00.
	if m.MachineHistory.TokenTotal == nil || m.MachineHistory.TokenTotal.Total != 7000 {
		t.Fatalf("combined tokens = %+v, want 7000", m.MachineHistory.TokenTotal)
	}
	if m.MachineHistory.CostUSD == nil || *m.MachineHistory.CostUSD != 4.00 {
		t.Fatalf("combined cost = %v, want 4.00", m.MachineHistory.CostUSD)
	}
	if len(m.MachineHistory.Hosts) != 3 {
		t.Fatalf("hosts = %d, want 3 (local, worker-1, worker-2)", len(m.MachineHistory.Hosts))
	}

	var text bytes.Buffer
	if err := WriteViewText(&text, m, "cost"); err != nil {
		t.Fatalf("WriteViewText(cost): %v", err)
	}
	out := text.String()
	for _, want := range []string{"at least 7k tokens", "at least $4.00", "By host:", "local:", "worker-1:", "worker-2: unreachable (ssh timeout)", "partial: host worker-2 unreachable (no reading; ssh timeout)"} {
		if !strings.Contains(out, want) {
			t.Errorf("text cost view missing %q:\n%s", want, out)
		}
	}

	var html bytes.Buffer
	if err := WriteHTML(&html, m, "amq-board --html"); err != nil {
		t.Fatalf("WriteHTML: %v", err)
	}
	htmlOut := html.String()
	for _, want := range []string{"at least $4.00", "at least 7k tokens", "By host", "worker-1", "worker-2", "partial: host worker-2 unreachable (no reading; ssh timeout)"} {
		if !strings.Contains(htmlOut, want) {
			t.Errorf("HTML cost view missing %q", want)
		}
	}
}
