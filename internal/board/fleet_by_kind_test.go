package board

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Regression (agent-message-queue-hgqq / lead 10:16:59 #1): a quiet pass
// on a held view must end when the hold expires, otherwise the held
// figure would never age out. commitStateFrom's quiet path is gated on
// !holdExpired so commit runs, mergePublishedUsage returns next, and the
// next pass is quiet again.
func TestPublishPassEndsTheQuietHoldAfterExpiry(t *testing.T) {
	st, projectID := acquisitionTestStore(t)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	initial := Acquisition{
		ProjectID: projectID,
		Input:     Input{Now: now.Add(-time.Hour), Config: DefaultConfig()},
		Usage: &UsageView{
			HeldSince: now.Add(-16 * time.Minute),
			Fleet:     []Usage{{Window: "5h", Label: "last 5 h", Fresh: 100}},
			Accounts:  []AccountUsage{{Key: "claude:home-a", Other: []Usage{{Fresh: 100}}}},
		},
	}
	snap, err := st.PublishPass(context.Background(), initial, Snapshot{}, func() time.Time { return now.Add(-time.Hour) })
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	// The held snapshot keeps prev's HeldSince with the stored facts. A
	// new acquisition whose spend is partial with the SAME facts digest
	// would normally take the quiet path — but the hold expired 1 min
	// before now, so commit runs and next replaces prev.
	acq := Acquisition{
		ProjectID: projectID,
		Input:     snap.Input,
		Usage: &UsageView{
			Fleet:    []Usage{{Window: "5h", Label: "last 5 h", Fresh: 1}},
			Accounts: []AccountUsage{{Key: "claude:home-a", Other: []Usage{{Fresh: 1}}, Partial: true}},
		},
		UsageState: snap.UsageState,
	}
	acq.Input.Now = now
	// PublishPass's caller presents the stored snapshot at the quiet-pass
	// boundary. Hold the acquisition's source facts and effective projection
	// settings constant so this snapshot records the matching marker, as the
	// lead-named regression requires; the only elapsed fact is HeldSince.
	snap.FactsDigest = acq.factsMarker()
	got, err := st.PublishPass(context.Background(), acq, snap, func() time.Time { return now })
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if got.Usage == nil {
		t.Fatal("expected the acquisition's usage to be published")
	}
	if got.Usage.HeldSince != (time.Time{}) {
		t.Errorf("HeldSince = %v, want zero (hold expired)", got.Usage.HeldSince)
	}
	if f := got.Usage.Fleet[0].Fresh; f != 1 {
		t.Errorf("Fleet.Fresh = %d, want the acquisition's partial 1, not the held 100", f)
	}
}

// Regression (agent-message-queue-hgqq): per-kind rows sum to Fleet in
// every window, including when one account has a future-reset limit
// (which moves the account's own row but never the trailing fleet's).
func TestFleetByKindSumsToFleetAcrossWindows(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	reset := now.Add(48 * time.Hour).Unix()
	mkHome := func(t *testing.T, kind usage.AccountKind, out int, withLimit bool) usage.Account {
		t.Helper()
		// Use usage.Read on a fixture home to build one account.
		home := t.TempDir()
		const sid = "aaaaaaaa-0000-4000-8000-000000000001"
		extra := ""
		if withLimit {
			extra = `,"quotaLimits":{"status":"rejected","resetsAt":` + fmtInt(reset) + `,"rateLimitType":"seven_day"}`
		}
		line := `{"type":"assistant","timestamp":"` + now.Add(-time.Hour).Format(time.RFC3339Nano) + `","sessionId":"` + sid + `","cwd":"/work/demo","version":"2.1.300","message":{"id":"msg_ok","model":"claude-opus-5-5","usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":` + fmtInt(int64(out)) + `}}` + extra + `}`
		writeClaudeFile(t, home, sid, line)
		rep := usage.Read(usage.Config{
			Homes: map[string][]string{usage.Claude: {home}},
		}, now, []string{"/work/demo"}, nil)
		a := rep.Accounts[0]
		a.Kind = kind
		return a
	}

	metered := mkHome(t, usage.KindMetered, 500, true)
	internal := mkHome(t, usage.KindInternal, 250, false)
	rep := usage.Report{Now: now, Accounts: []usage.Account{metered, internal}}
	view := WithUsage(Model{}, rep, nil).Usage
	if len(view.FleetByKind) != 2 {
		t.Fatalf("fleet kinds = %+v, want metered+internal", view.FleetByKind)
	}
	for _, fk := range view.FleetByKind {
		for i := range fk.Usage {
			if fk.Usage[i].Fresh == 0 {
				t.Errorf("kind %s has empty window %s", fk.Kind, fk.Usage[i].Window)
			}
		}
	}
	// FleetByKind per-window sums to Fleet.
	for i, totalRow := range view.Fleet {
		var freshSum int64
		for _, fk := range view.FleetByKind {
			freshSum += fk.Usage[i].Fresh
		}
		if freshSum != totalRow.Fresh {
			t.Errorf("window %s: per-kind Fresh sum = %d, want Fleet.Fresh = %d", totalRow.Window, freshSum, totalRow.Fresh)
		}
	}
	// Fixed kind order: subscription, metered, internal, unknown;
	// subscription is absent (no account), so the first row is metered.
	if view.FleetByKind[0].Kind != usage.KindMetered {
		t.Errorf("kind 0 = %s, want metered", view.FleetByKind[0].Kind)
	}
	if view.FleetByKind[1].Kind != usage.KindInternal {
		t.Errorf("kind 1 = %s, want internal", view.FleetByKind[1].Kind)
	}
}

func fmtInt(n int64) string {
	return strconv.FormatInt(n, 10)
}

// writeClaudeFile drops one assistant line into home's project dir for
// sid. The line is the caller's JSON; one file per call.
func writeClaudeFile(t *testing.T, home, sid, body string) {
	t.Helper()
	path := filepath.Join(home, "projects", "-work-demo", sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
