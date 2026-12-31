package board

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	facts "github.com/avivsinai/agent-message-queue/usage"
)

func TestPlanLimitsReplaceRolloutLimitsOnTheStrip(t *testing.T) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	home := "/home/u/.codex"
	acct := facts.Account{Provider: facts.ProviderCodex, Home: home}
	ev := facts.Evidence{Source: "codex-app-server", ObservedAt: now.Add(-time.Minute)}
	window := func(slot, kind string, mins int64, used float64) facts.Fact[facts.Window] {
		return facts.Fact[facts.Window]{Account: acct, Evidence: ev, Value: facts.Window{
			LimitID: "codex", Slot: slot, Reported: facts.Present, Kind: kind,
			DurationMinutes: facts.Some(mins), UsedPercent: facts.Some(used), ResetsAt: facts.Some(now.Add(2 * time.Hour)),
		}}
	}
	balance := func(amount facts.Field[string]) []facts.Fact[facts.Money] {
		return []facts.Fact[facts.Money]{{Account: acct, Evidence: ev, Value: facts.Money{
			LimitID: "codex", Kind: facts.MoneyBalance, Unit: "credits", Amount: amount, Unlimited: facts.Some(false),
		}}}
	}
	windows := []facts.Fact[facts.Window]{window("primary", facts.WindowWeekly, 10080, 12), window("secondary", facts.Window5h, 300, 37)}
	resets := now.Add(2 * time.Hour).Local().Format("15:04")
	for _, tc := range []struct {
		name   string
		r      facts.Result
		want   string
		status facts.Status
	}{
		{
			name:   "windows and credits",
			r:      facts.Result{Windows: windows, Money: balance(facts.Some("209.7055460214615"))},
			want:   "5 h 37% used, resets " + resets + " · weekly 12% used, resets " + resets + " · 209.7 credits · read 1 min ago",
			status: facts.StatusFresh,
		},
		{
			// Seen live with codex 0.163.0: a reply whose credits carried
			// "balance": null printed " credits" with no number.
			name:   "null balance",
			r:      facts.Result{Windows: windows, Money: balance(facts.Field[string]{Presence: facts.Null})},
			want:   "5 h 37% used, resets " + resets + " · weekly 12% used, resets " + resets + " · credit balance not reported in the app-server reply · read 1 min ago",
			status: facts.StatusFresh,
		},
		{
			// PR #1235 review: the collector can return valid facts and
			// a transport or cache-write failure from the same observation.
			name: "failed read with usable facts",
			r: facts.Result{Windows: windows, Money: balance(facts.Some("209.7055460214615")),
				Failures: []facts.Fact[facts.Failure]{{Account: acct, Evidence: ev,
					Value: facts.Failure{Code: facts.FailTimeout, Detail: "command timed out"}}}},
			want:   "5 h 37% used, resets " + resets + " · weekly 12% used, resets " + resets + " · 209.7 credits · last app-server read failed (command timed out) · read 1 min ago",
			status: facts.StatusPartial,
		},
		{
			// usage slice review finding 6: a cap without its amounts
			// printed "spend cap  of  used", and an unknown balance lost
			// its bucket name.
			name: "cap and balance not reported",
			r: facts.Result{Windows: windows, Money: []facts.Fact[facts.Money]{
				{Account: acct, Evidence: ev, Value: facts.Money{LimitID: "other", Kind: facts.MoneyBalance, Unit: "credits",
					Amount: facts.Field[string]{Presence: facts.Null}, Unlimited: facts.Some(false)}},
				{Account: acct, Evidence: ev, Value: facts.Money{LimitID: "codex", Kind: facts.MoneyCap,
					Amount: facts.Some("12.5"), Limit: facts.Field[string]{Presence: facts.Null}}},
			}},
			want: "5 h 37% used, resets " + resets + " · weekly 12% used, resets " + resets +
				" · other credit balance not reported in the app-server reply · spend cap not reported in the app-server reply · 3.0 credits as of 1 h ago · read 1 min ago",
			status: facts.StatusFresh,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep := usage.Report{Now: now, Accounts: []usage.Account{{
				Key: "codex:~/.codex", Harness: usage.Codex, Home: home,
				Limits: []usage.Limit{
					{Kind: "credits", Name: "credits", Balance: "3.0", AsOf: now.Add(-time.Hour), Source: "rollout"},
					{Kind: "unknown", Name: "windows", Source: "rollout", Reason: "windows not reported by this plan"},
				},
			}}}
			got := WithPlanLimits(testLabelKey, rep, tc.r, now).Accounts[0].Limits
			if line := limitsLine(got, now, "codex"); line != tc.want {
				t.Fatalf("strip = %q\nwant    %q", line, tc.want)
			}
			for _, l := range got {
				if tc.name == "cap and balance not reported" && l.Kind == "credits" && l.Bucket == "" {
					if l.Balance != "3.0" || l.Source != "rollout" {
						t.Errorf("unreported app-server balance replaced the rollout: %+v", l)
					}
					continue
				}
				if l.Source != appServer || l.Status != string(tc.status) {
					t.Errorf("limit %+v kept a rollout reading or lost its status", l)
				}
				if l.Kind == "credits" && l.Balance != "209.7055460214615" {
					t.Errorf("credits balance %q not kept verbatim", l.Balance)
				}
				if strings.Contains(l.Reason, "not reported by this plan") {
					t.Errorf("rollout guess kept beside the app-server reading: %+v", l)
				}
			}
		})
	}
}

