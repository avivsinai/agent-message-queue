package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runDeliveryWorkspaceGitTest(t *testing.T, repo string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("git %v exceeded 30 seconds", args)
	}
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// Review finding: PR 2794 review found renaming the shared overflow reason
// changed launch's machine-readable result instead of marking only delivery.
func TestDeliveryEvidenceOverflowKeepsSharedReasonCode(t *testing.T) {
	repo := t.TempDir()
	runDeliveryWorkspaceGitTest(t, repo, "init", "--quiet", "--initial-branch=main")
	runDeliveryWorkspaceGitTest(t, repo, "config", "user.name", "Delivery Test")
	runDeliveryWorkspaceGitTest(t, repo, "config", "user.email", "delivery@example.invalid")
	runDeliveryWorkspaceGitTest(t, repo, "config", "maintenance.auto", "false")
	message := filepath.Join(repo, "large-message.txt")
	if err := os.WriteFile(message, []byte(strings.Repeat("x", 2<<20)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runDeliveryWorkspaceGitTest(t, repo, "commit", "--quiet", "--allow-empty", "-F", message)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	args := []string{"log", "--max-count=1", "--format=%s"}
	_, sharedErr := runWorktreeGitWithOverrides(ctx, repo, gitWorkspaceConfig, false, nil, args...)
	if ErrorCode(sharedErr) != "worktree_identity_unreadable" {
		t.Fatalf("shared overflow = %#v", sharedErr)
	}
	_, deliveryErr := runDeliveryEvidenceGit(ctx, repo, args...)
	if ErrorCode(deliveryErr) != DeliveryOutputLimit {
		t.Fatalf("delivery overflow = %#v", deliveryErr)
	}
}

// Review finding: PR 2794 review found reachability accepted unvalidated
// commit IDs and passed them to Git without an option terminator.
func TestDeliveryCommitReachableRequiresFullSHA(t *testing.T) {
	_, err := DeliveryCommitReachable(context.Background(), t.TempDir(), "--help", strings.Repeat("0", 40))
	if ErrorCode(err) != DeliveryCommitNotFound {
		t.Fatalf("invalid reachability input = %#v", err)
	}
}
