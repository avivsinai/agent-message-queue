package board

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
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
func TestPlanLimitsGroupsReadAccountsBeforeJoiningObservedStatusline(t *testing.T) {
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
	orgHash := usage.RemoteKey("claude", "org-two")
	remoteHash := usage.RemoteKey("claude", "two\x00org-two")
	t.Logf("synthetic reader sessions=%+v", rep.Accounts[0].Sessions)
	got := WithPlanLimits(testLabelKey, rep, facts.Result{
		Windows: []facts.Fact[facts.Window]{{Account: facts.Account{Provider: facts.ProviderClaude, Home: home, TranscriptPath: canonicalTestPath(path)}, Evidence: evidence,
			Value: facts.Window{Reported: facts.Present, Kind: facts.Window5h, DurationMinutes: facts.Some[int64](300), UsedPercent: facts.Some(40.0), ResetsAt: facts.Some(now.Add(time.Hour))}}},
	}, now)
	for _, a := range got.Accounts {
		if a.RemoteKey != remoteHash {
			continue
		}
		if a.Provider != "anthropic" || a.Key != "anthropic:"+remoteHash[:8] || a.OrgKey != orgHash {
			t.Fatalf("account identity = %+v", a)
		}
		if a.Kind != usage.KindSubscription || a.KindSource != "statusline" || len(a.Limits) != 1 || a.Limits[0].UsedPercent == nil || *a.Limits[0].UsedPercent != 40 {
			t.Fatalf("status-line window at identity observation = %+v (newest mark at or before observed read: %+v)", a.Limits, a.Sessions[0].IdentityMarks)
		}
		counts, _ := a.Sessions[0].Totals(now.Add(-7*24*time.Hour), now)
		if counts.Fresh() != 200 {
			t.Fatalf("session spend was recomputed = %+v", counts)
		}
		return
	}
	t.Fatalf("group for login at observed read missing: %+v", got.Accounts)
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
	got := WithPlanLimits(testLabelKey, rep, facts.Result{Windows: []facts.Fact[facts.Window]{fact}}, now)
	if len(got.Accounts) != 2 {
		t.Fatalf("historical account was dropped: %+v", got.Accounts)
	}
	a := got.Accounts[0]
	if a.Active || a.Limits[0].Status != string(facts.StatusFresh) || a.Limits[0].UsedPercent == nil {
		t.Fatalf("inactive unread login with future reset = %+v", a)
	}
}

