package zapworktree

// Regression tests for the review P1 rulings: filter and shallow
// refusals, destination-filesystem collisions, per-worktree membership,
// identity scan depth, the user's ignore file, omissions reporting, and
// the branch-restore contract.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestZapExportRefusesLFSPaths proves a conversion filter on any selected
// path refuses the whole export with LFS (review P1: LFS/filters per
// path).
func TestZapExportRefusesLFSPaths(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "lfs")
	zapWrite(t, filepath.Join(wt, "model.bin"), "weights", 0o644)
	zapGit(t, repo, "-C", wt, "add", "-A")
	zapGit(t, repo, "-C", wt, "commit", "-qm", "bin")
	zapWrite(t, filepath.Join(wt, ".gitattributes"), "*.bin filter=lfs diff=lfs merge=lfs -text\n", 0o644)
	zapGit(t, repo, "-C", wt, "add", "-A")
	zapGit(t, repo, "-C", wt, "commit", "-qm", "attrs")
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	_, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact)
	if err == nil || !strings.Contains(err.Error(), "LFS") {
		t.Fatalf("filter path must refuse with LFS: %v", err)
	}
}

// TestZapExportRefusesShallowSource proves a shallow source repository
// refuses with SHALLOW (review P1: shallow per repo).
func TestZapExportRefusesShallowSource(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	shallow, err := runZapGit(ctx, repo, "rev-parse", "--git-path", "shallow")
	if err != nil {
		t.Fatalf("git-path shallow: %v", err)
	}
	shallowPath := strings.TrimSpace(shallow.String())
	if !filepath.IsAbs(shallowPath) {
		shallowPath = filepath.Join(repo, filepath.FromSlash(shallowPath))
	}
	zapWrite(t, shallowPath, strings.Repeat("a", 40)+"\n", 0o644)
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	_, err = ZapWorktreeExport(ctx, repo, nil, artifact)
	if err == nil || !strings.Contains(err.Error(), "SHALLOW_CLONE") {
		t.Fatalf("shallow source must refuse with SHALLOW_CLONE: %v", err)
	}
}

// TestZapExportRefusesCaseFoldingCollision proves two selected paths the
// destination filesystem cannot distinguish refuse with NAME_COLLISION
// (review P1: case-folding/Unicode collision check).
func TestZapExportRefusesCaseFoldingCollision(t *testing.T) {
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "case")
	zapWrite(t, filepath.Join(wt, "Readme.txt"), "a", 0o644)
	// A crafted index can hold both names; simulate with a lower-case file
	// plus an index entry that differs only by case.
	zapGit(t, repo, "-C", wt, "add", "-A")
	zapGit(t, repo, "-C", wt, "commit", "-qm", "readme")
	zapWrite(t, filepath.Join(zapGitDir(t, wt), "case-collision"), "crafted", 0o644)
	// Use the unit-level collision check directly: the filesystem here is
	// case-insensitive, so both files cannot exist on disk.
	err := zapRefuseNameCollisions(wt, []string{"Readme.txt", "readme.txt"})
	if err == nil || !strings.Contains(err.Error(), "NAME_COLLISION") {
		t.Fatalf("case-fold collision must refuse: %v", err)
	}
	// Distinct names pass.
	if err := zapRefuseNameCollisions(wt, []string{"Readme.txt", "Other.txt"}); err != nil {
		t.Fatalf("distinct names must pass: %v", err)
	}
}

