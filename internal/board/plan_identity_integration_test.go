package board

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	facts "github.com/avivsinai/agent-message-queue/usage"
)

func canonicalTestPath(path string) string {
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return path
	}
	return canonical
}

// The transcript reader groups sessions inside a home. This end-to-end check
// exercises the account projection after the real Claude parse, rather than
// supplying already-grouped Account rows that the reader does not produce.
func TestPlanLimitsGroupsReadAccountsBeforeJoiningStatusline(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	home := t.TempDir()
	path := filepath.Join(home, "projects", "-work", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	rows := `{"type":"user","timestamp":"2026-12-06T06:50:00Z","sessionId":"session","cwd":"/work","version":"2.1.267","accountUuid":"one","organizationUuid":"org-one","message":{"content":[{"type":"tool_result","tool_use_id":"tool"}]}}
{"type":"assistant","timestamp":"2026-12-06T06:51:00Z","sessionId":"session","cwd":"/work","version":"2.1.267","message":{"id":"message-one","model":"claude-opus-4-8","usage":{"input_tokens":100}}}
{"type":"user","timestamp":"2026-12-06T07:20:00Z","sessionId":"session","cwd":"/work","version":"2.1.267","accountUuid":"two","organizationUuid":"org-two","message":{"content":[{"type":"tool_result","tool_use_id":"tool"}]}}
{"type":"assistant","timestamp":"2026-12-06T07:21:00Z","sessionId":"session","cwd":"/work","version":"2.1.267","message":{"id":"message-two","model":"claude-opus-4-8","usage":{"input_tokens":200}}}
`
	if err := os.WriteFile(path, []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	configuredHome := filepath.Join(t.TempDir(), "claude-link")
	if err := os.Symlink(home, configuredHome); err != nil {
		t.Fatal(err)
	}
	rep := usage.Read(usage.Config{Homes: map[string][]string{usage.Claude: {configuredHome}}, BudgetWall: time.Second}, now, []string{"/work"}, nil)
	if len(rep.Accounts) != 1 || len(rep.Accounts[0].Sessions) != 2 {
		t.Fatalf("precondition: actual reader accounts = %+v", rep.Accounts)
	}
	evidence := facts.Evidence{Source: "claude-statusline", ObservedAt: now}
	orgHash := usage.RemoteKey("claude", "org-one")
	remoteHash := usage.RemoteKey("claude", "one\x00org-one")
	got := WithPlanLimits(rep, facts.Result{
		Windows: []facts.Fact[facts.Window]{{Account: facts.Account{Provider: facts.ProviderClaude, Home: home, TranscriptPath: canonicalTestPath(path)}, Evidence: evidence,
			Value: facts.Window{Reported: facts.Present, Kind: facts.Window5h, DurationMinutes: facts.Some[int64](300), UsedPercent: facts.Some(40.0), ResetsAt: facts.Some(now.Add(time.Hour))}}},
		Identities: []facts.Fact[facts.Identity]{{Account: facts.Account{Provider: facts.ProviderClaude, Home: configuredHome, Org: orgHash}, Evidence: evidence,
			Value: facts.Identity{Kind: facts.KindSubscription, Plan: facts.Some("plan")}}},
	}, now)
	for _, a := range got.Accounts {
		if a.RemoteKey != remoteHash {
			continue
		}
		if a.Provider != "anthropic" || a.Key != "anthropic:"+remoteHash[:8] || a.OrgKey != orgHash || a.Kind != usage.KindSubscription || a.Plan != "plan" {
			t.Fatalf("account identity = %+v", a)
		}
		if len(a.Limits) != 1 || a.Limits[0].UsedPercent == nil || *a.Limits[0].UsedPercent != 40 {
			t.Fatalf("status-line window at window start = %+v (mark at first user event before window start: %+v)", a.Limits, a.Sessions[0].IdentityMarks)
		}
		counts, _ := a.Sessions[0].Totals(now.Add(-7*24*time.Hour), now)
		if counts.Fresh() != 100 {
			t.Fatalf("session spend was recomputed = %+v", counts)
		}
		return
	}
	t.Fatalf("group for beginning-of-window login missing: %+v", got.Accounts)
}

func TestPlanLimitsRetainsInactiveAccountUntilReset(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	path := "/claude/projects/-work/session.jsonl"
	account := usage.Account{Harness: usage.Claude, Home: "/claude", Provider: "anthropic", RemoteKey: "remote-a", OrgKey: "org-a",
		Limits: []usage.Limit{{Kind: "unknown", Source: "none", Reason: "limit unknown (status line relay off)"}},
		Sessions: []usage.Session{{Harness: usage.Claude, Provider: "anthropic", RemoteKey: "remote-a", OrgKey: "org-a", FilePath: path,
			IdentityMarks: []usage.IdentityMark{{At: now.Add(-6 * time.Hour), RemoteKey: "remote-a", OrgKey: "org-a"}}}},
	}
	other := account
	other.Sessions = []usage.Session{{Harness: usage.Claude, Provider: "anthropic", RemoteKey: "remote-b", OrgKey: "org-b", FilePath: path,
		IdentityMarks: []usage.IdentityMark{{At: now.Add(-10 * time.Minute), RemoteKey: "remote-b", OrgKey: "org-b"}}}}
	rep := usage.Report{Now: now, Accounts: []usage.Account{account, other}}
	fact := facts.Fact[facts.Window]{Account: facts.Account{Provider: facts.ProviderClaude, Home: "/claude", TranscriptPath: path},
		Evidence: facts.Evidence{Source: "claude-statusline", ObservedAt: now.Add(-45 * time.Minute)},
		Value: facts.Window{Reported: facts.Present, Kind: facts.Window5h, DurationMinutes: facts.Some[int64](300),
			UsedPercent: facts.Some(20.0), ResetsAt: facts.Some(now.Add(time.Hour))}}
	got := WithPlanLimits(rep, facts.Result{Windows: []facts.Fact[facts.Window]{fact}}, now)
	if len(got.Accounts) != 2 {
		t.Fatalf("historical account was dropped: %+v", got.Accounts)
	}
	a := got.Accounts[0]
	if a.Active || a.Limits[0].Status != string(facts.StatusFresh) || a.Limits[0].UsedPercent == nil {
		t.Fatalf("inactive unread login with future reset = %+v", a)
	}
}

func TestPlanLimitsAmbiguousOrganizationDoesNotActivateBothLogins(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	home := "/claude"
	mark := func(remote string, at time.Time) []usage.IdentityMark {
		return []usage.IdentityMark{{At: at, RemoteKey: remote, OrgKey: "shared-org"}}
	}
	rep := usage.Report{Accounts: []usage.Account{{Harness: usage.Claude, Home: home, Sessions: []usage.Session{
		{Provider: "anthropic", AccountKey: "anthropic:old", RemoteKey: "old", OrgKey: "shared-org", IdentityMarks: mark("old", now.Add(-time.Hour))},
		{Provider: "anthropic", AccountKey: "anthropic:current", RemoteKey: "current", OrgKey: "shared-org", IdentityMarks: mark("current", now.Add(-time.Minute))},
	}}}}
	auth := facts.Fact[facts.Identity]{Account: facts.Account{Provider: facts.ProviderClaude, Home: home, Org: "shared-org"},
		Evidence: facts.Evidence{ObservedAt: now}, Value: facts.Identity{Kind: facts.KindSubscription}}
	got := WithPlanLimits(rep, facts.Result{Identities: []facts.Fact[facts.Identity]{auth}}, now)
	for _, a := range got.Accounts {
		if a.RemoteKey == "old" && a.Active || a.RemoteKey == "current" && !a.Active {
			t.Fatalf("organization-only auth activated multiple logins: %+v", a)
		}
	}
}

func TestPlanLimitsAccountFieldsReachView(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	rep := usage.Report{Now: now, Accounts: []usage.Account{{
		Harness: usage.Claude, Home: "/claude", Provider: "anthropic", Label: "work", ActiveHomes: []string{"/claude"},
		RemoteKey: "remote", OrgKey: "org", Sessions: []usage.Session{{
			Provider: "anthropic", AccountKey: "anthropic:remote", RemoteKey: "remote", OrgKey: "org",
			IdentityMarks: []usage.IdentityMark{{At: now, RemoteKey: "remote", OrgKey: "org"}},
		}},
	}}}
	auth := facts.Fact[facts.Identity]{Account: facts.Account{Provider: facts.ProviderClaude, Home: "/claude", Org: "org"},
		Evidence: facts.Evidence{ObservedAt: now}, Value: facts.Identity{Kind: facts.KindSubscription}}
	projected := WithPlanLimits(rep, facts.Result{Identities: []facts.Fact[facts.Identity]{auth}}, now)
	view := WithUsage(Model{}, projected, usage.Mapping{}).Usage
	if view == nil || len(view.Accounts) != 1 {
		t.Fatalf("view accounts = %+v", view)
	}
	a := view.Accounts[0]
	if a.Key != "anthropic:remote" || a.Provider != "anthropic" || a.Label != "work" || !a.Active || !slices.Equal(a.ActiveHomes, []string{"/claude"}) || a.Unattributed || a.RemoteKey != "remote" || a.Kind != usage.KindSubscription || a.KindSource != usage.KindSourceHarness || a.Limits == nil || !view.HeldSince.IsZero() {
		t.Fatalf("view account identity = %+v", a)
	}
}
