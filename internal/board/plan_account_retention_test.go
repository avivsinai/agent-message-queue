package board

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	facts "github.com/avivsinai/agent-message-queue/usage"
)

// C gate #3: a pi home can spend through different providers, whose owner
// declarations must not compete as one home-wide account.
func TestPlanLimitsSplitsPiProvidersAndAppliesDeclarationPrecedence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("home aliases require symlinks")
	}
	remote := "444444444444444444444444444444444444444d44444444444444444444444444444444"
	home := t.TempDir()
	alias := filepath.Join(t.TempDir(), "home-alias")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	canonicalHome := canonicalTestPath(home)
	r := usage.Report{Accounts: []usage.Account{{
		Key: "pi@" + alias, Harness: usage.Pi, Home: alias, Provider: "pi",
		Sessions: []usage.Session{
			{Harness: usage.Pi, ID: "one", Provider: "internal-gpu", AccountKey: "internal-gpu:" + remote[:8], RemoteKey: remote, FilePath: "/sessions/one"},
			{Harness: usage.Pi, ID: "two", Provider: "anthropic", AccountKey: "anthropic@" + alias, FilePath: "/sessions/two"},
		},
	}}, Declared: map[string]usage.AccountConfig{
		"internal-gpu@" + canonicalHome: {Kind: usage.KindMetered, Label: "home"},
		"internal-gpu:" + remote[:8]:    {Kind: usage.KindSubscription, Label: "key"},
		"internal-gpu:" + remote:        {Kind: usage.KindInternal, Label: "full"},
		"anthropic@" + canonicalHome:    {Kind: usage.KindMetered, Label: "anthropic"},
	}}
	got := WithPlanLimits(testLabelKey, r, facts.Result{}, time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC))
	if len(got.Accounts) != 2 {
		t.Fatalf("accounts=%+v", got.Accounts)
	}
	for _, a := range got.Accounts {
		if a.KindSource != usage.KindSourceDeclared {
			t.Errorf("declaration not applied: %+v", a)
		}
		if a.Unattributed {
			t.Errorf("attributed provider became residual: %+v", a)
		}
		switch a.Provider {
		case "internal-gpu":
			if a.Kind != usage.KindInternal || a.Label != "full" {
				t.Errorf("specific owner declaration lost: %+v", a)
			}
		case "anthropic":
			if a.Kind != usage.KindMetered || a.Label != "anthropic" {
				t.Errorf("home declaration lost through symlink: %+v", a)
			}
		default:
			t.Errorf("unknown provider row: %+v", a)
		}
	}
}

// C gate #4: identity projections are not another physical read. Exactly one
// representative retains the list which explains a measured seat's file.
func TestPlanLimitsPreservesHomeListingOnOneRepresentative(t *testing.T) {
	for _, withResidual := range []bool{false, true} {
		sessions := []usage.Session{{
			Harness: usage.Claude, ID: "one", Provider: "anthropic", RemoteKey: "one", AccountKey: "anthropic:one", FilePath: "/one",
		}, {
			Harness: usage.Claude, ID: "two", Provider: "anthropic", RemoteKey: "two", AccountKey: "anthropic:two", FilePath: "/two",
		}}
		if withResidual {
			sessions = append(sessions, usage.Session{Harness: usage.Claude, ID: "residual", FilePath: "/residual"})
		}
		rep := usage.Report{Accounts: []usage.Account{{
			Harness: usage.Claude, Home: "/home", Provider: "anthropic", Sessions: sessions,
			Listed: true, ListedIDs: []string{"one", "two", "residual"},
			Files: 3, Read: 3,
		}}}
		got := WithPlanLimits(testLabelKey, rep, facts.Result{}, time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC))
		var listed int
		for _, a := range got.Accounts {
			if a.Listed {
				listed++
				if !slices.Equal(a.ListedIDs, []string{"one", "two", "residual"}) {
					t.Errorf("residual=%v listing=%+v", withResidual, a)
				}
			}
		}
		if listed != 1 {
			t.Fatalf("residual=%v listed representatives=%d, want 1: %+v", withResidual, listed, got.Accounts)
		}
	}
}

// C gate #5: a cap- or credit-producing account is live quota even if it has
// no project session or rolled window reading in the requested window.
func TestPlanLimitsRetainsMoneyOnlyCodexAccount(t *testing.T) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	remote := facts.RemoteKey(facts.ProviderCodex, "account")
	home := "/codex-home"
	mf := facts.Fact[facts.Money]{
		Account:  facts.Account{Provider: facts.ProviderCodex, Remote: remote, Home: home},
		Value:    facts.Money{Kind: facts.MoneyCap, LimitID: "codex-extra", Unit: "usd", Amount: facts.Some("5"), Limit: facts.Some("10"), ResetsAt: facts.Some(now.Add(time.Hour))},
		Evidence: facts.Evidence{ObservedAt: now.Add(-2 * time.Minute)},
	}
	got := WithPlanLimits(testLabelKey, usage.Report{}, facts.Result{Money: []facts.Fact[facts.Money]{mf}}, now)
	if len(got.Accounts) != 1 || got.Accounts[0].RemoteKey != remote || got.Accounts[0].Provider != "openai" {
		t.Fatalf("money-only accounts=%+v", got.Accounts)
	}
	foundCap := false
	for _, l := range got.Accounts[0].Limits {
		if l.Kind == "cap" && l.Bucket == "codex-extra" && l.Used == "5" && l.Cap == "10" {
			foundCap = true
		}
	}
	if !foundCap {
		t.Fatalf("cap did not reach account limits: %+v", got.Accounts)
	}
}

