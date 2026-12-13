package gatefacts

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

func TestResolveSharedCheckoutReadsPrimaryLinkedAndDeclaredSeats(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	linked := filepath.Join(base, "linked")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit(t, ctx, repo, "init", "-b", "main")
	runGit(t, ctx, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "initial")
	runGit(t, ctx, repo, "worktree", "add", "-b", "feature", linked)
	scope := QueueScope{Queue: true, Agents: []string{"user", "lead"}, AgentsKnown: true}

	primary, err := Discover(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	primary, err = ResolveSharedCheckout(ctx, repo, primary, scope)
	if err != nil {
		t.Fatal(err)
	}
	if primary.Checkout != gate.CheckoutPrimary || primary.Seats != gate.SeatsPresent {
		t.Fatalf("primary facts = %+v", primary)
	}
	linkedFacts, err := Discover(ctx, linked)
	if err != nil {
		t.Fatal(err)
	}
	linkedFacts, err = ResolveSharedCheckout(ctx, linked, linkedFacts, scope)
	if err != nil {
		t.Fatal(err)
	}
	if linkedFacts.Checkout != gate.CheckoutLinked || linkedFacts.Seats != gate.SeatsPresent {
		t.Fatalf("linked facts = %+v", linkedFacts)
	}
	fallback := linkedFacts
	fallback.Worktree = filepath.Join(base, "unregistered-fallback")
	if err := os.Mkdir(fallback.Worktree, 0o700); err != nil {
		t.Fatal(err)
	}
	fallback, err = ResolveSharedCheckout(ctx, linked, fallback, scope)
	if err != nil {
		t.Fatal(err)
	}
	if fallback.Checkout != gate.CheckoutUnknown {
		t.Fatalf("unregistered fallback checkout = %s, want unknown", fallback.Checkout)
	}
}

func TestResolveSharedCheckoutKeepsReadErrorsUnknown(t *testing.T) {
	root := t.TempDir()
	repository := gate.Repository{Worktree: root}
	repository, err := ResolveSharedCheckout(context.Background(), root, repository, QueueScope{Queue: true, Agents: []string{"user"}, AgentsKnown: true})
	if err == nil || repository.Seats != gate.SeatsAbsent || repository.Checkout != gate.CheckoutUnknown {
		t.Fatalf("absent facts = %+v, err=%v", repository, err)
	}
	repository, err = ResolveSharedCheckout(context.Background(), root, repository, QueueScope{Queue: true, AgentsKnown: false, Err: errors.New("roster read failed")})
	if err == nil || repository.Seats != gate.SeatsUnknown {
		t.Fatalf("read-error facts = %+v, err=%v", repository, err)
	}
}

func TestPrepareSharedCheckoutSkipsResolverForUncoveredCommand(t *testing.T) {
	original := sharedCheckoutResolve
	t.Cleanup(func() { sharedCheckoutResolve = original })
	calls := 0
	baseCalls := 0
	scope := QueueScope{ReadBase: func() ([]string, bool, error) {
		baseCalls++
		return nil, true, nil
	}}
	sharedCheckoutResolve = func(_ context.Context, _ string, repository gate.Repository, scope QueueScope) (gate.Repository, error) {
		calls++
		if scope.ReadBase != nil {
			_, _, _ = scope.ReadBase()
		}
		return repository, nil
	}
	facts := gate.Facts{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"git status"}`)}
	if _, err := PrepareSharedCheckout(context.Background(), t.TempDir(), gate.Policy{Enabled: true}, facts, scope); err != nil {
		t.Fatal(err)
	}
	if calls != 0 || baseCalls != 0 {
		t.Fatalf("uncovered command resolver/base calls = %d/%d", calls, baseCalls)
	}
	facts.ToolInput = json.RawMessage(`{"command":"git restore ."}`)
	if _, err := PrepareSharedCheckout(context.Background(), t.TempDir(), gate.Policy{Enabled: true}, facts, scope); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || baseCalls != 1 {
		t.Fatalf("covered command resolver/base calls = %d/%d", calls, baseCalls)
	}
}