// Regression: per-home Claude status-line quota was ignored because the
// projection selected only Codex. Harness identities stay per home.
func TestWithPlanLimitsKeepsHarnessFactsPerHome(t *testing.T) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	codexHome := "/codex-home"
	claudeHome := "/claude-home"
	ev := facts.Evidence{Source: "harness", ObservedAt: now.Add(-time.Minute)}
	window := func(provider, home string) facts.Fact[facts.Window] {
		return facts.Fact[facts.Window]{Account: facts.Account{Provider: provider, Home: home}, Evidence: ev, Value: facts.Window{
			Reported: facts.Present, Kind: facts.Window5h, DurationMinutes: facts.Some[int64](300),
			UsedPercent: facts.Some(20.0), ResetsAt: facts.Some(now.Add(time.Hour)),
		}}
	}
	identity := func(provider, home, typ, kind string) facts.Fact[facts.Identity] {
		a := facts.Account{Provider: provider, Home: home, Remote: "hash"}
		if provider == facts.ProviderClaude {
			a.Remote, a.Org = "", "hash"
		}
		return facts.Fact[facts.Identity]{Account: a, Evidence: ev,
			Value: facts.Identity{Type: facts.Some(typ), Plan: facts.Some("plan"), Kind: kind}}
	}
	rep := usage.Report{Now: now, Accounts: []usage.Account{
		{Key: "codex:home", Harness: usage.Codex, Provider: usage.Codex, Home: codexHome, RemoteKey: "hash"},
		{Key: "claude:home", Harness: usage.Claude, Provider: usage.Claude, Home: claudeHome},
	}}
	codexWindow := window(facts.ProviderCodex, codexHome)
	codexWindow.Account.Remote = "hash"
	factsIn := facts.Result{
		Windows:    []facts.Fact[facts.Window]{codexWindow, window(facts.ProviderClaude, claudeHome)},
		Identities: []facts.Fact[facts.Identity]{identity(facts.ProviderCodex, codexHome, "chatgpt", ""), identity(facts.ProviderClaude, claudeHome, "unused", facts.KindSubscription)},
	}
	got := WithPlanLimits(testLabelKey, rep, factsIn, now)
	for _, account := range got.Accounts {
		if len(account.Limits) != 1 || account.Limits[0].Kind != "window" || account.Limits[0].UsedPercent == nil || *account.Limits[0].UsedPercent != 20 {
			t.Errorf("%s plan facts = %+v", account.Harness, account.Limits)
		}
	}
	if got := got.Accounts[0]; got.Kind != usage.KindSubscription || got.KindSource != usage.KindSourceHarness {
		t.Errorf("codex identity dropped = %+v", got)
	}
	if got.Accounts[0].RemoteKey != "hash" || got.Accounts[0].Plan != "plan" {
		t.Errorf("codex identity = %+v", got.Accounts[0])
	}
	if got.Accounts[1].RemoteKey != "" || got.Accounts[1].Kind != usage.KindSubscription || got.Accounts[1].KindSource != usage.KindSourceHarness {
		t.Errorf("claude identity = %+v", got.Accounts[1])
	}
	if len(got.Accounts) != 2 {
		t.Fatal("homes were removed")
	}
}