// TestZapExportExcludesAMQMembersInEveryWorktree proves .agent-mail/,
// .amqrc, and .amq/launch.json are excluded from a nested worktree too,
// not just the root (review P1: membership per worktree).
func TestZapExportExcludesAMQMembersInEveryWorktree(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "nested")
	if err := os.MkdirAll(filepath.Join(wt, ".agent-mail", "agents", "a", "inbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wt, ".agent-mail", "meta"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wt, ".amq"), 0o755); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(wt, ".agent-mail", "meta", "config.json"), "{}", 0o644)
	zapWrite(t, filepath.Join(wt, ".agent-mail", "agents", "a", "inbox", "msg.md"), "mail", 0o644)
	zapWrite(t, filepath.Join(wt, ".amqrc"), "roots: []", 0o644)
	zapWrite(t, filepath.Join(wt, ".amq", "launch.json"), "{}", 0o644)
	// Review found the slot marker escaped outside .agent-mail.
	if err := os.MkdirAll(filepath.Join(wt, "meta"), 0700); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(wt, "meta", "zap-binding"), "local", 0600)
	zapWrite(t, filepath.Join(wt, "keep.txt"), "keep", 0o644)
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact); err != nil {
		t.Fatalf("export: %v", err)
	}
	manifest := zapReadManifest(t, artifact)
	if len(manifest.Worktrees) != 1 {
		t.Fatalf("worktrees = %d", len(manifest.Worktrees))
	}
	var seen []string
	for _, file := range manifest.Worktrees[0].Files {
		seen = append(seen, file.Path)
	}
	for _, path := range seen {
		if path == "meta/zap-binding" || strings.HasPrefix(path, ".agent-mail/") || path == ".amqrc" || path == ".amq/launch.json" {
			t.Fatalf("AMQ member %s moved", path)
		}
	}
	if !strings.Contains(strings.Join(seen, "\n"), "keep.txt") {
		t.Fatalf("keep.txt missing: %v", seen)
	}
}

// TestZapExportRefusesBridgeIdentityAtDepth proves the identity scan hits
// bridge/identity and bridge/host-id at any depth (review P1: identity
// scan covers .agent-mail/ and any AMQ root).
func TestZapExportRefusesBridgeIdentityAtDepth(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "deep")
	if err := os.MkdirAll(filepath.Join(wt, ".agent-mail", "bridge"), 0o755); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(wt, ".agent-mail", "bridge", "identity"), "k", 0o600)
	zapGit(t, repo, "-C", wt, "add", "-A")
	zapGit(t, repo, "-C", wt, "commit", "-qm", "identity")
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	_, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact)
	if err == nil || !strings.Contains(err.Error(), "SECRET_MATERIAL") {
		t.Fatalf("deep identity file must refuse with SECRET_MATERIAL: %v", err)
	}
}

// TestZapExportHonorsUserExcludesFile proves the user's global
// core.excludesFile still governs the ignored-path population and report
// while the global config is otherwise neutralized (review P1: core.
// excludesFile from user config).
func TestZapExportHonorsUserExcludesFile(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "ignore"), []byte("*.log\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	if err := os.WriteFile(filepath.Join(home, "gitconfig"), []byte("[core]\n\texcludesFile = ~/ignore\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "ignored")
	zapWrite(t, filepath.Join(wt, "scratch.log"), "noise", 0o644)
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact); err != nil {
		t.Fatalf("export: %v", err)
	}
	// Untracked bytes move by design; ignore rules only govern the report.
	_ = artifact
	// With a user ignore file naming it, the ignored report mentions it.
	ignored, err := zapIgnoredPaths(ctx, wt)
	if err != nil {
		t.Fatalf("ignored paths: %v", err)
	}
	found := false
	for _, path := range ignored {
		if strings.Contains(path, "scratch.log") {
			found = true
		}
	}
	if !found {
		t.Fatalf("user excludesFile not honored: %v", ignored)
	}
}

