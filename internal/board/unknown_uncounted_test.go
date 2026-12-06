package board

import (
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Regression (agent-message-queue-szmf): audit finding F11 — a session
// read from an unsupported harness version carries Unknown on the per-
// session record but no usage rows. The account-level Unknown reason has
// to propagate so the floor/face can say "at least" or refuse a price;
// today the `!Counted() continue` short-circuit drops that reason before
// spendState.note records it.
func TestWithUsagePropagatesUnknownFromUncountedSession(t *testing.T) {
	rep := usage.Report{
		Accounts: []usage.Account{
			{
				Key:     "claude:home-a",
				Harness: usage.Claude,
				// The read saw one file, read none fully, and noted an
				// unverified version: a real report's shape for an
				// unsupported-version session.
				Files: 1, Read: 0, Unverified: 1,
				Sessions: []usage.Session{
					{
						Harness: usage.Claude,
						ID:      "sess-unknown-only",
						Unknown: "unsupported-version:999.0.0",
					},
				},
			},
		},
	}
	view := WithUsage(Model{}, rep, usage.Mapping{})
	if view.Usage == nil || len(view.Usage.Accounts) == 0 {
		t.Fatal("no account usage")
	}
	au := view.Usage.Accounts[0]
	if len(au.Other) == 0 {
		t.Fatal("no Other usage rows")
	}
	// The unknown reason must reach the fleet-level sum even though the
	// session contributed zero counts. Without that, an unsupported
	// version on a no-spend session would present a clean "$0.00" with no
	// warning.
	found := false
	for _, w := range au.Other {
		if w.Label == "last 7 d" && w.Unknown != "" {
			found = true
			if w.Unknown != "unsupported-version:999.0.0" {
				t.Errorf("Unknown = %q, want %q", w.Unknown, "unsupported-version:999.0.0")
			}
		}
	}
	if !found {
		t.Errorf("7d Other row carries Unknown = %+v, want unsupported-version reason", au.Other)
	}
	if !au.Partial {
		t.Errorf("account not marked partial when an unsupported version is present")
	}
}

// Named exception to file ownership (lead mail 2026-12-06T09:03:39Z): the
// fleet-line "at least" lives on text_usage.go which is otherwise slice
// E's; B1 edits the single prepend at line 65. An account whose only
// counted records are of an unverified version has no lower bound: at
// least $0.00 says the reading is a floor on spend, which is not what an
// unverified version means. Drive writeCost directly on such a view.
func TestWriteCostWithUnknownOnlyDropsAtLeast(t *testing.T) {
	u := &UsageView{
		Fleet: []Usage{
			{Window: "5h", Label: "last 5 h", Partial: true, Unknown: "unsupported-version:999.0.0"},
			{Window: "7d", Label: "last 7 d", Partial: true, Unknown: "unsupported-version:999.0.0"},
		},
	}
	var b strings.Builder
	writeCost(&b, u)
	out := b.String()
	if strings.Contains(out, "at least") {
		t.Errorf("unknown-only fleet line still says 'at least':\n%s", out)
	}
	if !strings.Contains(out, "spent unknown") {
		t.Errorf("unknown-only fleet line should print 'spent unknown', got: %q", out)
	}
}

// The same condition on a row that DOES hold a cost keeps the "at least"
// prefix: the regression guard fires only on the Unknown-only case.
func TestWriteCostWithPartialAndCostKeepsAtLeast(t *testing.T) {
	cost := 0.02
	u := &UsageView{
		Fleet: []Usage{
			{Window: "5h", Label: "last 5 h", Partial: true, CostUSD: &cost, CostKind: usage.ListPrice},
			{Window: "7d", Label: "last 7 d", Partial: true, CostUSD: &cost, CostKind: usage.ListPrice},
		},
	}
	var b strings.Builder
	writeCost(&b, u)
	if !strings.Contains(b.String(), "at least ") {
		t.Errorf("priced partial row lost its 'at least': %q", b.String())
	}
}
