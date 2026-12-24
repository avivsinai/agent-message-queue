package zapworktree

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestZapImportRefusesSymlinkedDestinationParent proves the P0 ruling: an
// import whose destination path passes through a committed symlink refuses
// before any effect. Reproducer: audit-2234 R1/R2.
func TestZapImportRefusesSymlinkedDestinationParent(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "feat")
	zapWrite(t, filepath.Join(wt, "data.txt"), "payload\n", 0o644)
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact); err != nil {
		t.Fatalf("export: %v", err)
	}

	dest := zapInitRepo(t)
	// Commit a symlink: link -> ../outside
	outside := filepath.Join(filepath.Dir(dest), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dest, "link")
	if err := os.Symlink("../outside", link); err != nil {
		t.Fatal(err)
	}
	zapGit(t, dest, "-C", dest, "add", "link")
	zapGit(t, dest, "-C", dest, "commit", "-qm", "add symlink")

	manifest := zapReadManifest(t, artifact)
	id := manifest.Worktrees[0].ID

	// --at through the symlink must refuse.
	_, err := ZapWorktreeImport(ctx, dest, artifact, nil, map[string]string{id: "link/wt"})
	if err == nil {
		t.Fatal("import through symlinked parent must refuse")
	}
	if !strings.Contains(err.Error(), "UNSAFE_PATH") {
		t.Fatalf("expected UNSAFE_PATH, got: %v", err)
	}
	// Nothing written outside.
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("outside directory must be empty, has %d entries", len(entries))
	}
}

// TestZapImportRefusesCaseFoldCollision proves the P1 ruling: an artifact
// with two files that differ only in case refuses on import.
func TestZapImportRefusesCaseFoldCollision(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "collide")
	zapWrite(t, filepath.Join(wt, "untracked.txt"), "lower\n", 0o644)
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact); err != nil {
		t.Fatalf("export: %v", err)
	}
	// Craft an artifact that also carries Untracked.txt alongside
	// untracked.txt by adding a second file entry to the manifest.
	manifest := zapReadManifest(t, artifact)
	entry := &manifest.Worktrees[0]
	entry.Files = append(entry.Files, ZapWorktreeFile{
		Path:   "Untracked.txt",
		Mode:   "100644",
		SHA256: entry.Files[0].SHA256,
		Size:   entry.Files[0].Size,
	})
	crafted := filepath.Join(t.TempDir(), "crafted.tar")
	zapRewriteManifest(t, artifact, crafted, manifest)
	dest := zapInitRepo(t)
	_, err := ZapWorktreeImport(ctx, dest, crafted, nil, map[string]string{entry.ID: filepath.Join(dest, "wt")})
	if err == nil || !strings.Contains(err.Error(), "NAME_COLLISION") {
		t.Fatalf("import with case-fold collision = %v, want NAME_COLLISION", err)
	}
}

// TestZapImportRefusesHEADBranch proves the P2 ruling: branch = "HEAD"
// is refused as ambiguous.
func TestZapImportRefusesHEADBranch(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	for _, name := range []string{"HEAD", "head", "Head", "foo.", `a\b`, "@"} {
		if err := zapCheckBranch(ctx, repo, name); err == nil {
			t.Fatalf("branch %q must be refused", name)
		}
	}
}

// TestZapImportRefusesPickedWithoutAt proves a picked worktree id
// without --at refuses with AT_REQUIRED.
func TestZapImportRefusesPickedWithoutAt(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "picked")
	zapWrite(t, filepath.Join(wt, "file.txt"), "data\n", 0o644)
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact); err != nil {
		t.Fatalf("export: %v", err)
	}
	manifest := zapReadManifest(t, artifact)
	id := manifest.Worktrees[0].ID
	dest := zapInitRepo(t)
	_, err := ZapWorktreeImport(ctx, dest, artifact, []string{id}, nil)
	if err == nil || !strings.Contains(err.Error(), "AT_REQUIRED") {
		t.Fatalf("import without --at = %v, want AT_REQUIRED", err)
	}
}

// TestZapImportRefusesUnknownAt proves an unknown --at id exits with
// a usage error (exit 2), not action-required (exit 6).
func TestZapImportRefusesUnknownAt(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "known")
	zapWrite(t, filepath.Join(wt, "file.txt"), "data\n", 0o644)
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact); err != nil {
		t.Fatalf("export: %v", err)
	}
	dest := zapInitRepo(t)
	manifest := zapReadManifest(t, artifact)
	realID := manifest.Worktrees[0].ID
	_, err := ZapWorktreeImport(ctx, dest, artifact, nil, map[string]string{realID: "wt", "nonexistent": "wt2"})
	if err == nil {
		t.Fatal("import with unknown --at must fail")
	}
	var usage *zapActionRequired
	if !errors.As(err, &usage) || usage.Code != "USAGE" {
		t.Fatalf("unknown --at error = %v, want USAGE", err)
	}
}

