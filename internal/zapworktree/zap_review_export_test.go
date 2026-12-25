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

// Every key file of AMQ Remote and every bridge identity is refused by its
// path, in any queue root. The scans of the index, the history and the
// working files share this rule.
func TestZapSecretPaths(t *testing.T) {
	for path, secret := range map[string]bool{
		".agent-mail/extensions/remote/keys/s/body.key":          true,
		".agent-mail/s1/extensions/remote/link/work/device.key":  true,
		"extensions/remote/link/work/local_key.json":             true,
		"queues/q/extensions/remote/link/work/consent_keys.json": true,
		// Review: a writer that is killed leaves the key under this name.
		".agent-mail/extensions/remote/link/work/.consent_keys.json.tmp-3141592653": true,
		".agent-mail/bridge/identity":                                   true,
		".agent-mail/s1/bridge/host-id":                                 true,
		".agent-mail/extensions/remote/keys/s/body.pub":                 false,
		".agent-mail/extensions/remote/link/work/consent_keys.json.bak": false,
		"docs/remote/keys/s/body.key":                                   false,
	} {
		err := zapRefuseSecretPath(path)
		if !secret && err != nil {
			t.Errorf("%s: %v", path, err)
		}
		if secret && (err == nil || !strings.Contains(err.Error(), "SECRET_MATERIAL") || !strings.Contains(err.Error(), path)) {
			t.Errorf("%s: refusal = %v", path, err)
		}
	}
}

// Review of agent-message-queue-i9ro: a transfer carried a key of AMQ Remote
// that was only staged below .agent-mail, or committed. The plan refuses too,
// before the queue closes. A key that Git does not track stays behind.
func TestZapRefusesTrackedKeysBelowAgentMail(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	key := func(session string) string {
		path := ".agent-mail/extensions/remote/keys/" + session + "/body.key"
		file := filepath.Join(repo, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		zapWrite(t, file, "k", 0o600)
		return path
	}
	refuses := func(step, path string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "SECRET_MATERIAL") || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: %v, want a refusal of %s", step, err, path)
		}
	}
	key("a-untracked")
	staged := key("b-staged")
	zapGit(t, repo, "-C", repo, "add", "-f", staged)
	_, err := ZapPlanWorktrees(ctx, repo, []string{repo})
	refuses("plan of a staged key", staged, err)
	_, err = ZapWorktreeExport(ctx, repo, []string{repo}, filepath.Join(t.TempDir(), "zap.tar"))
	refuses("export of a staged key", staged, err)

	zapGit(t, repo, "-C", repo, "commit", "-qm", "key")
	// Plan and export read the history with this scan.
	refuses("history", staged, zapRefuseSecrets(ctx, repo, []string{"HEAD"}, nil))
}

// TestZapExportRefusesWorkingBridgeIdentityOutsideAgentMail proves an
// untracked bridge identity file on disk refuses through the working-tree
// scan. An untracked file below a .agent-mail component stays behind; the
// index and history scans refuse a tracked one.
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
