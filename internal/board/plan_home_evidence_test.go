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

// Staff gate on 70dd01ac, finding 2: splitting keep-listed empty Pi homes,
// their limits, and the one home's incomplete-read diagnostics.
func TestPlanLimitsPreservesPiHomeEvidence(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	limits := []usage.Limit{{Kind: "unknown", Name: "pi windows", Source: "pi", Reason: "pi records no plan limits"}}
	empty := usage.Report{Accounts: []usage.Account{{
		Harness: usage.Pi, Home: "/pi", Provider: "pi",
		Listed: true, ListedIDs: []string{"s1"}, Limits: limits,
	}}}
	got := WithPlanLimits(testLabelKey, empty, facts.Result{}, now)
	if len(got.Accounts) != 1 || !got.Accounts[0].Listed || !slices.Equal(got.Accounts[0].ListedIDs, []string{"s1"}) || len(got.Accounts[0].Limits) != 1 {
		t.Fatalf("empty pi home was dropped: %+v", got.Accounts)
	}
	remote := "4444444444444444444444444444444444444444444444444444444444444444"
	home := usage.Account{
		Harness: usage.Pi, Home: "/pi", Provider: "pi",
		Files: 3, Read: 1, Skipped: 2,
		Listed: true, ListedIDs: []string{"one", "two"}, Limits: limits,
		Sessions: []usage.Session{
			{Harness: usage.Pi, ID: "one", Provider: "internal-gpu", RemoteKey: remote, FilePath: "/pi/one.jsonl"},
			{Harness: usage.Pi, ID: "two", Provider: "anthropic", FilePath: "/pi/two.jsonl"},
		},
	}
	got = WithPlanLimits(testLabelKey, usage.Report{Accounts: []usage.Account{home}}, facts.Result{}, now)
	if len(got.Accounts) != 2 {
		t.Fatalf("pi split accounts = %+v", got.Accounts)
	}
	for i, a := range got.Accounts {
		if len(a.Limits) != 1 || a.Limits[0].Reason != "pi records no plan limits" {
			t.Errorf("pi provider lost plan limits: %+v", a)
		}
		if i == 0 {
			if !a.Partial() || a.Files != 3 || a.Read != 1 || a.Skipped != 2 {
				t.Errorf("home evidence missing on representative: %+v", a)
			}
		} else if a.Files != 0 || a.Read != 0 || a.Skipped != 0 {
			t.Errorf("home file diagnostics duplicated: %+v", a)
		}
	}
}

// Staff gate on 70dd01ac, finding 3: each home has its active-login
// evidence and listing, even when the account applies to several homes.
func TestPlanLimitsKeepsIdentityEvidenceInsideItsHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("canonical home aliases require symlinks")
	}
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	home1 := canonicalTestPath(t.TempDir())
	home2base := t.TempDir()
	home2 := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(home2base, home2); err != nil {
		t.Fatal(err)
	}
	session := func(home, file, remote string, at time.Time) usage.Session {
		path := filepath.Join(home, file)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return usage.Session{Harness: usage.Claude, Provider: "anthropic", RemoteKey: remote, FilePath: path, IdentityMarks: []usage.IdentityMark{{RemoteKey: remote, At: at}}}
	}
	a1 := usage.Account{Harness: usage.Claude, Home: home1, Provider: "anthropic", RemoteKey: "a", Sessions: []usage.Session{session(home1, "one.jsonl", "a", now.Add(-time.Minute))}}
	a2 := usage.Account{Harness: usage.Claude, Home: home2, Provider: "anthropic", RemoteKey: "a", Listed: true, ListedIDs: []string{"a-two"}, Detail: "a-home", Sessions: []usage.Session{session(home2, "two.jsonl", "a", now.Add(-2*time.Hour))}}
	b := usage.Account{Harness: usage.Claude, Home: home2, Provider: "anthropic", RemoteKey: "b", Listed: true, ListedIDs: []string{"b-two"}, Detail: "b-home", Sessions: []usage.Session{session(home2, "three.jsonl", "b", now.Add(-time.Hour))}}
	got := WithPlanLimits(testLabelKey, usage.Report{Accounts: []usage.Account{a1, a2, b}}, facts.Result{}, now)
	seen := map[string]bool{}
	for _, a := range got.Accounts {
		if !a.Listed || len(a.ListedIDs) != 1 {
			t.Fatalf("home listing was lost: %+v", a)
		}
		if a.RemoteKey != "a" && a.RemoteKey != "b" {
			t.Fatalf("unexpected account %+v", a)
		}
		seen[a.RemoteKey] = true
		switch a.RemoteKey {
		case "a":
			if !slices.Equal(a.ListedIDs, []string{"a-two"}) || a.Detail != "a-home" || !a.Active || !slices.Equal(a.ActiveHomes, []string{home1}) {
				t.Fatalf("foreign login won second home: %+v", a)
			}
		case "b":
			if !slices.Equal(a.ListedIDs, []string{"b-two"}) || a.Detail != "b-home" || !a.Active || !slices.Equal(a.ActiveHomes, []string{home2}) {
				t.Fatalf("local newest login not active: %+v", a)
			}
		}
	}
	if len(seen) != 2 {
		t.Fatalf("accounts = %+v", got.Accounts)
	}
}