// TestZapImportRefusesMismatchedOIDLength proves a 64-hex OID in a
// SHA-1 repo is refused.
func TestZapImportRefusesMismatchedOIDLength(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "oidlen")
	zapWrite(t, filepath.Join(wt, "file.txt"), "data\n", 0o644)
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact); err != nil {
		t.Fatalf("export: %v", err)
	}
	manifest := zapReadManifest(t, artifact)
	// Replace a 40-hex OID with a 64-hex OID.
	manifest.Worktrees[0].HeadOID = strings.Repeat("a", 64)
	crafted := filepath.Join(t.TempDir(), "crafted.tar")
	zapRewriteManifest(t, artifact, crafted, manifest)
	dest := zapInitRepo(t)
	_, err := ZapWorktreeImport(ctx, dest, crafted, nil, map[string]string{manifest.Worktrees[0].ID: filepath.Join(dest, "wt")})
	if err == nil || !strings.Contains(err.Error(), "OID length") {
		t.Fatalf("import with 64-hex OID = %v, want OID length refusal", err)
	}
}

// TestZapExportOmitsAlternateAMQRoot proves that alternate AMQ root
// subtrees (meta/config.json + agents/) are excluded from the export,
// that the omission list names each root once, and that a git-ignored
// AMQ root is listed as "AMQ root" only (not also as "ignored path").
func TestZapExportOmitsAlternateAMQRoot(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "altroot")
	// Create a non-ignored AMQ root.
	altDir := filepath.Join(wt, "altroot")
	if err := os.MkdirAll(filepath.Join(altDir, "meta"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(altDir, "agents", "bob", "inbox", "new"), 0o755); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(altDir, "meta", "config.json"), "{}\n", 0o644)
	zapWrite(t, filepath.Join(altDir, "agents", "bob", "inbox", "new", "m"), "msg\n", 0o644)
	// Create a git-ignored AMQ root.
	queueDir := filepath.Join(wt, "queue")
	if err := os.MkdirAll(filepath.Join(queueDir, "meta"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(queueDir, "agents", "carol", "inbox", "new"), 0o755); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(queueDir, "meta", "config.json"), "{}\n", 0o644)
	zapWrite(t, filepath.Join(queueDir, "agents", "carol", "inbox", "new", "m"), "msg\n", 0o644)
	zapWrite(t, filepath.Join(wt, ".gitignore"), "queue/\n", 0o644)
	// Also create a normal file that must be exported.
	if err := os.MkdirAll(filepath.Join(wt, "src", "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(wt, "src", "agents", "x.go"), "package agents\n", 0o644)
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	result, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	manifest := zapReadManifest(t, artifact)
	for _, f := range manifest.Worktrees[0].Files {
		if strings.HasPrefix(f.Path, "altroot/") || strings.HasPrefix(f.Path, "queue/") {
			t.Fatalf("AMQ root path %q must not be exported", f.Path)
		}
	}
	// src/agents/x.go must NOT be omitted (it's not an AMQ root).
	found := false
	for _, f := range manifest.Worktrees[0].Files {
		if f.Path == "src/agents/x.go" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("src/agents/x.go must be exported (not an AMQ root)")
	}
	// Assert exact omission entries: two AMQ roots, no ignored-path duplicate.
	expected := []string{
		"altroot: AMQ root altroot does not move",
		"altroot: AMQ root queue does not move",
	}
	if len(result.Omitted) != len(expected) {
		t.Fatalf("omitted entries = %v, want exactly %v", result.Omitted, expected)
	}
	omittedSet := map[string]bool{}
	for _, line := range result.Omitted {
		omittedSet[line] = true
	}
	for _, want := range expected {
		if !omittedSet[want] {
			t.Fatalf("missing omission %q; got %v", want, result.Omitted)
		}
	}
}

// A removal that stopped after Git deleted the .git file could never be
// finished: each repeated abort was refused (agent-message-queue-bfgy review).
func TestZapRemoveStagedWorktreesFinishesAnInterruptedRemoval(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	registered := zapGit(t, repo, "worktree", "list", "--porcelain")
	root := filepath.Join(repo, ".git", "amq-zap-stage-"+strings.Repeat("1", 32))
	stage := filepath.Join(root, "incoming")
	zapGit(t, repo, "worktree", "add", "-q", "--detach", "--lock", stage)
	zapWrite(t, filepath.Join(stage, "left.txt"), "left\n", 0o644)
	if err := os.Remove(filepath.Join(stage, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := ZapRemoveStagedWorktrees(ctx, repo, root); err != nil {
		t.Fatalf("repeated removal: %v", err)
	}
	if after := zapGit(t, repo, "worktree", "list", "--porcelain"); after != registered {
		t.Fatalf("worktrees after the removal:\n%s\nwant:\n%s", after, registered)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("staging directory after the removal: %v", err)
	}
}