// ksb5: organization-only auth classified both logins.
func TestSharedOrganizationDoesNotIdentifyEitherLogin(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	home := "/claude"
	mark := func(remote string, at time.Time) []usage.IdentityMark {
		return []usage.IdentityMark{{At: at, RemoteKey: remote, OrgKey: "shared-org"}}
	}
	rep := usage.Report{Accounts: []usage.Account{{Harness: usage.Claude, Home: home, Sessions: []usage.Session{
		{Provider: "anthropic", AccountKey: "anthropic:old", RemoteKey: "old", OrgKey: "shared-org", FilePath: "/claude/old.jsonl", IdentityMarks: mark("old", now.Add(-time.Hour))},
		{Provider: "anthropic", AccountKey: "anthropic:current", RemoteKey: "current", OrgKey: "shared-org", FilePath: "/claude/current.jsonl", IdentityMarks: mark("current", now.Add(-time.Minute))},
	}}}}
	auth := facts.Fact[facts.Identity]{Account: facts.Account{Provider: facts.ProviderClaude, Home: home, Org: "shared-org"},
		Evidence: facts.Evidence{ObservedAt: now}, Value: facts.Identity{Kind: facts.KindSubscription, Plan: facts.Some("team")}}
	got := WithPlanLimits(testLabelKey, rep, facts.Result{Identities: []facts.Fact[facts.Identity]{auth}}, now)
	for _, a := range got.Accounts {
		if a.Kind != usage.KindUnknown || a.Plan != "" {
			t.Errorf("shared organization assigned %s/%s to %s", a.Kind, a.Plan, a.Key)
		}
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
			Provider: "anthropic", AccountKey: "anthropic:remote", RemoteKey: "remote", OrgKey: "org", FilePath: "/claude/current.jsonl",
			IdentityMarks: []usage.IdentityMark{{At: now, RemoteKey: "remote", OrgKey: "org"}},
		}},
	}}}
	auth := facts.Fact[facts.Identity]{Account: facts.Account{Provider: facts.ProviderClaude, Home: "/claude", Org: "org"},
		Evidence: facts.Evidence{ObservedAt: now}, Value: facts.Identity{Kind: facts.KindSubscription}}
	projected := WithPlanLimits(testLabelKey, rep, facts.Result{Identities: []facts.Fact[facts.Identity]{auth}}, now)
	view := WithUsage(Model{}, projected, usage.Mapping{}).Usage
	if view == nil || len(view.Accounts) != 1 {
		t.Fatalf("view accounts = %+v", view)
	}
	a := view.Accounts[0]
	if a.Key != "anthropic:remote" || a.Provider != "anthropic" || a.Label != "work" || !a.Active || !slices.Equal(a.ActiveHomes, []string{"/claude"}) || a.Unattributed || a.RemoteKey != "remote" || a.Kind != usage.KindSubscription || a.KindSource != usage.KindSourceHarness || a.Limits == nil || !view.HeldSince.IsZero() {
		t.Fatalf("view account identity = %+v", a)
	}
}

