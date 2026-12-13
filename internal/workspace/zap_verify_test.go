package workspace

// ZapVerifyClosure tests (slice Z4 prepare): the artifact is verified in a
// private scratch repository, touching no live repository. A good artifact
// verifies; a digest mismatch and a missing object are refused before any
// destination effect. Real repositories and real Git plumbing, small
// histories to stay under five seconds.

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// zapTamperManifest rewrites the artifact's manifest.json through mutate and
// writes a new artifact at out, leaving the bundle and sidecars untouched.
func zapTamperManifest(t *testing.T, artifact, out string, mutate func(*ZapWorktreeManifest)) {
	t.Helper()
	raw, err := os.ReadFile(artifact)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tr := tar.NewReader(bytes.NewReader(raw))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimPrefix(hdr.Name, "./") == "manifest.json" {
			manifest := &ZapWorktreeManifest{}
			if err := json.Unmarshal(body, manifest); err != nil {
				t.Fatal(err)
			}
			mutate(manifest)
			if body, err = json.Marshal(manifest); err != nil {
				t.Fatal(err)
			}
		}
		outHdr := *hdr
		outHdr.Size = int64(len(body))
		if err := tw.WriteHeader(&outHdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// zapExportOne builds a repo with one registered worktree carrying a dirty
// edit and an untracked file, exports it, and returns the repo, worktree and
// artifact path.
func zapExportOne(t *testing.T) (repo, wt, artifact string) {
	t.Helper()
	ctx := zapTestContext(t)
	repo = zapInitRepo(t)
	wt = zapAddWorktree(t, repo, "one")
	zapWrite(t, filepath.Join(wt, "tracked.txt"), "one\nchanged\n", 0o644)
	zapWrite(t, filepath.Join(wt, "untracked.txt"), "untracked bytes\n", 0o644)
	artifact = filepath.Join(t.TempDir(), "zap.tar")
	if _, err := ZapWorktreeExport(ctx, repo, []string{wt}, artifact); err != nil {
		t.Fatalf("export: %v", err)
	}
	return repo, wt, artifact
}

func TestZapVerifyClosureAcceptsCompleteArtifact(t *testing.T) {
	ctx := zapTestContext(t)
	repo, _, artifact := zapExportOne(t)
	scratchParent := t.TempDir()

	manifest, err := ZapVerifyClosure(ctx, scratchParent, artifact)
	if err != nil {
		t.Fatalf("a complete artifact must verify: %v", err)
	}
	if manifest == nil || len(manifest.Worktrees) != 1 {
		t.Fatalf("manifest not returned: %+v", manifest)
	}

	// The scratch repository is removed, and the source is untouched.
	entries, err := os.ReadDir(scratchParent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("verification scratch was not removed: %v", entries)
	}
	if refs, err := runZapGit(ctx, repo, "for-each-ref", "--format=%(refname)"); err != nil {
		t.Fatal(err)
	} else if strings.Contains(refs.String(), "amq-zap/") {
		t.Fatalf("source gained zap refs: %s", refs.String())
	}
}

func TestZapVerifyClosureRefusesDigestMismatch(t *testing.T) {
	ctx := zapTestContext(t)
	repo, _, artifact := zapExportOne(t)
	tampered := filepath.Join(t.TempDir(), "tampered.tar")
	zapTamperManifest(t, artifact, tampered, func(m *ZapWorktreeManifest) {
		// A different valid-length bundle digest: the bundle bytes are
		// unchanged, so the digest check must fail before any effect.
		m.BundleSHA = strings.Repeat("0", 64)
	})
	_, err := ZapVerifyClosure(ctx, t.TempDir(), tampered)
	if err == nil {
		t.Fatal("a digest mismatch must refuse")
	}
	if !ZapActionRequired(err) || !strings.Contains(err.Error(), "DIGEST_MISMATCH") {
		t.Fatalf("expected typed DIGEST_MISMATCH, got %v", err)
	}
	if refs, refErr := runZapGit(ctx, repo, "for-each-ref", "--format=%(refname)"); refErr == nil && strings.Contains(refs.String(), "amq-zap/") {
		t.Fatalf("source gained zap refs: %s", refs.String())
	}
}

func TestZapVerifyClosureRefusesMissingObject(t *testing.T) {
	ctx := zapTestContext(t)
	_, _, artifact := zapExportOne(t)
	tampered := filepath.Join(t.TempDir(), "tampered.tar")
	zapTamperManifest(t, artifact, tampered, func(m *ZapWorktreeManifest) {
		// A well-formed index tree id that the bundle does not carry: the
		// digest still matches, so the failure is the missing object, found
		// when the index ref is resolved after the fetch.
		m.Worktrees[0].IndexTree = strings.Repeat("ab", 20)
	})
	_, err := ZapVerifyClosure(ctx, t.TempDir(), tampered)
	if err == nil {
		t.Fatal("a missing index object must refuse")
	}
	if !ZapActionRequired(err) {
		t.Fatalf("refusal must be typed: %v", err)
	}
}
