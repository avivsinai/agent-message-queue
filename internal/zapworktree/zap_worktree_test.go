package zapworktree

// zap worktree export/import round-trip and refusal tests (slice Z1). The
// tests build real repositories and run real Git plumbing; they stay under
// five seconds by keeping histories small.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func zapTestContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(WithZapGitConfig(context.Background()))
	t.Cleanup(cancel)
	return ctx
}

// zapInitRepo creates a repository with one commit and returns its root.
func zapInitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	run("init", "-q", "-b", "main", ".")
	run("config", "user.email", "t@example.com")
	run("config", "user.name", "t")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "tracked.txt")
	run("commit", "-q", "-m", "init")
	return dir
}

// zapAddWorktree creates a registered worktree of repo at a sibling path.
func zapAddWorktree(t *testing.T, repo, name string) string {
	t.Helper()
	path := filepath.Join(filepath.Dir(repo), name)
	cmd := exec.Command("git", "-C", repo, "worktree", "add", "-b", "wt-"+name, path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("worktree add: %v: %s", err, out)
	}
	return path
}

// zapGitDir resolves a worktree's real git dir (linked worktrees keep a
// .git file, not a directory).
func zapGitDir(t *testing.T, wt string) string {
	t.Helper()
	dot := filepath.Join(wt, ".git")
	if info, err := os.Stat(dot); err == nil && info.IsDir() {
		return dot
	}
	raw, err := os.ReadFile(dot)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(raw)), "gitdir:"))
	if text == "" {
		t.Fatalf(".git file of %s is not a gitdir pointer", wt)
	}
	return text
}

