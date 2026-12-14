package gatefacts

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

func TestDiscoverForCallResolvesSharedCheckoutAndSeats(t *testing.T) {
	root := t.TempDir()
	writeSharedRoster(t, root, `{"agents":["user","lead"]}`)
	repository := sharedRepositoryFixture(t)
	facts, err := sharedCallFacts(t, repository, "git restore .", QueueScope{Queue: true, Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if facts.Checkout != gate.CheckoutPrimary || facts.Seats != gate.SeatsPresent {
		t.Fatalf("shared facts = %q/%q, want primary/present", facts.Checkout, facts.Seats)
	}

	linked := filepath.Join(t.TempDir(), "linked")
	runGit(t, context.Background(), repository, "worktree", "add", "-b", "linked", linked)
	facts, err = sharedCallFacts(t, linked, "git restore .", QueueScope{Queue: true, Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if facts.Checkout != gate.CheckoutLinked {
		t.Fatalf("linked checkout = %q", facts.Checkout)
	}
}

func TestSharedSeatPresenceFromDeclaredAndObservedRosters(t *testing.T) {
	for _, test := range []struct {
		name, base, child string
		observed          bool
		want              gate.SeatPresence
	}{
		{name: "empty", child: `{"agents":[]}`, want: gate.SeatsAbsent},
		{name: "actor only", child: `{"agents":["user"]}`, want: gate.SeatsAbsent},
		{name: "base declaration", base: `{"agents":["user","lead"]}`, child: `{"agents":[]}`, want: gate.SeatsPresent},
		{name: "session declaration", base: `{"agents":[]}`, child: `{"agents":["user","reviewer"]}`, want: gate.SeatsPresent},
		{name: "missing declarations", want: gate.SeatsUnknown},
		{name: "wrong type", child: `{"agents":["lead",1]}`, want: gate.SeatsUnknown},
		{name: "duplicate", child: `{"agents":["lead","lead"]}`, want: gate.SeatsUnknown},
		{name: "identity only", child: `{"agents":[]}`, observed: true, want: gate.SeatsPresent},
	} {
		t.Run(test.name, func(t *testing.T) {
			base, child := t.TempDir(), t.TempDir()
			baseAgents := test.base
			if baseAgents == "" && test.name != "missing declarations" {
				baseAgents = `{"agents":[]}`
			}
			writeSharedRoster(t, base, baseAgents)
			writeSharedRoster(t, child, test.child)
			if test.observed {
				writeObservedSeat(t, child, "solo")
			}
			facts := gate.Facts{}
			facts.Checkout, facts.Seats = resolveSharedCheckout(context.Background(), gate.Repository{}, QueueScope{Queue: true, Root: child, BaseRoot: base, Actor: "user"})
			if facts.Seats != test.want {
				t.Fatalf("seats = %q, want %q", facts.Seats, test.want)
			}
		})
	}
}

func TestSharedSeatPresenceInvalidObservedIdentityIsUnknown(t *testing.T) {
	root := t.TempDir()
	writeSharedRoster(t, root, `{"agents":[]}`)
	path := filepath.Join(root, "agents", "broken", "identity.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schema":1,"handle":"other"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := sharedSeatPresence(QueueScope{Queue: true, Root: root}); got != gate.SeatsUnknown {
		t.Fatalf("seats = %q, want unknown", got)
	}
}

// Review item 2: a non-covered call must not touch the worktree registry.
// The logging Git shim proves laziness without a test-only resolver seam.
func TestDiscoverForCallUsesOneLazyWorktreeRegistryRead(t *testing.T) {
	repository := sharedRepositoryFixture(t)
	bin := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "git.log")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	shim := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nexec %q \"$@\"\n", logPath, realGit)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(shim), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	if _, err := sharedCallFacts(t, repository, "git status", QueueScope{}); err != nil {
		t.Fatal(err)
	}
	if got := registryReads(t, logPath); got != 0 {
		t.Fatalf("ordinary call made %d worktree-registry reads", got)
	}
	if _, err := sharedCallFacts(t, repository, "git restore .", QueueScope{Queue: true, Root: sharedEmptyRoster(t)}); err != nil {
		t.Fatal(err)
	}
	if got := registryReads(t, logPath); got != 1 {
		t.Fatalf("covered call made %d cumulative worktree-registry reads, want 1", got)
	}
}

func sharedCallFacts(t *testing.T, cwd, command string, scope QueueScope) (gate.Facts, error) {
	t.Helper()
	input, _ := json.Marshal(map[string]string{"command": command})
	return DiscoverForCall(context.Background(), gate.Policy{Enabled: true}, gate.Facts{
		Cwd: cwd, ToolName: "Bash", ToolInput: input, OwnerChannel: "terminal",
	}, scope)
}

func sharedRepositoryFixture(t *testing.T) string {
	t.Helper()
	repository := filepath.Join(t.TempDir(), "repository")
	if err := os.MkdirAll(repository, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit(t, context.Background(), repository, "init", "-b", "main")
	runGit(t, context.Background(), repository, "config", "user.email", "gate@example.com")
	runGit(t, context.Background(), repository, "config", "user.name", "Gate Fixture")
	if err := os.WriteFile(filepath.Join(repository, "tracked.txt"), []byte("initial\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, context.Background(), repository, "add", "tracked.txt")
	runGit(t, context.Background(), repository, "commit", "-m", "initial")
	return repository
}

func writeSharedRoster(t *testing.T, root, agents string) {
	t.Helper()
	if agents == "" {
		agents = `{}`
	}
	if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(agents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func sharedEmptyRoster(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeSharedRoster(t, root, `{"agents":[]}`)
	return root
}

func writeObservedSeat(t *testing.T, root, handle string) {
	t.Helper()
	path := filepath.Join(root, "agents", handle, "identity.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf(`{"schema":1,"handle":%q,"harness":"claude","observed_at":"2026-01-01T00:00:00Z"}`, handle)
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
}

func registryReads(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Git calls:\n%s", data)
	count := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, " worktree list ") {
			count++
		}
	}
	return count
}
