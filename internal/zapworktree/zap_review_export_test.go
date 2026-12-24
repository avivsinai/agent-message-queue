package zapworktree

// Regression tests for the agy PR #2234 review findings on the zap export
// identity scan and the omissions report: a 'bridge' path component
// followed by a terminal identity or host-id file refuses at any AMQ root
// depth (including the repository root itself), an unrelated top-level
// identity file passes, the scan covers the index snapshot and the working
// files outside .agent-mail as well as the committed history, and the
// ignored-path omissions report uses the real worktree paths for the main
// worktree and siblings.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestZapExportRefusesRootBridgeIdentity proves a committed bridge/identity
// at the repository root itself — no leading path — refuses with
// SECRET_MATERIAL.
func TestZapExportRefusesRootBridgeIdentity(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	if err := os.MkdirAll(filepath.Join(repo, "bridge"), 0o755); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(repo, "bridge", "identity"), "k", 0o600)
	zapGit(t, repo, "-C", repo, "add", "bridge/identity")
	zapGit(t, repo, "-C", repo, "commit", "-qm", "root identity")
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	_, err := ZapWorktreeExport(ctx, repo, nil, artifact)
	if err == nil || !strings.Contains(err.Error(), "SECRET_MATERIAL") {
		t.Fatalf("root bridge/identity must refuse with SECRET_MATERIAL: %v", err)
	}
}

// TestZapExportAcceptsTopLevelIdentity proves an unrelated top-level
// identity file without a bridge parent component exports cleanly.
func TestZapExportAcceptsTopLevelIdentity(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	zapWrite(t, filepath.Join(repo, "identity"), "unrelated", 0o644)
	zapGit(t, repo, "-C", repo, "add", "identity")
	zapGit(t, repo, "-C", repo, "commit", "-qm", "unrelated identity")
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, nil, artifact); err != nil {
		t.Fatalf("top-level identity must not refuse: %v", err)
	}
}

// TestZapExportRefusesStagedBridgeIdentityOutsideAgentMail proves a bridge
// identity file staged in the index — never committed — refuses through the
// index-tree scan. The membership exclusion (.agent-mail/) never applies to
// this scan: the staged secret is historical material once bundled.
func TestZapExportRefusesStagedBridgeIdentityOutsideAgentMail(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "staged-id")
	wtdir := filepath.Join(wt, "amq-roots", "r1", "bridge")
	if err := os.MkdirAll(wtdir, 0o755); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(wtdir, "identity"), "k", 0o600)
	zapGit(t, repo, "-C", wt, "add", "amq-roots/r1/bridge/identity")
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	_, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact)
	if err == nil || !strings.Contains(err.Error(), "SECRET_MATERIAL") {
		t.Fatalf("staged bridge identity must refuse with SECRET_MATERIAL: %v", err)
	}
}

// Review of agent-message-queue-i9ro: a transfer carried a key of AMQ Remote
// that was committed, and a key or a bridge identity that was only staged
// below .agent-mail. The plan refuses too, before the queue closes.
func TestZapRefusesTrackedKeysBelowAgentMail(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "keys")
	plan := func() error {
		_, err := ZapPlanWorktrees(ctx, repo, []string{wt})
		return err
	}
	export := func() error {
		_, err := ZapWorktreeExport(ctx, repo, []string{wt}, filepath.Join(t.TempDir(), "zap.tar"))
		return err
	}
	refuses := func(step, path string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "SECRET_MATERIAL") || !strings.Contains(err.Error(), path) {
			t.Errorf("%s of %s: %v", step, path, err)
		}
	}
	const share = ".agent-mail/extensions/remote/keys/s/body.key"
	staged := []string{".agent-mail/s1/extensions/remote/link/work/device.key", ".agent-mail/bridge/identity", share}
	for _, path := range staged {
		file := filepath.Join(wt, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		zapWrite(t, file, "k", 0o600)
	}
	if err := plan(); err != nil {
		t.Fatalf("a key that Git does not track stays behind: %v", err)
	}
	for _, path := range staged {
		zapGit(t, repo, "-C", wt, "add", "-f", path)
		refuses("plan", path, plan())
		if path != share {
			zapGit(t, repo, "-C", wt, "reset", "-q", "--", path)
		}
	}
	refuses("export of the index", share, export())
	zapGit(t, repo, "-C", wt, "commit", "-qm", "key")
	refuses("export of the history", share, export())
}