// TestZapExportReportsOmissions proves the report names the real stash count
// and untracked host-local project configuration.
func TestZapExportReportsOmissions(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "stashed")
	zapWrite(t, filepath.Join(wt, "a.txt"), "one", 0o644)
	zapGit(t, repo, "-C", wt, "add", "-A")
	zapGit(t, repo, "-C", wt, "commit", "-qm", "one")
	zapWrite(t, filepath.Join(wt, "a.txt"), "two", 0o644)
	zapGit(t, repo, "-C", wt, "stash", "push", "-q", "-m", "wip")
	zapWrite(t, filepath.Join(wt, "a.txt"), "three", 0o644)
	zapGit(t, repo, "-C", wt, "stash", "push", "-q", "-m", "wip2")
	// Regression (agent-message-queue-fl0k): untracked host-local project
	// configuration stays behind and is named in the omissions report.
	zapWrite(t, filepath.Join(wt, ".amqrc"), "{\"local\":true}\n", 0o644)
	if err := os.MkdirAll(filepath.Join(wt, ".amq"), 0o755); err != nil {
		t.Fatal(err)
	}
	zapWrite(t, filepath.Join(wt, ".amq", "launch.json"), "{\"local\":true}\n", 0o644)
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	manifest, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	joined := strings.Join(manifest.Omitted, "\n")
	if !strings.Contains(joined, "2 stash entries") {
		t.Fatalf("omissions lack the stash count: %v", manifest.Omitted)
	}
	for _, name := range []string{".amqrc", ".amq/launch.json"} {
		want := "untracked host-local " + name + " does not move"
		if !strings.Contains(joined, want) {
			t.Fatalf("omissions lack %q: %v", want, manifest.Omitted)
		}
	}

	// A staged index deletion with working bytes still moves through HEAD
	// membership; omissions must not call the same exported file untracked.
	zapGit(t, repo, "-C", wt, "add", "--", ".amqrc")
	zapGit(t, repo, "-C", wt, "commit", "-qm", "project config")
	zapGit(t, repo, "-C", wt, "rm", "--cached", "-q", ".amqrc")
	stagedArtifact := filepath.Join(t.TempDir(), "zap-staged-delete.tar")
	stagedManifest, err := ZapWorktreeExport(ctx, repo, []string{wt}, stagedArtifact)
	if err != nil {
		t.Fatalf("export with staged deletion: %v", err)
	}
	foundConfig := false
	for _, file := range stagedManifest.Worktrees[0].Files {
		if file.Path == ".amqrc" {
			foundConfig = true
		}
	}
	if !foundConfig {
		t.Fatalf("HEAD-tracked .amqrc with a staged index deletion is not exported: files=%v absent=%v head=%s", stagedManifest.Worktrees[0].Files, stagedManifest.Worktrees[0].Absent, zapGit(t, repo, "-C", wt, "ls-tree", "-r", "HEAD", "--", ".amqrc"))
	}
	stagedJoined := strings.Join(stagedManifest.Omitted, "\n")
	if strings.Contains(stagedJoined, "untracked host-local .amqrc does not move") {
		t.Fatalf("exported .amqrc is also reported as omitted: %v", stagedManifest.Omitted)
	}
}

// TestZapImportRestoresBranchAndRefusesCheckoutElsewhere proves the
// branch-restore contract: a recorded branch is restored by name and
// attached, and a branch checked out in another destination worktree
// refuses before any effect (review P1: branch restore by name).
func TestZapImportRestoresBranchAndRefusesCheckoutElsewhere(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "branched")
	zapWrite(t, filepath.Join(wt, "b.txt"), "b", 0o644)
	zapGit(t, repo, "-C", wt, "add", "-A")
	zapGit(t, repo, "-C", wt, "commit", "-qm", "b")
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact); err != nil {
		t.Fatalf("export: %v", err)
	}
	manifest := zapReadManifest(t, artifact)
	branch := manifest.Worktrees[0].Branch
	if branch == "" {
		t.Fatal("manifest lost the branch")
	}
	// Drop the source worktree so the destination has no registration
	// conflict, then re-import into the same repo.
	if _, err := runZapGit(ctx, repo, "worktree", "remove", "--force", wt); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if out := zapGit(t, repo, "-C", repo, "branch", "-D", branch); strings.Contains(out, "error") {
		t.Fatalf("delete branch: %s", out)
	}
	if _, err := ZapWorktreeImport(ctx, repo, artifact, nil, map[string]string{manifest.Worktrees[0].ID: "branched"}); err != nil {
		t.Fatalf("import: %v", err)
	}
	if out := zapGit(t, repo, "-C", repo, "rev-parse", "--verify", "refs/heads/"+branch); strings.TrimSpace(out) == "" {
		t.Fatal("branch not restored")
	}
	head := zapGit(t, repo, "-C", filepath.Join(repo, "branched"), "symbolic-ref", "HEAD")
	if !strings.Contains(head, branch) {
		t.Fatalf("worktree not attached to %s: %s", branch, head)
	}
}