// ksb5: an unidentified gateway rollout was billed under the OpenAI home.
func TestCodexKeepsUnidentifiedSpendWithItsProvider(t *testing.T) {
	home := t.TempDir()
	rep := usage.Report{Accounts: []usage.Account{{Harness: usage.Codex, Home: home, Sessions: []usage.Session{
		{ID: "gateway-session", Provider: "gateway", AccountKey: "gateway@" + usage.CanonicalHome(home)},
		{ID: "openai-session", Provider: "openai", RemoteKey: "named", AccountKey: "openai:named"},
	}}}}
	got := WithPlanLimits(testLabelKey, rep, facts.Result{}, time.Time{})
	for _, a := range got.Accounts {
		if len(a.Sessions) == 1 && a.Sessions[0].ID == "gateway-session" {
			if a.Provider != "gateway" || a.Key != "gateway@"+usage.CanonicalHome(home) || a.Unattributed {
				t.Fatalf("gateway session under %q (%s, residual=%t)", a.Key, a.Provider, a.Unattributed)
			}
			return
		}
	}
	t.Fatal("gateway session missing")
}

// ksb5: a home declaration assigned its billing kind and label to two named logins.
func TestHomeDeclarationResolvesOnlyOneNamedLogin(t *testing.T) {
	home := t.TempDir()
	accounts := []usage.Session{{Provider: "openai", RemoteKey: "one"}, {Provider: "openai", RemoteKey: "two"}}
	for _, n := range []int{1, 2} {
		rep := usage.Report{Accounts: []usage.Account{{Home: home, Harness: usage.Codex, Sessions: accounts[:n]}}, Declared: map[string]usage.AccountConfig{
			"openai@" + usage.CanonicalHome(home): {Kind: usage.KindInternal, Label: "research"},
		}}
		got := WithPlanLimits(testLabelKey, rep, facts.Result{}, time.Time{})
		if len(got.Accounts) != n {
			t.Fatalf("%d named logins yielded %d accounts", n, len(got.Accounts))
		}
		for _, a := range got.Accounts {
			if n == 1 && (a.Kind != usage.KindInternal || a.Label != "research") || n == 2 && (a.Kind != usage.KindUnknown || a.Label != "") {
				t.Errorf("%d logins: %q got kind %s, label %q", n, a.Key, a.Kind, a.Label)
			}
		}
	}
}

// ksb5: when a login appeared in a second home, its newer credit was dropped or shown on the unnamed home.
func TestLoginUsesNewerLimitsAcrossTranscriptAndCollectedHomes(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	h1, h2 := t.TempDir(), t.TempDir()
	transcript := func(home, balance string, age time.Duration) usage.Account {
		return usage.Account{
			Harness: usage.Codex, Home: home,
			Sessions: []usage.Session{{Provider: "openai", RemoteKey: "login"}},
			Limits:   []usage.Limit{{Kind: "credits", Name: "credits", Balance: balance, AsOf: now.Add(-age), Source: "rollout"}},
		}
	}
	older := transcript(h1, "2", 10*time.Minute)
	newer := transcript(h2, "7", 2*time.Minute)
	id := facts.Account{Provider: usage.Codex, Home: h2, Remote: "login"}
	collected := facts.Result{
		Money:      []facts.Fact[facts.Money]{{Account: id, Value: facts.Money{Kind: facts.MoneyBalance, Amount: facts.Some("7")}, Evidence: facts.Evidence{ObservedAt: now}}},
		Identities: []facts.Fact[facts.Identity]{{Account: id, Value: facts.Identity{Type: facts.Some("chatgpt")}, Evidence: facts.Evidence{ObservedAt: now}}},
	}
	bothCollected := collected
	bothCollected.Money = append(slices.Clone(collected.Money), facts.Fact[facts.Money]{
		Account:  facts.Account{Provider: usage.Codex, Home: h1, Remote: "login"},
		Value:    facts.Money{Kind: facts.MoneyCap, LimitID: "extra", Amount: facts.Some("3"), Limit: facts.Some("5")},
		Evidence: facts.Evidence{ObservedAt: now.Add(-time.Minute)},
	})
	for _, tc := range []struct {
		name  string
		homes []usage.Account
		r     facts.Result
	}{
		{"older first", []usage.Account{older, newer}, facts.Result{}},
		{"newer first", []usage.Account{newer, older}, facts.Result{}},
		{"collected second home", []usage.Account{older, {Harness: usage.Codex, Home: h2}}, collected},
		{"distinct collected capabilities", []usage.Account{older, {Harness: usage.Codex, Home: h2}}, bothCollected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := WithPlanLimits(testLabelKey, usage.Report{Accounts: tc.homes}, tc.r, now)
			named := 0
			for _, a := range got.Accounts {
				var credits []string
				for _, l := range a.Limits {
					if l.Kind == "credits" {
						credits = append(credits, l.Balance)
					}
				}
				if a.RemoteKey == "login" {
					named++
					if !slices.Equal(credits, []string{"7"}) {
						t.Errorf("login credits %v", credits)
					}
					if len(tc.r.Money) > 1 && !slices.ContainsFunc(a.Limits, func(l usage.Limit) bool {
						return l.Kind == "cap" && l.Bucket == "extra" && l.Used == "3" && l.Cap == "5"
					}) {
						t.Error("login lost first home’s spend cap")
					}
					if len(tc.r.Identities) > 0 && !slices.Contains(a.ActiveHomes, h2) {
						t.Error("login missing active collected home")
					}
				} else if len(credits) > 0 {
					t.Errorf("unnamed home got credits %v", credits)
				}
			}
			if named != 1 {
				t.Errorf("named rows=%d", named)
			}
		})
	}
}