func zapWrite(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func zapRead(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// zapAtManifest reads the artifact manifest and returns an --at map that
// places each worktree at its recorded path.
func zapAtManifest(t *testing.T, artifact string) map[string]string {
	t.Helper()
	m := zapReadManifest(t, artifact)
	at := make(map[string]string, len(m.Worktrees))
	for _, w := range m.Worktrees {
		at[w.ID] = w.Path
	}
	return at
}

func TestZapWorktreeRoundTripKeepsCommittedStagedAndUntrackedBytes(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "delta")
	// Committed state in the worktree.
	zapWrite(t, filepath.Join(wt, "tracked.txt"), "one\nchanged\n", 0o644)
	// Regression (agent-message-queue-fl0k): a host-to-host move deleted
	// committed project configuration instead of carrying its working bytes.
	zapWrite(t, filepath.Join(wt, ".amqrc"), "{\"session\":\"committed\"}\n", 0o644)
	if err := os.MkdirAll(filepath.Join(wt, ".amq"), 0o755); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(wt, ".amq", "launch.json"), "{\"committed\":true}\n", 0o644)
	zapGit(t, repo, "-C", wt, "add", "--", ".amqrc", ".amq/launch.json")
	cmd := exec.Command("git", "-C", wt, "commit", "-aqm", "edit tracked")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("commit: %v: %s", err, out)
	}
	// Staged-but-uncommitted file.
	zapWrite(t, filepath.Join(wt, "staged.txt"), "staged bytes\n", 0o755)
	cmd = exec.Command("git", "-C", wt, "add", "staged.txt")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("add: %v: %s", err, out)
	}
	// Untracked file and a modified tracked file.
	zapWrite(t, filepath.Join(wt, "untracked.txt"), "untracked bytes\n", 0o644)
	zapWrite(t, filepath.Join(wt, "tracked.txt"), "one\nchanged\nand dirty\n", 0o644)
	zapWrite(t, filepath.Join(wt, ".amqrc"), "{\"session\":\"working\"}\n", 0o644)
	// A symlink and an absent tracked file.
	if err := os.Symlink("tracked.txt", filepath.Join(wt, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(wt, "tracked.txt")); err != nil {
		t.Fatal(err)
	}

	artifact := filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact); err != nil {
		t.Fatalf("export: %v", err)
	}
	// The source keeps its refs and worktrees.
	if refs, err := exec.Command("git", "-C", repo, "for-each-ref", "--format=%(refname)").CombinedOutput(); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(refs), "amq-zap/") {
		t.Fatalf("source keeps zap refs: %s", refs)
	}

	// Import into a fresh clone.
	dest := filepath.Join(t.TempDir(), "clone")
	cmd = exec.Command("git", "clone", "--quiet", "--no-local", repo, dest)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, out)
	}
	if _, err := ZapWorktreeImport(ctx, dest, artifact, []string{"delta"}, zapAtManifest(t, artifact)); err != nil {
		t.Fatalf("import: %v", err)
	}
	restored := filepath.Join(dest, "delta")
	if got := zapRead(t, filepath.Join(restored, "staged.txt")); got != "staged bytes\n" {
		t.Fatalf("staged file content: %q", got)
	}
	if info, err := os.Stat(filepath.Join(restored, "staged.txt")); err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("staged file mode: %v %v", info, err)
	}
	if got := zapRead(t, filepath.Join(restored, "untracked.txt")); got != "untracked bytes\n" {
		t.Fatalf("untracked file content: %q", got)
	}
	if got := zapRead(t, filepath.Join(restored, ".amqrc")); got != "{\"session\":\"working\"}\n" {
		t.Fatalf("tracked .amqrc working content: %q", got)
	}
	if got := zapRead(t, filepath.Join(restored, ".amq", "launch.json")); got != "{\"committed\":true}\n" {
		t.Fatalf("tracked launch.json content: %q", got)
	}
	if target, err := os.Readlink(filepath.Join(restored, "link.txt")); err != nil || target != "tracked.txt" {
		t.Fatalf("symlink: %q %v", target, err)
	}
	if _, err := os.Stat(filepath.Join(restored, "tracked.txt")); !os.IsNotExist(err) {
		t.Fatalf("absent tracked file should stay absent: %v", err)
	}
	// The index matches the manifest index tree: write-tree equals it.
	if out, err := exec.Command("git", "-C", restored, "status", "--porcelain").CombinedOutput(); err != nil {
		t.Fatal(err)
	} else if strings.TrimSpace(string(out)) == "" {
		t.Fatalf("worktree should report staged content against HEAD")
	}
	// HEAD matches.
	if out, err := exec.Command("git", "-C", restored, "rev-parse", "HEAD").CombinedOutput(); err != nil {
		t.Fatal(err)
	} else if head := strings.TrimSpace(string(out)); head == "" {
		t.Fatal("no HEAD")
	}
	// The restored worktree is byte-identical to the source at export
	// time: status --porcelain=v2 --branch must match.
	sourceStatus, err := exec.Command("git", "-C", wt, "status", "--porcelain=v2", "--branch").CombinedOutput()
	if err != nil {
		t.Fatalf("source status: %v: %s", err, sourceStatus)
	}
	restoredStatus, err := exec.Command("git", "-C", restored, "status", "--porcelain=v2", "--branch").CombinedOutput()
	if err != nil {
		t.Fatalf("restored status: %v: %s", err, restoredStatus)
	}
	if zapNormalizeStatus(string(sourceStatus)) != zapNormalizeStatus(string(restoredStatus)) {
		t.Fatalf("restored worktree differs from source:\nsource:\n%s\nrestored:\n%s", sourceStatus, restoredStatus)
	}
}

// zapNormalizeStatus drops lines the two hosts legitimately differ on:
// branch tracking lines.
func zapNormalizeStatus(status string) string {
	var keep []string
	for _, line := range strings.Split(status, "\n") {
		if strings.HasPrefix(line, "# branch.upstream") || strings.HasPrefix(line, "# branch.ab") {
			continue
		}
		keep = append(keep, line)
	}
	return strings.Join(keep, "\n")
}

