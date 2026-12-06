package board

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Regression (agent-message-queue-szmf): audit finding F6 — the 7-day
// window start moved between projection passes while the sums stayed, so
// two views of the same spend claimed different time ranges. The window
// belongs to the read that made the sum: WithUsage stamps [WindowFrom,
// WindowTo] once and attachUsage deep-copies the stored view without
// advancing either field on subsequent reads.
func TestWithUsageStampsAStableWindowRange(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	rep := usage.Report{
		Now: t0,
		Accounts: []usage.Account{{
			Key: "claude:home-a", Harness: usage.Claude,
			Sessions: []usage.Session{{
				Harness: usage.Claude, ID: "sess-1",
			}},
		}},
	}
	m := WithUsage(Model{}, rep, usage.Mapping{})
	if m.Usage == nil || len(m.Usage.Fleet) == 0 {
		t.Fatalf("no fleet usage from the report")
	}
	for _, w := range m.Usage.Fleet {
		var span time.Duration
		switch w.Label {
		case "last 5 h":
			span = 5 * time.Hour
		case "last 7 d":
			span = 7 * 24 * time.Hour
		default:
			t.Fatalf("unexpected window label %q", w.Label)
		}
		if !w.WindowFrom.Equal(t0.Add(-span)) {
			t.Errorf("%s: WindowFrom = %s, want %s", w.Label, w.WindowFrom, t0.Add(-span))
		}
		if !w.WindowTo.Equal(t0) {
			t.Errorf("%s: WindowTo = %s, want %s (the read clock)", w.Label, w.WindowTo, t0)
		}
	}
}

// Regression (agent-message-queue-szmf): a quiet pass yields the same
// facts digest. WindowFrom is zeroed in the digest here; the added
// WindowTo is omitted entirely (omitzero), so the v5 algorithm does not
// change and FactsDigestVersion stays at v5.
func TestFactsDigestZeroesWindowTo(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	rows := []Usage{
		{Window: "5h", Label: "last 5 h", WindowFrom: at.Add(-5 * time.Hour), WindowTo: at},
		{Window: "7d", Label: "last 7 d", WindowFrom: at.Add(-7 * 24 * time.Hour), WindowTo: at},
	}
	got := usageRowsFacts(rows)
	for _, r := range got {
		if !r.WindowFrom.IsZero() || !r.WindowTo.IsZero() {
			t.Errorf("digest not zeroed: %+v", r)
		}
	}
}