// TestZapExportRefusesWorkingBridgeIdentityOutsideAgentMail proves an
// untracked bridge identity file on disk refuses through the working-tree
// scan. Files below a .agent-mail component stay covered by the membership
// exclusion for the working and staged check, and the committed scan
// refuses them regardless.
func TestZapExportRefusesWorkingBridgeIdentityOutsideAgentMail(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "working-id")
	wtdir := filepath.Join(wt, "env", "bridge")
	if err := os.MkdirAll(wtdir, 0o755); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(wtdir, "host-id"), "h", 0o600)
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	_, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact)
	if err == nil || !strings.Contains(err.Error(), "SECRET_MATERIAL") {
		t.Fatalf("working bridge host-id must refuse with SECRET_MATERIAL: %v", err)
	}
}

// TestZapExportRefusesCommittedAgentMailBridgeIdentity proves the committed
// scan refuses a bridge identity below .agent-mail: a historical secret
// must refuse wherever it sits.
func TestZapExportRefusesCommittedAgentMailBridgeIdentity(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "committed-id")
	if err := os.MkdirAll(filepath.Join(wt, ".agent-mail", "bridge"), 0o755); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(wt, ".agent-mail", "bridge", "identity"), "k", 0o600)
	zapGit(t, repo, "-C", wt, "add", "-A")
	zapGit(t, repo, "-C", wt, "commit", "-qm", "identity")
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	_, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact)
	if err == nil || !strings.Contains(err.Error(), "SECRET_MATERIAL") {
		t.Fatalf("committed .agent-mail bridge identity must refuse: %v", err)
	}
}

// TestZapExportReportsIgnoredPathsForMainAndSibling proves the omissions
// report lists ignored paths for both the main worktree and a sibling,
// resolved from the actual worktree list: the main worktree's ignored file
// is attributed to its own recorded entry path, not to a path rebuilt by
// joining the repository root with the entry path.
func TestZapExportReportsIgnoredPathsForMainAndSibling(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	zapWrite(t, filepath.Join(repo, ".gitignore"), "scratch.log\n", 0o644)
	zapGit(t, repo, "-C", repo, "add", ".gitignore")
	zapGit(t, repo, "-C", repo, "commit", "-qm", "ignore")
	zapWrite(t, filepath.Join(repo, "scratch.log"), "main noise", 0o644)
	wt := zapAddWorktree(t, repo, "sibling")
	zapWrite(t, filepath.Join(wt, "scratch.log"), "sibling noise", 0o644)
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	manifest, err := ZapWorktreeExport(ctx, repo, []string{repo, wt}, artifact)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	joined := strings.Join(manifest.Omitted, "\n")
	for _, entry := range manifest.Worktrees {
		want := entry.Path + ": ignored path scratch.log does not move"
		if !strings.Contains(joined, want) {
			t.Fatalf("omissions lack %q for the real worktree path: %v", want, manifest.Omitted)
		}
	}
}

// Source push failed in review because a linked checkout has a .git file.
func TestZapExportFromLinkedCheckoutReportsSharedHooks(t *testing.T) {
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "linked-z")
	sibling := zapAddWorktree(t, repo, "linked-a")
	zapWrite(t, filepath.Join(repo, ".git", "hooks", "pre-commit"), "exit 1\n", 0o755)
	result, err := ZapWorktreeExport(zapTestContext(t), wt, []string{wt, sibling}, filepath.Join(t.TempDir(), "zap.tar"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(result.Omitted, "1 non-sample Git hook") {
		t.Fatalf("missing shared hook in %v", result.Omitted)
	}
}