// ksb5: splitting a home copied its newest balance or rejection to both logins.
func TestTranscriptLimitsFollowTheObservedLogin(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	for _, harness := range []string{usage.Codex, usage.Claude} {
		provider := usage.ProviderForHarness(harness)
		first := usage.Limit{Kind: "credits", Name: "credits", Balance: "2", AsOf: now.Add(-time.Minute)}
		second := usage.Limit{Kind: "credits", Name: "credits", Balance: "7", AsOf: now}
		if harness == usage.Claude {
			first = usage.Limit{Kind: "unknown", Source: "none", Reason: "limit unknown (status line relay off)"}
			second = usage.Limit{Kind: "reached", Name: "weekly", Source: "transcript-rejection", ResetsAt: &reset, AsOf: now}
		}
		home := usage.Account{Harness: harness, Home: "/home", Limits: []usage.Limit{second},
			Sessions: []usage.Session{{Provider: provider, RemoteKey: "first"}, {Provider: provider, RemoteKey: "second"}},
			LimitObservations: []usage.LimitObservation{
				{Provider: provider, RemoteKey: "first", Limit: first}, {Provider: provider, RemoteKey: "second", Limit: second},
			},
		}
		got := WithPlanLimits(testLabelKey, usage.Report{Accounts: []usage.Account{home}}, facts.Result{}, now)
		if len(got.Accounts) != 2 {
			t.Fatalf("%s: got %d logins, want 2", harness, len(got.Accounts))
		}
		for _, a := range got.Accounts {
			want := first
			if a.RemoteKey == "second" {
				want = second
			}
			if !slices.Contains(a.Limits, want) || a.RemoteKey == "first" && slices.Contains(a.Limits, second) {
				t.Errorf("%s login %q got %+v, want own reading %+v", harness, a.RemoteKey, a.Limits, want)
			}
		}
	}
}

// ksb5: an unread file marked named accounts complete, then created an empty account.
func TestPartialHomeCoverageReachesEveryProjectedAccount(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	for _, harness := range []string{usage.Claude, usage.Codex, usage.Pi} {
		first, second := usage.Session{ID: "a", Provider: "aa"}, usage.Session{ID: "b", Provider: "bb"}
		if harness != usage.Pi {
			first.Provider, second.Provider = usage.ProviderForHarness(harness), usage.ProviderForHarness(harness)
			first.RemoteKey, second.RemoteKey = "a", "b"
		}
		home := usage.Account{Harness: harness, Home: "/home", Files: 3, Read: 2, Unverified: 1, CoveragePartial: true, Sessions: []usage.Session{first, second}}
		rep := WithPlanLimits(testLabelKey, usage.Report{Now: now, Accounts: []usage.Account{home}}, facts.Result{}, now)
		view := WithUsage(withTestLabelKeyModel(Model{GeneratedAt: now}), rep, nil)
		if got := len(view.Usage.Accounts); got != 2 {
			t.Fatalf("%s: published %d account rows for two measured accounts", harness, got)
		}
		for _, a := range view.Usage.Accounts {
			if !a.Partial {
				t.Errorf("%s %s published complete despite unread file", harness, a.Key)
			}
		}
		files, read, unverified := 0, 0, 0
		for _, a := range rep.Accounts {
			files += a.Files
			read += a.Read
			unverified += a.Unverified
		}
		if files != 3 || read != 2 || unverified != 1 {
			t.Errorf("%s counters %d/%d/%d, want 3/2/1", harness, files, read, unverified)
		}
	}
}