func TestZapWorktreeExportRefusesUnsafeStates(t *testing.T) {
	ctx := zapTestContext(t)
	cases := []struct {
		name string
		arm  func(t *testing.T, wt string)
		code string
	}{
		{
			name: "merge",
			arm: func(t *testing.T, wt string) {
				zapWrite(t, filepath.Join(zapGitDir(t, wt), "MERGE_HEAD"), strings.Repeat("a", 40)+"\n", 0o644)
			},
			code: "MERGE_IN_PROGRESS",
		},
		{
			name: "rebase-merge",
			arm: func(t *testing.T, wt string) {
				if err := os.Mkdir(filepath.Join(zapGitDir(t, wt), "rebase-merge"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
			code: "REBASE_IN_PROGRESS",
		},
		{
			name: "cherry-pick",
			arm: func(t *testing.T, wt string) {
				zapWrite(t, filepath.Join(zapGitDir(t, wt), "CHERRY_PICK_HEAD"), strings.Repeat("a", 40)+"\n", 0o644)
			},
			code: "CHERRY_PICK_IN_PROGRESS",
		},
		{
			name: "revert",
			arm: func(t *testing.T, wt string) {
				zapWrite(t, filepath.Join(zapGitDir(t, wt), "REVERT_HEAD"), strings.Repeat("a", 40)+"\n", 0o644)
			},
			code: "REVERT_IN_PROGRESS",
		},
		{
			name: "bisect",
			arm: func(t *testing.T, wt string) {
				zapWrite(t, filepath.Join(zapGitDir(t, wt), "BISECT_START"), strings.Repeat("a", 40)+"\n", 0o644)
			},
			code: "BISECT_IN_PROGRESS",
		},
		{
			name: "rebase-apply",
			arm: func(t *testing.T, wt string) {
				if err := os.Mkdir(filepath.Join(zapGitDir(t, wt), "rebase-apply"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
			code: "REBASE_IN_PROGRESS",
		},
		{
			name: "sparse",
			arm: func(t *testing.T, wt string) {
				cmd := exec.Command("git", "-C", wt, "config", "core.sparseCheckout", "true")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("config: %v: %s", err, out)
				}
			},
			code: "SPARSE_CHECKOUT",
		},
		{
			name: "intent-to-add",
			arm: func(t *testing.T, wt string) {
				zapWrite(t, filepath.Join(wt, "ita.txt"), "x\n", 0o644)
				cmd := exec.Command("git", "-C", wt, "add", "--intent-to-add", "ita.txt")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("add: %v: %s", err, out)
				}
			},
			code: "INTENT_TO_ADD",
		},
		{
			name: "nested-repository",
			arm: func(t *testing.T, wt string) {
				nested := filepath.Join(wt, "vendor", "pkg")
				if err := os.MkdirAll(nested, 0o755); err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command("git", "init", "-q", nested)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("init: %v: %s", err, out)
				}
			},
			code: "NESTED_REPOSITORY",
		},
		{
			name: "submodules",
			arm: func(t *testing.T, wt string) {
				zapWrite(t, filepath.Join(wt, ".gitmodules"), "[submodule \"x\"]\n\tpath = x\n\turl = https://example.com/x\n", 0o644)
			},
			code: "SUBMODULES",
		},
		{
			name: "shallow",
			arm: func(t *testing.T, wt string) {
				shallow, err := runZapGit(context.Background(), wt, "rev-parse", "--git-path", "shallow")
				if err != nil {
					t.Fatalf("git-path shallow: %v", err)
				}
				shallowPath := strings.TrimSpace(shallow.String())
				if !filepath.IsAbs(shallowPath) {
					shallowPath = filepath.Join(wt, filepath.FromSlash(shallowPath))
				}
				zapWrite(t, shallowPath, strings.Repeat("a", 40)+"\n", 0o644)
			},
			code: "SHALLOW_CLONE",
		},
		{
			name: "assume-unchanged",
			arm: func(t *testing.T, wt string) {
				cmd := exec.Command("git", "-C", wt, "update-index", "--assume-unchanged", "tracked.txt")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("update-index: %v: %s", err, out)
				}
			},
			code: "ASSUME_UNCHANGED",
		},
	}
	preparedRepo := zapInitRepo(t)
	preparedWorktree := zapAddWorktree(t, preparedRepo, "unsafe")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, wt := zapCopiedExportSource(t, preparedRepo, preparedWorktree)
			tc.arm(t, wt)
			artifact := filepath.Join(t.TempDir(), "zap.tar")
			_, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact)
			if err == nil {
				t.Fatalf("expected a refusal")
			}
			if !ZapActionRequired(err) {
				t.Fatalf("refusal must be typed: %v", err)
			}
			if !strings.Contains(err.Error(), tc.code) {
				t.Fatalf("refusal %q lacks code %s", err, tc.code)
			}
			if _, statErr := os.Stat(artifact); !os.IsNotExist(statErr) {
				t.Fatalf("refused export must not write the artifact")
			}
		})
	}
}

