package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Regression for the post-merge review of PR #3076: every page must stop
// treating a reached limit as current once its reset time has passed.
func TestReachedLimitHonorsResetOnEveryPage(t *testing.T) {
	now := time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		reset time.Time
		want  bool
	}{
		{name: "one minute ago", reset: now.Add(-time.Minute), want: false},
		{name: "one minute ahead", reset: now.Add(time.Minute), want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limit := usage.Limit{Kind: "reached", Name: "five_hour", ResetsAt: &tc.reset, AsOf: now.Add(-time.Hour)}
			view := &UsageView{
				Fleet:    []Usage{{Window: usage.Window5h}},
				Accounts: []AccountUsage{{Key: "codex:account", Harness: usage.Codex, Limits: []usage.Limit{limit}}},
			}

			status := buildPage(Model{GeneratedAt: now, Usage: view}, "")
			if got := len(status.Limits) == 1 && status.Limits[0].Reached; got != tc.want {
				t.Errorf("Status reached = %v, want %v", got, tc.want)
			}
			usagePages := accountLimitPages(view, now)
			if got := len(usagePages) == 1 && len(usagePages[0].Lines) == 1 && usagePages[0].Lines[0].Reached; got != tc.want {
				t.Errorf("Usage reached = %v, want %v", got, tc.want)
			}
			seat := RosterAgent{RosterEntry: RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live"}, LimitReached: &limit}
			floor := newStation(&Model{}, seat, false, now, DefaultConfig(), now)
			if got := floor.State == StationLimit; got != tc.want {
				t.Errorf("Floor reached = %v, want %v (state %s)", got, tc.want, floor.State)
			}
			if got := teamOrgSeatLimit(seat, now) != ""; got != tc.want {
				t.Errorf("team page reached = %v, want %v", got, tc.want)
			}
		})
	}

	// Review of 6bb32c1d7: newer account activity makes a limit Past, but
	// Floor must retain its explanatory note until the reset passes.
	reset := now.Add(time.Hour)
	limit := usage.Limit{Kind: "reached", Name: "five_hour", Past: true, ResetsAt: &reset, AsOf: now.Add(-2 * time.Hour)}
	seat := RosterAgent{RosterEntry: RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live"}, LimitReached: &limit, AccountActiveAt: now.Add(-time.Hour)}
	station := newStation(&Model{}, seat, false, now, DefaultConfig(), now)
	if !strings.Contains(station.LimitNote, "the account was active since then") {
		t.Errorf("Floor limit note = %q, want the newer account activity explanation", station.LimitNote)
	}
}