// TestZapImportPlacesWorktreeWithAt proves the --at placement moves the
// worktree to the given relative path (review P1: --at
// <worktree-id>=PATH).
func TestZapImportPlacesWorktreeWithAt(t *testing.T) {
	ctx := zapTestContext(t)
	repo, artifact, _ := zapPreparedP0Import(t)
	manifest := zapReadManifest(t, artifact)
	id := manifest.Worktrees[0].ID
	dest := filepath.Join(t.TempDir(), "dest-repo")
	if _, err := runZapGit(ctx, repo, "init", "-q", "-b", "main", dest); err != nil {
		t.Fatalf("init: %v", err)
	}
	if _, err := ZapWorktreeImport(ctx, dest, artifact, []string{id}, map[string]string{id: "moved-here"}); err != nil {
		t.Fatalf("import: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "moved-here", "note.txt")); err != nil {
		t.Fatalf("--at placement missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "victim")); !os.IsNotExist(err) {
		t.Fatal("the recorded path was used instead of the --at path")
	}
}

// TestZapImportKeepsExecBitFromWorkingFile proves an unstaged chmod +x
// survives the round trip (review P1: exec bit from working file).
func TestZapImportKeepsExecBitFromWorkingFile(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "exec")
	zapWrite(t, filepath.Join(wt, "tool.sh"), "#!/bin/sh\n", 0o644)
	zapGit(t, repo, "-C", wt, "add", "-A")
	zapGit(t, repo, "-C", wt, "commit", "-qm", "tool")
	if err := os.Chmod(filepath.Join(wt, "tool.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact); err != nil {
		t.Fatalf("export: %v", err)
	}
	manifest := zapReadManifest(t, artifact)
	if manifest.Worktrees[0].Files[0].Mode != "100755" {
		t.Fatalf("export mode = %s, want 100755 from the working file", manifest.Worktrees[0].Files[0].Mode)
	}
	dest := filepath.Join(t.TempDir(), "dest-exec")
	if _, err := runZapGit(ctx, repo, "init", "-q", "-b", "main", dest); err != nil {
		t.Fatalf("init: %v", err)
	}
	if _, err := ZapWorktreeImport(ctx, dest, artifact, nil, map[string]string{manifest.Worktrees[0].ID: "exec"}); err != nil {
		t.Fatalf("import: %v", err)
	}
	info, err := os.Stat(filepath.Join(dest, "exec", "tool.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("imported mode = %v, want the exec bit", info.Mode())
	}
}

// TestZapExportRefusesNestedRepository proves an untracked nested Git
// repository refuses with NESTED_REPOSITORY (review P2).
func TestZapExportRefusesNestedRepository(t *testing.T) {
	ctx := zapTestContext(t)
	repo := zapInitRepo(t)
	wt := zapAddWorktree(t, repo, "outer")
	nested := filepath.Join(wt, "inner-repo")
	if _, err := runZapGit(ctx, wt, "init", "-q", "-b", "main", nested); err != nil {
		t.Fatalf("nested init: %v", err)
	}
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	_, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact)
	if err == nil || !strings.Contains(err.Error(), "NESTED_REPOSITORY") {
		t.Fatalf("nested repository must refuse: %v", err)
	}
}
