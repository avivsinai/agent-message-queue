package zapworktree

// Regression tests for the crafted-artifact P0s from the import review: a
// malicious manifest must never write outside the destination, never write
// through an artifact-declared symlink, and never leave partial effects
// behind when a digest check fails mid-import.

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// zapCraftArtifact builds a minimal tar artifact with the given manifest
// and one sidecar file entry.
func zapCraftArtifact(t *testing.T, path string, manifest *ZapWorktreeManifest, sidecarName string, sidecarBody []byte, sidecarMode int64) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	tw := tar.NewWriter(file)
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := zapWriteTarEntry(tw, "manifest.json", manifestBytes, false); err != nil {
		t.Fatal(err)
	}
	if err := zapWriteTarEntry(tw, "bundle.pack", []byte("not-a-real-bundle"), false); err != nil {
		t.Fatal(err)
	}
	if sidecarName != "" {
		if err := zapWriteTarEntry(tw, sidecarName, sidecarBody, sidecarMode == 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
}

func zapCraftManifest(t *testing.T, entries []ZapWorktreeEntry) *ZapWorktreeManifest {
	t.Helper()
	sum := sha256.Sum256([]byte("not-a-real-bundle"))
	return &ZapWorktreeManifest{
		Version:   zapManifestVersion,
		Repo:      "crafted",
		BundleRef: zapRefNamespace + "0123456789abcdef0123456789abcdef",
		BundleSHA: hex.EncodeToString(sum[:]),
		BundleLen: int64(len("not-a-real-bundle")),
		Worktrees: entries,
		Exported:  time.Now().UTC().Format(time.RFC3339),
	}
}

// TestZapImportRefusesArtifactPathEscape proves a crafted manifest path
// outside the destination is refused before any write (review P0: import
// exited 0 with path "../../ESCAPED_WT").
func TestZapImportRefusesArtifactPathEscape(t *testing.T) {
	ctx := zapTestContext(t)
	repoRoot := zapInitRepo(t)
	dest := filepath.Join(filepath.Dir(repoRoot), "zap-dest")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := runZapGit(ctx, repoRoot, "init", "-q", "-b", "main", dest); err != nil {
		t.Fatalf("init: %v", err)
	}
	victim := filepath.Join(filepath.Dir(repoRoot), "ESCAPED_WT")
	manifest := zapCraftManifest(t, []ZapWorktreeEntry{{
		ID:        "bad000bad000",
		Path:      "../../ESCAPED_WT",
		HeadOID:   zapHeadOID(t, repoRoot),
		IndexTree: zapIndexTree(t, repoRoot),
		Files:     []ZapWorktreeFile{{Path: "pwned.txt", Mode: "100644", Size: 6, SHA256: zapSHA256Hex([]byte("born free"))}},
	}})
	artifact := filepath.Join(t.TempDir(), "evil.tar")
	zapCraftArtifact(t, artifact, manifest, "sidecar/bad000/pwned.txt", []byte("born free"), 0o644)
	if _, err := ZapWorktreeImport(ctx, dest, artifact, nil, nil); err == nil || !strings.Contains(err.Error(), "UNSAFE_PATH") {
		t.Fatalf("traversal path must refuse UNSAFE_PATH: %v", err)
	}
	if _, err := os.Stat(victim); !os.IsNotExist(err) {
		t.Fatalf("the victim path was written: %v", err)
	}
}

// TestZapImportRefusesWriteThroughArtifactSymlink proves a file path under
// a symlink declared by the same artifact is refused before any write
// (review P0: symlink-then-file wrote through to /outside).
func TestZapImportRefusesWriteThroughArtifactSymlink(t *testing.T) {
	ctx := zapTestContext(t)
	repoRoot := zapInitRepo(t)
	dest := filepath.Join(filepath.Dir(repoRoot), "zap-dest2")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := runZapGit(ctx, repoRoot, "init", "-q", "-b", "main", dest); err != nil {
		t.Fatalf("init: %v", err)
	}
	outside := filepath.Join(filepath.Dir(repoRoot), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := zapCraftManifest(t, []ZapWorktreeEntry{{
		ID:        "abc000abc000",
		Path:      "zz",
		HeadOID:   zapHeadOID(t, repoRoot),
		IndexTree: zapIndexTree(t, repoRoot),
		Files: []ZapWorktreeFile{
			{Path: "zz-link", Mode: "120000", Target: "../../outside"},
			{Path: "zz-link/pwned.txt", Mode: "100644", Size: 6, SHA256: zapSHA256Hex([]byte("born free"))},
		},
	}})
	artifact := filepath.Join(t.TempDir(), "evil.tar")
	zapCraftArtifact(t, artifact, manifest, "sidecar/zzz000/zz-link/pwned.txt", []byte("born free"), 0o644)
	if _, err := ZapWorktreeImport(ctx, dest, artifact, nil, nil); err == nil || !strings.Contains(err.Error(), "UNSAFE_PATH") {
		t.Fatalf("write-through-symlink must refuse UNSAFE_PATH: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "pwned.txt")); !os.IsNotExist(err) {
		t.Fatalf("the file was written through the symlink: %v", err)
	}
}

// TestZapImportRollsBackOnMidImportDigestMismatch proves a sidecar digest
// that fails during the staged build leaves no worktree, no branch, no
// transaction refs, and no staging directory (review P0: absent path
// deleted a file outside the repo mid-import).
func TestZapImportRollsBackOnMidImportDigestMismatch(t *testing.T) {
	ctx := zapTestContext(t)
	preparedRepo, preparedArtifact, preparedWorktree := zapPreparedP0Import(t)
	_, repoRoot := zapCopyPreparedScenario(t, zaptx.PlanWorktree{}, preparedRepo, false, preparedWorktree)
	artifact := filepath.Join(t.TempDir(), "zap.tar")
	zapCopyFixtureTree(t, preparedArtifact, artifact)
	// The branch existed before the import: its presence after rollback is
	// fine. Only import-created effects must be gone.
	preExisting := zapGit(t, repoRoot, "-C", repoRoot, "rev-parse", "--verify", "--quiet", "refs/heads/wt-victim")
	raw, err := os.ReadFile(artifact)
	if err != nil {
		t.Fatal(err)
	}
	needle := []byte("hello")
	idx := strings.Index(string(raw), string(needle))
	if idx < 0 {
		t.Fatal("sidecar body not found in artifact")
	}
	raw[idx] = 'H'
	corrupt := filepath.Join(t.TempDir(), "corrupt.tar")
	if err := os.WriteFile(corrupt, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := zapReadManifest(t, artifact)
	if _, err := ZapWorktreeImport(ctx, repoRoot, corrupt, nil, nil); err == nil || !strings.Contains(err.Error(), "DIGEST_MISMATCH") {
		t.Fatalf("corrupt sidecar must refuse DIGEST_MISMATCH: %v", err)
	}
	// Pre-effect verification: nothing was created at all.
	zapRefuseNoEffects(t, repoRoot, manifest, preExisting)
}

// zapPreparedP0Import prepares the real repository and artifact for an
// import after its source worktree has been removed. Each case receives
// its own repository copy with that same registration state.
func zapPreparedP0Import(t *testing.T) (repo, artifact, worktree string) {
	t.Helper()
	ctx := zapTestContext(t)
	repo = zapInitRepo(t)
	worktree = zapAddWorktree(t, repo, "victim")
	zapWrite(t, filepath.Join(worktree, "note.txt"), "hello", 0o644)
	zapGit(t, repo, "-C", worktree, "add", "-A")
	zapGit(t, repo, "-C", worktree, "commit", "-qm", "note")
	artifact = filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{worktree}, artifact); err != nil {
		t.Fatalf("export: %v", err)
	}
	if _, err := runZapGit(ctx, repo, "worktree", "remove", "--force", worktree); err != nil {
		t.Fatalf("remove source worktree: %v", err)
	}
	return repo, artifact, worktree
}

// zapRefuseNoEffects asserts the destination holds none of the import's
// effects: no worktree path, no created branch, no transaction refs, no
// staging directory, no lock.
func zapRefuseNoEffects(t *testing.T, repoRoot string, manifest *ZapWorktreeManifest, preExisting string) {
	t.Helper()
	for _, entry := range manifest.Worktrees {
		if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(entry.Path))); !os.IsNotExist(err) {
			t.Fatalf("worktree path %s exists after rollback", entry.Path)
		}
		if entry.Branch != "" && strings.TrimSpace(preExisting) == "" {
			if out := zapGit(t, repoRoot, "-C", repoRoot, "rev-parse", "--verify", "--quiet", "refs/heads/"+entry.Branch); strings.TrimSpace(out) != "" {
				t.Fatalf("branch %s exists after rollback", entry.Branch)
			}
		}
	}
	refs := zapGit(t, repoRoot, "-C", repoRoot, "for-each-ref", "--format=%(refname)", zapRefNamespace)
	if strings.TrimSpace(refs) != "" {
		t.Fatalf("transaction refs remain after rollback: %s", refs)
	}
	entries, err := os.ReadDir(filepath.Join(repoRoot, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range entries {
		if strings.HasPrefix(item.Name(), "amq-zap-stage-") {
			t.Fatalf("staging directory %s remains after rollback", item.Name())
		}
	}
	if _, err := os.Stat(filepath.Join(repoRoot, ".git", "amq-zap-import.lock")); !os.IsNotExist(err) {
		t.Fatalf("the import lock remains after rollback")
	}
}

func zapReadManifest(t *testing.T, artifact string) *ZapWorktreeManifest {
	t.Helper()
	file, err := os.Open(artifact)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	tr := tar.NewReader(file)
	for {
		header, err := tr.Next()
		if err != nil {
			t.Fatal("manifest not found")
		}
		if header.Name == "manifest.json" {
			manifest := &ZapWorktreeManifest{}
			if err := json.NewDecoder(tr).Decode(manifest); err != nil {
				t.Fatal(err)
			}
			return manifest
		}
	}
}

func zapHeadOID(t *testing.T, repoRoot string) string {
	t.Helper()
	return strings.TrimSpace(zapGit(t, repoRoot, "-C", repoRoot, "rev-parse", "HEAD"))
}

func zapIndexTree(t *testing.T, repoRoot string) string {
	t.Helper()
	return strings.TrimSpace(zapGit(t, repoRoot, "-C", repoRoot, "rev-parse", "HEAD^{tree}"))
}

// zapGit runs one Git command and returns its trimmed stdout.
func zapGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runZapGit(context.Background(), dir, args...)
	if err != nil {
		t.Fatalf("git %v in %s: %v", args, dir, err)
	}
	return out.String()
}