// A matched historical account carries quota only through its session mark
// at the start of the observed status-line window. The same opaque account
// across homes coalesces without adding another provider fake identity.
func TestWithPlanLimitsJoinsClaudeHistoryAndMergesHomes(t *testing.T) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	path := filepath.ToSlash(filepath.Join("/claude", "projects", "work", "one.jsonl"))
	rep := usage.Report{Accounts: []usage.Account{
		{Key: "anthropic:12345678", Harness: usage.Claude, Provider: "anthropic", Home: "/claude", RemoteKey: "account-hash", OrgKey: "org-hash", Sessions: []usage.Session{{
			FilePath: path, Provider: "anthropic", AccountKey: "anthropic:12345678", RemoteKey: "account-hash", OrgKey: "org-hash",
			IdentityMarks: []usage.IdentityMark{{At: now.Add(-6 * time.Hour), RemoteKey: "account-hash", OrgKey: "org-hash"}},
		}}},
		{Key: "claude:other", Harness: usage.Claude, Provider: "anthropic", Home: "/other-claude", RemoteKey: "account-hash", OrgKey: "org-hash", Sessions: []usage.Session{{
			FilePath: "/other-claude/projects/work/two.jsonl", Provider: "anthropic", AccountKey: "anthropic:12345678", RemoteKey: "account-hash", OrgKey: "org-hash",
			IdentityMarks: []usage.IdentityMark{{At: now.Add(-90 * time.Minute), RemoteKey: "account-hash", OrgKey: "org-hash"}},
		}}},
	}}
	olderPath := filepath.ToSlash(filepath.Join("/other-claude", "projects", "work", "two.jsonl"))
	window := facts.Fact[facts.Window]{Account: facts.Account{Provider: facts.ProviderClaude, Home: "/claude", TranscriptPath: path},
		Evidence: facts.Evidence{Source: "claude-stream", ObservedAt: now},
		Value:    facts.Window{Reported: facts.Present, Kind: facts.Window5h, DurationMinutes: facts.Some[int64](300), UsedPercent: facts.Some(30.0)}}
	olderWindow := facts.Fact[facts.Window]{Account: facts.Account{Provider: facts.ProviderClaude, Home: "/other-claude", TranscriptPath: olderPath},
		Evidence: facts.Evidence{Source: "claude-statusline", ObservedAt: now.Add(-time.Minute)},
		Value:    facts.Window{Reported: facts.Present, Kind: facts.Window5h, DurationMinutes: facts.Some[int64](300), UsedPercent: facts.Some(25.0)}}
	identity := facts.Fact[facts.Identity]{Account: facts.Account{Provider: facts.ProviderClaude, Home: "/claude", Org: "org-hash"},
		Evidence: facts.Evidence{Source: "claude-auth-status", ObservedAt: now}, Value: facts.Identity{Kind: facts.KindSubscription, Plan: facts.Some("plan")}}
	declared := "anthropic:" + "account-hash"[:8]
	rep.Declared = map[string]usage.AccountConfig{declared: {Kind: usage.KindMetered, Label: "configured"}}
	r := facts.Result{Windows: []facts.Fact[facts.Window]{window, olderWindow}, Identities: []facts.Fact[facts.Identity]{identity}}
	got := WithPlanLimits(testLabelKey, rep, r, now)
	if len(got.Accounts) != 1 || len(got.Accounts[0].Sessions) != 2 || got.Accounts[0].Files != 0 {
		t.Fatalf("account homes/sessions did not coalesce: %+v", got.Accounts)
	}
	a := got.Accounts[0]
	if a.Key != "anthropic:12345678" || !slices.Equal(a.Homes, []string{"/other-claude"}) {
		t.Fatalf("merged key/homes = %+v", a)
	}
	if len(a.Limits) != 1 || a.Limits[0].UsedPercent == nil || *a.Limits[0].UsedPercent != 30 || a.Limits[0].Source != "claude-stream" {
		t.Fatalf("window-to-identity join = %+v", a.Limits)
	}
	if a.Kind != usage.KindMetered || a.KindSource != usage.KindSourceDeclared || a.Label != "configured" || a.Plan != "plan" || !a.Active {
		t.Fatalf("identity/provenance/active = %+v", a)
	}
}

