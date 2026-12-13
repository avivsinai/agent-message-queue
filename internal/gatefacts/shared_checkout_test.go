package gatefacts

import (
	"context"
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
	queueBase := filepath.Join(base, "queue")
	queueSession := filepath.Join(queueBase, "session")
	writeGateRoster(t, queueBase, `{"version":1,"agents":["user","lead"]}`)
	writeGateRoster(t, queueSession, `{"version":1,"agents":["user"]}`)
	scope := QueueScope{Root: queueSession, BaseRoot: queueBase}

	primary, err := Discover(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	primary = ResolveSharedCheckout(ctx, repo, primary, scope)
	if primary.Checkout != gate.CheckoutPrimary || primary.Seats != gate.SeatsPresent {
		t.Fatalf("primary facts = %+v", primary)
	}
	linkedFacts, err := Discover(ctx, linked)
	if err != nil {
		t.Fatal(err)
	}
	linkedFacts = ResolveSharedCheckout(ctx, linked, linkedFacts, scope)
	if linkedFacts.Checkout != gate.CheckoutLinked || linkedFacts.Seats != gate.SeatsPresent {
		t.Fatalf("linked facts = %+v", linkedFacts)
	}
}

func TestResolveSharedCheckoutUsesAbsentAndUnknownSeatEvidence(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeGateRoster(t, root, `{"version":1,"agents":["user"]}`)
	repository := gate.Repository{Worktree: root}
	repository = ResolveSharedCheckout(ctx, root, repository, QueueScope{Root: root})
	if repository.Seats != gate.SeatsAbsent || repository.Checkout != gate.CheckoutUnknown {
		t.Fatalf("absent facts = %+v", repository)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	repository = ResolveSharedCheckout(ctx, root, repository, QueueScope{Root: root})
	if repository.Seats != gate.SeatsUnknown {
		t.Fatalf("read-error facts = %+v", repository)
	}
}

func writeGateRoster(t *testing.T, root, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}