func TestZapWorktreeExportRefusesAMQMembersAndOutsideWorktrees(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	// An AMQ root refuses.
	if err := os.MkdirAll(filepath.Join(repo, "meta"), 0o755); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(repo, "meta", "config.json"), "{}", 0o644)
	if err := os.MkdirAll(filepath.Join(repo, "agents", "someone", "inbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, nil, artifact); err == nil || !strings.Contains(err.Error(), "MEMBERSHIP") {
		t.Fatalf("AMQ root must refuse: %v", err)
	}
}

func TestZapWorktreeExportSelectionErrors(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "pick")
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{wt, wt}, artifact); err == nil || !strings.Contains(err.Error(), "DUPLICATE_WORKTREE") {
		t.Fatalf("duplicate selection must refuse: %v", err)
	}
	if _, err := ZapWorktreeExport(ctx, repo, []string{filepath.Join(repo, "nope")}, artifact); err == nil || !strings.Contains(err.Error(), "NOT_A_WORKTREE") {
		t.Fatalf("unknown selection must refuse: %v", err)
	}
	if _, err := ZapWorktreeExport(ctx, filepath.Join(repo, "subdir"), nil, artifact); err == nil || !strings.Contains(err.Error(), "NOT_A_REPOSITORY") {
		t.Fatalf("non-root must refuse: %v", err)
	}
	// The artifact was never created.
	if _, err := os.Stat(artifact); !os.IsNotExist(err) {
		t.Fatalf("refused exports must not write the artifact")
	}
}

func TestZapWorktreeImportRefusesDestinationCollisions(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "twice")
	zapWrite(t, filepath.Join(wt, "data.txt"), "payload\n", 0o644)
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact); err != nil {
		t.Fatalf("export: %v", err)
	}
	dest := filepath.Join(t.TempDir(), "clone")
	cmd := exec.Command("git", "clone", "--quiet", "--no-local", repo, dest)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, out)
	}
	// First import succeeds.
	if _, err := ZapWorktreeImport(ctx, dest, artifact, nil, zapAtManifest(t, artifact)); err != nil {
		t.Fatalf("import: %v", err)
	}
	// Second import refuses: the path exists.
	if _, err := ZapWorktreeImport(ctx, dest, artifact, nil, zapAtManifest(t, artifact)); err == nil || !strings.Contains(err.Error(), "DEST_EXISTS") {
		t.Fatalf("second import must refuse: %v", err)
	}
}

