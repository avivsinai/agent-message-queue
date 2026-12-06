package board

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	facts "github.com/avivsinai/agent-message-queue/usage"
)

// Staff finding 2: an observation belongs to the login at its observation,
// even if that session is younger than the whole reported rolling window.
func TestJoinStatuslineQuotasUsesNewestObservedLogin(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	path := "/home/projects/demo/session.jsonl"
	older, newer := "older-remote", "newer-remote"
	accounts := []usage.Account{
		{Provider: "anthropic", Harness: usage.Claude, Home: "/home", RemoteKey: older, OrgKey: "older-org", Sessions: []usage.Session{{
			Harness: usage.Claude, FilePath: path, RemoteKey: older, OrgKey: "older-org",
			IdentityMarks: []usage.IdentityMark{{RemoteKey: older, OrgKey: "older-org", At: now.Add(-2 * time.Minute)}},
		}}},
		{Provider: "anthropic", Harness: usage.Claude, Home: "/home", RemoteKey: newer, OrgKey: "newer-org", Sessions: []usage.Session{{
			Harness: usage.Claude, FilePath: path, RemoteKey: newer, OrgKey: "newer-org",
			IdentityMarks: []usage.IdentityMark{{RemoteKey: newer, OrgKey: "newer-org", At: now.Add(-time.Minute)}},
		}}},
	}
	evidence := facts.Evidence{Source: "claude-statusline", ObservedAt: now}
	r := facts.Result{Windows: []facts.Fact[facts.Window]{
		{Account: facts.Account{Provider: facts.ProviderClaude, Home: "/home", TranscriptPath: path}, Evidence: evidence, Value: facts.Window{Reported: facts.Present, Kind: facts.Window5h, DurationMinutes: facts.Some[int64](300)}},
		{Account: facts.Account{Provider: facts.ProviderClaude, Home: "/home", TranscriptPath: path}, Evidence: evidence, Value: facts.Window{Reported: facts.Present, Kind: facts.WindowWeekly, DurationMinutes: facts.Some[int64](10080)}},
	}}
	got := joinStatuslineQuotas(accounts, r)
	for _, w := range got.Windows {
		if w.Account.Remote != newer || w.Account.Org != "newer-org" {
			t.Errorf("duration=%v joined to %q instead of newest observed login %q", w.Value.DurationMinutes, w.Account.Remote, newer)
		}
	}
	// A mark after the snapshot did not yet own this reading. Later marks
	// cannot mutate the prior observation's identity in the cache.
	accounts[0].Sessions[0].IdentityMarks[0].At = now.Add(-time.Minute)
	accounts[1].Sessions[0].IdentityMarks[0].At = now.Add(time.Minute)
	got = joinStatuslineQuotas(accounts, r)
	for _, w := range got.Windows {
		if w.Account.Remote != older {
			t.Errorf("future mark won observation: %+v", w.Account)
		}
	}
}

func TestStatuslineJoinWithNoPriorMarkStaysWithHome(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	path := "/home/projects/demo/session.jsonl"
	accounts := []usage.Account{{Provider: "anthropic", Harness: usage.Claude, Home: "/home", RemoteKey: "remote", Sessions: []usage.Session{{
		Harness: usage.Claude, FilePath: path, RemoteKey: "remote", IdentityMarks: []usage.IdentityMark{{RemoteKey: "remote", At: now.Add(time.Minute)}},
	}}}}
	r := facts.Result{Windows: []facts.Fact[facts.Window]{{Account: facts.Account{Provider: facts.ProviderClaude, Home: "/home", TranscriptPath: path}, Evidence: facts.Evidence{ObservedAt: now}, Value: facts.Window{Reported: facts.Present, DurationMinutes: facts.Some[int64](300)}}}}
	got := joinStatuslineQuotas(accounts, r)
	if got.Windows[0].Account.Remote != "" || got.Windows[0].Account.Home != "/home" {
		t.Fatalf("reading was reattributed without prior evidence: %+v", got.Windows)
	}
}
