package board

import "testing"

// Regression (agent-message-queue-szmf): audit finding F5 — an unknown
// executable records harness:"other" (harness.go:333-353). Floor must show
// one accurate sentence instead of the generic "no usage reader": the
// adapter or harness-bridge choice the owner needs.
func TestHarnessNotMeasuredWhyForOther(t *testing.T) {
	u := &UsageView{Accounts: []AccountUsage{{Key: "pi:home-a", Harness: "pi"}}}
	a := RosterAgent{
		RosterEntry: RosterEntry{Harness: "other"},
	}
	got := harnessNotMeasuredWhy(a, u)
	want := "Unrecognized executable ('other') with no ready session record; load a harness bridge or launch through a known adapter to measure usage."
	if got != want {
		t.Errorf("why = %q, want %q", got, want)
	}
}