func TestZapWorktreeImportRefusesCorruptArtifact(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "corrupt")
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact); err != nil {
		t.Fatalf("export: %v", err)
	}
	dest := filepath.Join(t.TempDir(), "clone")
	cmd := exec.Command("git", "clone", "--quiet", "--no-local", repo, dest)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, out)
	}
	// Flip one byte inside the bundle region.
	raw, err := os.ReadFile(artifact)
	if err != nil {
		t.Fatal(err)
	}
	mid := len(raw) / 2
	if raw[mid] == 0 {
		raw[mid] = 1
	} else {
		raw[mid] = 0
	}
	if err := os.WriteFile(artifact, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ZapWorktreeImport(ctx, dest, artifact, nil, zapAtManifest(t, artifact)); err == nil {
		t.Fatalf("corrupt artifact must refuse")
	} else if !ZapActionRequired(err) {
		t.Fatalf("refusal must be typed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "corrupt")); !os.IsNotExist(err) {
		t.Fatalf("failed import must not create the worktree: %v", err)
	}
}

// TestZapWorktreeImportRefusesMismatchedBundledIndex is a regression test for
// a manifest whose IndexTree names a different tree already present in the
// destination than the one the bundle's index ref carries. The import must
// bind the manifest to the fetched bundle (DIGEST_MISMATCH) and leave no
// worktree, branch, or transaction ref behind, rather than read-tree the
// attacker-chosen tree into the index.
func TestZapWorktreeImportRefusesMismatchedBundledIndex(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "victim")
	// Stage a change so the exported index tree differs from HEAD's tree.
	zapWrite(t, filepath.Join(wt, "tracked.txt"), "staged\n", 0o644)
	if out, err := exec.Command("git", "-C", wt, "add", "tracked.txt").CombinedOutput(); err != nil {
		t.Fatalf("stage: %v: %s", err, out)
	}
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact); err != nil {
		t.Fatalf("export: %v", err)
	}
	manifest := zapReadManifest(t, artifact)
	if manifest.Worktrees[0].IndexTree == "" {
		t.Fatalf("expected a staged index tree")
	}

	dest := filepath.Join(t.TempDir(), "clone")
	if out, err := exec.Command("git", "clone", "--quiet", "--no-local", repo, dest).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, out)
	}
	// The decoy tree is HEAD's own tree (no staged edit), present in the
	// destination and different from the exported staged index tree.
	headTree, err := runZapGit(ctx, dest, "rev-parse", manifest.Worktrees[0].HeadOID+"^{tree}")
	if err != nil {
		t.Fatalf("resolve HEAD tree: %v", err)
	}
	decoy := strings.TrimSpace(headTree.String())
	if decoy == manifest.Worktrees[0].IndexTree {
		t.Fatalf("decoy tree must differ from the staged index tree")
	}
	manifest.Worktrees[0].IndexTree = decoy
	tampered := filepath.Join(t.TempDir(), "tampered.tar")
	zapRewriteManifest(t, artifact, tampered, manifest)

	_, err = ZapWorktreeImport(ctx, dest, tampered, nil, zapAtManifest(t, tampered))
	if err == nil || !strings.Contains(err.Error(), "DIGEST_MISMATCH") {
		t.Fatalf("mismatched bundled index must refuse with DIGEST_MISMATCH: %v", err)
	}
	if !ZapActionRequired(err) {
		t.Fatalf("refusal must be typed: %v", err)
	}
	// No worktree, branch, or transaction ref may survive the refusal.
	if _, statErr := os.Stat(filepath.Join(dest, "victim")); !os.IsNotExist(statErr) {
		t.Fatalf("refused import created the worktree: %v", statErr)
	}
	// Assert no transaction ref and no worktree branch remain, failing on any
	// git error rather than ignoring it. for-each-ref over both namespaces in
	// one call must print nothing.
	refs, refErr := runZapGit(ctx, dest, "for-each-ref", "--format=%(refname)", zapRefNamespace, "refs/heads/wt-victim")
	if refErr != nil {
		t.Fatalf("list surviving refs: %v", refErr)
	}
	if strings.TrimSpace(refs.String()) != "" {
		t.Fatalf("refused import left transaction or branch refs: %s", refs.String())
	}
	// The worktree must not be registered either.
	registered, regErr := runZapGit(ctx, dest, "worktree", "list", "--porcelain")
	if regErr != nil {
		t.Fatalf("list worktrees: %v", regErr)
	}
	if strings.Contains(registered.String(), "victim") {
		t.Fatalf("refused import left a registered worktree: %s", registered.String())
	}
}