func TestWithPlanLimitsPreservesInactiveLoginAfterIdentityChange(t *testing.T) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	rep := usage.Report{Now: now, Accounts: []usage.Account{{
		Key: "claude:home", Harness: usage.Claude, Home: "/claude",
		Sessions: []usage.Session{
			{Provider: "anthropic", AccountKey: "early", RemoteKey: "early", OrgKey: "org-one", FilePath: "/claude/session.jsonl", IdentityMarks: []usage.IdentityMark{{At: now.Add(-time.Hour), RemoteKey: "early", OrgKey: "org-one"}}},
			{Provider: "anthropic", AccountKey: "later", RemoteKey: "later", OrgKey: "org-two", FilePath: "/claude/session.jsonl", IdentityMarks: []usage.IdentityMark{{At: now.Add(-2 * time.Hour), RemoteKey: "later", OrgKey: "org-two"}}},
		},
	}}}
	identities := []facts.Fact[facts.Identity]{
		{Account: facts.Account{Provider: facts.ProviderClaude, Home: "/claude", Org: "org-one"}, Evidence: facts.Evidence{ObservedAt: now}, Value: facts.Identity{Kind: facts.KindSubscription}},
		{Account: facts.Account{Provider: facts.ProviderClaude, Home: "/claude", Org: "org-two"}, Evidence: facts.Evidence{ObservedAt: now.Add(-90 * time.Minute)}, Value: facts.Identity{Kind: facts.KindMetered}},
	}
	got := WithPlanLimits(testLabelKey, rep, facts.Result{Identities: identities}, now)
	for _, a := range got.Accounts {
		switch a.RemoteKey {
		case "early":
			if !a.Active || !slices.Equal(a.ActiveHomes, []string{"/claude"}) {
				t.Errorf("historically newer account not active: %+v", a)
			}
			if !a.LastIdentityAt.Equal(now) {
				t.Errorf("active identity timestamp = %v", a.LastIdentityAt)
			}
		case "later":
			if a.Active || len(a.ActiveHomes) != 0 || !a.LastIdentityAt.Equal(now.Add(-90*time.Minute)) {
				t.Errorf("older login should be retained inactive: %+v", a)
			}
		}
	}
}

// post-release review v0.113.2 finding U2: a week-old app-server snapshot
// replaced one-minute-old rollout limits and flagged the account with an
// undated "reached". Review finding: a recent snapshot also replaced a
// newer rollout balance and reached state. Keep its windows, but choose
// overlapping facts by their own observation times.
func TestPlanLimitsReplaceRolloutOnlyWhenTheSnapshotIsNotStale(t *testing.T) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	home := "/home/u/.codex"
	acct := facts.Account{Provider: facts.ProviderCodex, Home: home}
	for _, tc := range []struct {
		name     string
		age      time.Duration
		appLimit bool // the app-server reading is on the strip
	}{
		{"fresh windows with older balance and reached facts", 10 * time.Second, true},
		{"stale snapshot", 7 * 24 * time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := facts.Evidence{Source: "codex-app-server", ObservedAt: now.Add(-tc.age)}
			older := ev
			if tc.appLimit {
				older.ObservedAt = now.Add(-2 * time.Minute)
			}
			r := facts.Result{
				Windows: []facts.Fact[facts.Window]{{Account: acct, Evidence: ev, Value: facts.Window{
					LimitID: "codex", Slot: "primary", Reported: facts.Present, Kind: facts.Window5h,
					DurationMinutes: facts.Some[int64](300), UsedPercent: facts.Some(42.0)}}},
				Buckets: []facts.Fact[facts.Bucket]{{Account: acct, Evidence: older,
					Value: facts.Bucket{LimitID: "codex", Reached: facts.Some("primary")}}},
				Money: []facts.Fact[facts.Money]{{Account: acct, Evidence: older,
					Value: facts.Money{LimitID: "codex", Kind: facts.MoneyBalance, Amount: facts.Some("10.0")}}},
			}
			rollout := []usage.Limit{
				{Kind: "credits", Name: "credits", Balance: "3.0", AsOf: now.Add(-20 * time.Second), Source: "rollout"},
				{Kind: "reached", Name: "secondary", AsOf: now.Add(-20 * time.Second), Source: "rollout"},
			}
			rep := usage.Report{Now: now, Accounts: []usage.Account{{Key: "codex:~/.codex", Harness: usage.Codex, Home: home, Limits: rollout}}}
			app, credits, reached := false, false, false
			for _, l := range WithPlanLimits(testLabelKey, rep, r, now).Accounts[0].Limits {
				app = app || l.Source == appServer && l.Kind == "window"
				credits = credits || l.Kind == "credits" && l.Balance == "3.0" && l.Source == "rollout"
				reached = reached || l.Kind == "reached" && l.Name == "secondary" && l.Source == "rollout"
				if !tc.appLimit && l.Source == appServer {
					t.Fatalf("a stale app-server reading replaced rollout limits: %+v", l)
				}
			}
			if app != tc.appLimit || !credits || !reached {
				t.Fatalf("app-server windows %v (want %v), newer rollout credits %v, reached %v", app, tc.appLimit, credits, reached)
			}
		})
	}
}

