package board

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
		cfg := usage.DefaultConfig(home)
		cfg.Homes = map[string][]string{usage.Claude: {home}}
		rep := usage.Read(cfg, now, []string{"/work/demo"}, nil)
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
	// Owner acceptance of lf55: the same model on four billing kinds
	// retains three independent money figures and a tokens-only row.
	rep.Accounts = append(rep.Accounts, mkHome(t, usage.KindSubscription, 500000, true), mkHome(t, usage.KindUnknown, 150000, false))
	m := WithUsage(withTestLabelKeyModel(Model{GeneratedAt: now}), rep, nil)
	p := buildCostPage(m.Usage, now)
	if len(p.Models) != 4 {
		t.Errorf("shared model has %d per-kind rows, want four", len(p.Models))
	}
	var text strings.Builder
	if err := WriteViewText(&text, m, "cost"); err != nil {
		t.Fatal(err)
	}
	_, models, _ := strings.Cut(text.String(), "by trailing model (7 d)")
	for _, want := range []string{"subscription estimate · not billed): $10.00", "metered): $0.01", "unknown kind): $3.00", "internal tokens): last 7 d: 250 fresh"} {
		if !strings.Contains(models, want) {
			t.Errorf("trailing model table lacks %q: %s", want, models)
		}
	}
	for _, row := range p.Models {
		switch {
		case strings.Contains(row.Harness, "internal tokens"):
			if strings.Contains(row.Cost, "$") || row.Share != "" || row.Output != "250" {
				t.Errorf("internal model row: %+v", row)
			}
		case !strings.Contains(row.Cost, "$") || row.Share != "all":
			t.Errorf("priced model row: %+v", row)
		}
	}
	// lf55: merely reading the same typed accounts again must not publish
	// a generation. Exercise every window the production projector emits.
	digest := func(rep usage.Report) string {
		return DigestFacts(Acquisition{Usage: WithUsage(Model{}, rep, nil).Usage})
	}
	before := digest(rep)
	rep.Now = rep.Now.Add(time.Minute)
	if digest(rep) != before {
		t.Error("a clock-only read changed the account-kind digest")
	}
	rep.Accounts = []usage.Account{metered}
	if digest(rep) == before {
		t.Error("removing internal spend did not change the digest")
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