// zrqx: the subscription read succeeded, but the ID-less home lost its plan,
// its status-line window, and its declared account label in the published view.
func TestClaudeHomeAccountCarriesSubscriptionAndQuota(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	home := "/claude-home"
	key := "anthropic@" + home
	path := home + "/projects/demo/session.jsonl"
	rep := usage.Report{Now: now, Accounts: []usage.Account{{Harness: usage.Claude, Home: home,
		Sessions: []usage.Session{{Harness: usage.Claude, Provider: "anthropic", FilePath: path}},
	}}, Declared: map[string]usage.AccountConfig{key: {Label: "Research"}}}
	id := facts.Account{Provider: facts.ProviderClaude, Home: home, Org: "org-hash"}
	window := facts.Account{Provider: facts.ProviderClaude, Home: home, TranscriptPath: path}
	r := facts.Result{
		Identities: []facts.Fact[facts.Identity]{{Account: id, Value: facts.Identity{Kind: facts.KindSubscription, Plan: facts.Some("team")}, Evidence: facts.Evidence{ObservedAt: now.Add(-time.Minute)}}},
		Windows:    []facts.Fact[facts.Window]{{Account: window, Value: facts.Window{Kind: facts.WindowWeekly, Reported: facts.Present, UsedPercent: facts.Some(95.0), DurationMinutes: facts.Some[int64](10080), ResetsAt: facts.Some(now.Add(time.Hour))}, Evidence: facts.Evidence{ObservedAt: now}}},
	}
	t.Run("one observed organization", func(t *testing.T) {
		got := WithPlanLimits(testLabelKey, rep, r, now)
		a := got.Accounts[0]
		if len(got.Accounts) != 1 || a.Key != key || a.Unattributed || a.Kind != usage.KindSubscription || a.Plan != "team" || a.OrgKey != id.Org || a.RemoteKey != "" || !a.Active || a.Label != "Research" || len(a.Limits) != 1 || a.Limits[0].UsedPercent == nil || *a.Limits[0].UsedPercent != 95 {
			t.Fatalf("home subscription and quota: %+v", a)
		}
		view := WithUsage(withTestLabelKeyModel(Model{GeneratedAt: now}), got, nil)
		if len(accountNearCap(view, now)) != 1 || !strings.Contains(quotaHeadline(view.Usage.Accounts, now), "5% left") {
			t.Fatal("current weekly allowance missing from first look or floor")
		}
	})
	t.Run("two observed organizations", func(t *testing.T) {
		previous := r.Identities[0]
		previous.Account.Org = "previous-org"
		previous.Evidence.ObservedAt = now.Add(-time.Hour)
		r.Identities = append(r.Identities, previous)
		priorWindow := r.Windows[0]
		priorWindow.Evidence.ObservedAt = now.Add(-30 * time.Minute)
		priorWindow.Value.Kind = facts.Window5h
		priorWindow.Value.DurationMinutes = facts.Some[int64](300)
		r.Windows = append(r.Windows, priorWindow)
		got := WithPlanLimits(testLabelKey, rep, r, now)
		a := got.Accounts[0]
		if len(got.Accounts) != 1 || a.Key != key || a.Unattributed || a.Kind != usage.KindUnknown || a.Plan != "" || a.OrgKey != "" || !a.Active || !a.LastIdentityAt.Equal(r.Identities[0].Evidence.ObservedAt) || len(a.Limits) != 1 || a.Limits[0].WindowMinutes != 10080 {
			t.Fatalf("mixed home spend and current login window: %+v", a)
		}
	})
	t.Run("sole native owner and a different auth organization", func(t *testing.T) {
		dir := t.TempDir()
		transcript := filepath.Join(dir, "projects", "demo", "one.jsonl")
		if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
			t.Fatal(err)
		}
		rows := `{"type":"session-owner","sessionId":"one","accountUuid":"native","organizationUuid":"native-org"}
{"type":"assistant","sessionId":"one","cwd":"/work","timestamp":"2026-12-06T11:59:00Z","version":"2.1.267","message":{"id":"answer","model":"claude-opus-4-8","usage":{"input_tokens":100}}}
`
		if err := os.WriteFile(transcript, []byte(rows), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(transcript, now, now); err != nil {
			t.Fatal(err)
		}
		report := usage.Read(usage.Config{Homes: map[string][]string{usage.Claude: {dir}}}, now, []string{"/work"}, nil)
		auth := r.Identities[0]
		auth.Account.Home = dir
		joined := WithPlanLimits(testLabelKey, report, facts.Result{Identities: []facts.Fact[facts.Identity]{auth}}, now)
		a := joined.Accounts[0]
		if len(joined.Accounts) != 1 || a.RemoteKey == "" || a.OrgKey == auth.Account.Org || a.Kind != usage.KindSubscription || a.KindSource != "home-login" || a.Plan != "team" {
			t.Fatalf("single owner did not receive compatible home login: %+v", a)
		}
	})
}

// xmvs: the empty listing and the usage row used different keys for one pi home.
func TestPiHomeUsesOneKeyForListingAndUsage(t *testing.T) {
	userHome := t.TempDir()
	home := filepath.Join(userHome, ".pi")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "pi")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(userHome, "board.json")
	if err := os.WriteFile(settings, []byte(`{"usage":{"accounts":{"pi@~/.pi":{"kind":"internal"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := usage.LoadSettings(settings, userHome)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Config.Homes = map[string][]string{usage.Pi: {home}}
	rep := usage.Read(cfg.Config, time.Now(), nil, nil)
	rep.Accounts = append(rep.Accounts, usage.Account{Harness: usage.Pi, Home: alias,
		Sessions: []usage.Session{{ID: "one", Provider: "pi", Harness: usage.Pi}}})
	want := "pi@" + canonicalTestPath(home)
	rows := WithPlanLimits(testLabelKey, rep, facts.Result{}, time.Now()).Accounts
	if len(rows) != 1 || rows[0].Key != want || rows[0].Kind != usage.KindInternal || !rows[0].Listed || len(rows[0].Sessions) != 1 {
		t.Fatalf("one declared pi home with listing and usage expected: %+v", rows)
	}
}
