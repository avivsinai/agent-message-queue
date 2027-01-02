package board

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

const wantClaudeNoWindowNumbers = "No 5-hour or weekly limits were reported for this account. Some Claude accounts report no numbers even when the status line is connected."

// Regression: a wired no-numbers reading must not add rewiring advice.
func TestClaudeNoWindowNumbersUsesNeutralTextAndHTML(t *testing.T) {
	checkClaudeNoWindowWording(t, usage.Limit{
		Kind: "unknown", Source: "claude-statusline", Reason: "windows not reported by the harness",
	})
}

// Regression: the previously saved relay-off reason needs the same neutral
// rendering; wiring is not proved by its absence of window numbers.
func TestClaudeSavedRelayOffReasonUsesNeutralTextAndHTML(t *testing.T) {
	checkClaudeNoWindowWording(t, usage.Limit{Kind: "unknown", Source: "none", Reason: usage.ClaudeRelayOff})
}

func checkClaudeNoWindowWording(t *testing.T, limit usage.Limit) {
	t.Helper()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	account := usage.Account{Key: "claude:one", Harness: usage.Claude, RemoteKey: "person", Limits: []usage.Limit{limit}}
	if got := limitsLine(account.Limits, now, usage.Claude); got != wantClaudeNoWindowNumbers {
		t.Fatalf("text = %q; want %q", got, wantClaudeNoWindowNumbers)
	}
	view := WithUsage(Model{GeneratedAt: now}, usage.Report{Now: now, Accounts: []usage.Account{account}}, nil).Usage
	pages := accountLimitPages(view, now)
	if len(pages) != 1 || len(pages[0].Lines) != 1 || pages[0].Lines[0].Text != wantClaudeNoWindowNumbers {
		t.Fatalf("HTML lines = %+v; want only %q", pages, wantClaudeNoWindowNumbers)
	}
}
