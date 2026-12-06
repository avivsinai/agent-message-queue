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
	got := WithPlanLimits(r, facts.Result{}, time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC))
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
		got := WithPlanLimits(rep, facts.Result{}, time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC))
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
	got := WithPlanLimits(usage.Report{}, facts.Result{Money: []facts.Fact[facts.Money]{mf}}, now)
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