// post-release review v0.113.2 finding U1 follow-up: a recovered journal
// marked every account "last app-server read failed" beside readings made in
// the same pass. Usage re-check of d19eaa3a: the skip also hid a journal
// that cannot be read, which stops every pass.
func TestPlanLimitsShowOnlyBlockingJournalFailures(t *testing.T) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	home := "/home/u/.codex"
	acct := facts.Account{Provider: facts.ProviderCodex, Home: home}
	ev := facts.Evidence{Source: "codex-app-server", ObservedAt: now.Add(-time.Minute)}
	for _, tc := range []struct {
		name  string
		code  string
		shown bool
	}{
		{"recovered journal", facts.FailJournalRecovered, false},
		{"unreadable journal", facts.FailJournal, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := facts.Result{
				Windows: []facts.Fact[facts.Window]{{Account: acct, Evidence: ev, Value: facts.Window{
					LimitID: "codex", Slot: "primary", Reported: facts.Present, Kind: facts.Window5h,
					DurationMinutes: facts.Some[int64](300), UsedPercent: facts.Some(42.0)}}},
				Failures: []facts.Fact[facts.Failure]{{Value: facts.Failure{Code: tc.code, Detail: "journal detail"}}},
			}
			rep := usage.Report{Now: now, Accounts: []usage.Account{{Key: "codex:~/.codex", Harness: usage.Codex, Home: home}}}
			shown := false
			for _, l := range WithPlanLimits(testLabelKey, rep, r, now).Accounts[0].Limits {
				shown = shown || strings.Contains(l.Reason, "journal unreadable")
			}
			if shown != tc.shown {
				t.Fatalf("journal failure shown = %v, want %v", shown, tc.shown)
			}
		})
	}
}

// Seen live with Codex 5 h limits: the app-server reported the used-up window
// and its reset, but the reached limit read "reset not reported".
func TestCodexReachedLimitTakesTheResetOfItsUsedUpWindows(t *testing.T) {
	now := time.Date(2026, 12, 28, 17, 40, 0, 0, time.UTC)
	home := "/home/u/.codex"
	acct := facts.Account{Provider: facts.ProviderCodex, Home: home}
	ev := facts.Evidence{Source: "codex-app-server", ObservedAt: now.Add(-5 * time.Minute)}
	fiveHour, weekly := now.Add(4*time.Hour), now.Add(6*24*time.Hour)
	window := func(kind string, mins int64, used float64, resets time.Time) facts.Fact[facts.Window] {
		return facts.Fact[facts.Window]{Account: acct, Evidence: ev, Value: facts.Window{
			LimitID: "codex", Slot: kind, Reported: facts.Present, Kind: kind,
			DurationMinutes: facts.Some(mins), UsedPercent: facts.Some(used), ResetsAt: facts.Some(resets),
		}}
	}
	for _, tc := range []struct {
		name, reached string
		weeklyUsed    float64
		want          *time.Time
	}{
		{"5 h window used up", "rate_limit_reached", 31, &fiveHour},
		{"both windows used up", "rate_limit_reached", 100, &weekly},
		{"credits, not a window", "workspace_owner_credits_depleted", 31, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep := usage.Report{Now: now, Accounts: []usage.Account{{Key: "codex:~/.codex", Harness: usage.Codex, Home: home}}}
			got := reachedLimit(WithPlanLimits(testLabelKey, rep, facts.Result{
				Windows: []facts.Fact[facts.Window]{window(facts.Window5h, 300, 100, fiveHour), window(facts.WindowWeekly, 10080, tc.weeklyUsed, weekly)},
				Buckets: []facts.Fact[facts.Bucket]{{Account: acct, Evidence: ev, Value: facts.Bucket{LimitID: "codex", Reached: facts.Some(tc.reached)}}},
			}, now).Accounts[0].Limits, now)
			if got == nil {
				t.Fatal("no reached limit")
			}
			if (got.ResetsAt == nil) != (tc.want == nil) || tc.want != nil && !got.ResetsAt.Equal(*tc.want) {
				t.Fatalf("reset = %v, want %v", got.ResetsAt, tc.want)
			}
		})
	}
}
