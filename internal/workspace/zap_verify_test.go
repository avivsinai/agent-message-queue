package workspace

// ZapVerifyClosure tests (slice Z4 prepare): the artifact is verified in a
// private scratch repository, touching no live repository. A good artifact
// verifies; a digest mismatch and a missing object are refused before any
// destination effect. Real repositories and real Git plumbing, small
// histories to stay under five seconds.

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// zapRewriteArtifact rewrites an artifact, optionally mutating the manifest
// and/or replacing the bundle, and writes the result at out. A nil mutate or
// nil bundle leaves that entry untouched.
func zapRewriteArtifact(t *testing.T, artifact, out string, mutate func(*ZapWorktreeManifest), bundle []byte) {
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
		switch strings.TrimPrefix(hdr.Name, "./") {
		case "manifest.json":
			if mutate != nil {
				manifest := &ZapWorktreeManifest{}
				if err := json.Unmarshal(body, manifest); err != nil {
					t.Fatal(err)
				}
				mutate(manifest)
				if body, err = json.Marshal(manifest); err != nil {
					t.Fatal(err)
				}
			}
		case "bundle.pack":
			if bundle != nil {
				body = bundle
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

// zapTamperManifest rewrites only the artifact's manifest.json through mutate.
func zapTamperManifest(t *testing.T, artifact, out string, mutate func(*ZapWorktreeManifest)) {
	t.Helper()
	zapRewriteArtifact(t, artifact, out, mutate, nil)
}

// zapHeadOnlyBundle builds a bundle from repo that carries only the head ref
// of the artifact's single worktree, omitting the index ref. The manifest is
// unchanged, so the bundle digest is recomputed to match: the result is a
// self-consistent artifact whose bundle genuinely lacks the index object.
func zapHeadOnlyBundle(t *testing.T, repo string, manifest *ZapWorktreeManifest) []byte {
	t.Helper()
	ctx := zapTestContext(t)
	tx := zapManifestTx(manifest)
	entry := manifest.Worktrees[0]
	headRef := zapRefHead(tx, entry.ID)
	// Recreate the head ref in the source and bundle only it.
	if _, err := runZapGit(ctx, repo, "update-ref", headRef, entry.HeadOID); err != nil {
		t.Fatalf("stage head ref: %v", err)
	}
	defer func() { _, _ = runZapGit(ctx, repo, "update-ref", "-d", headRef) }()
	bundlePath := filepath.Join(t.TempDir(), "headonly.bundle")
	if _, err := runZapGit(ctx, repo, "bundle", "create", bundlePath, headRef); err != nil {
		t.Fatalf("head-only bundle: %v", err)
	}
	raw, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	return raw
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

// zapAssertRefusal requires a typed zap refusal with the expected code.
func zapAssertRefusal(t *testing.T, err error, wantCode string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s refusal, got nil", wantCode)
	}
	var refusal *zapActionRequired
	if !errors.As(err, &refusal) {
		t.Fatalf("refusal must be typed %s, got %v", wantCode, err)
	}
	if refusal.Code != wantCode {
		t.Fatalf("expected refusal code %s, got %s (%v)", wantCode, refusal.Code, err)
	}
}

// zapAssertNoSourceZapRefs fails when the source repository has any zap ref,
// or when the ref listing itself fails.
func zapAssertNoSourceZapRefs(t *testing.T, ctx context.Context, repo string) {
	t.Helper()
	refs, err := runZapGit(ctx, repo, "for-each-ref", "--format=%(refname)")
	if err != nil {
		t.Fatalf("listing source refs: %v", err)
	}
	if strings.Contains(refs.String(), "amq-zap/") {
		t.Fatalf("source gained zap refs: %s", refs.String())
	}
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
	zapAssertNoSourceZapRefs(t, ctx, repo)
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
	zapAssertRefusal(t, err, "DIGEST_MISMATCH")
	zapAssertNoSourceZapRefs(t, ctx, repo)
}

func TestZapVerifyClosureRefusesMismatchedIndexRef(t *testing.T) {
	ctx := zapTestContext(t)
	_, _, artifact := zapExportOne(t)
	tampered := filepath.Join(t.TempDir(), "tampered.tar")
	zapTamperManifest(t, artifact, tampered, func(m *ZapWorktreeManifest) {
		// A well-formed index tree id that does not match the fetched ref:
		// the digest still matches, so the failure is the OID mismatch found
		// when the index ref is resolved after the fetch.
		m.Worktrees[0].IndexTree = strings.Repeat("ab", 20)
	})
	_, err := ZapVerifyClosure(ctx, t.TempDir(), tampered)
	zapAssertRefusal(t, err, "DIGEST_MISMATCH")
}

func TestZapVerifyClosureRefusesMissingContent(t *testing.T) {
	ctx := zapTestContext(t)
	repo, _, artifact := zapExportOne(t)
	// Read the manifest, build a head-only bundle that genuinely omits the
	// index object, and rewrite the artifact with it plus a matching digest.
	manifest, _, _, err := zapReadArtifact(artifact)
	if err != nil {
		t.Fatal(err)
	}
	headOnly := zapHeadOnlyBundle(t, repo, manifest)
	tampered := filepath.Join(t.TempDir(), "tampered.tar")
	zapRewriteArtifact(t, artifact, tampered, func(m *ZapWorktreeManifest) {
		m.BundleSHA = zapSHA256Hex(headOnly)
		m.BundleLen = int64(len(headOnly))
	}, headOnly)
	_, err = ZapVerifyClosure(ctx, t.TempDir(), tampered)
	// A head-only bundle omits the index ref, so the fetch of that ref fails.
	zapAssertRefusal(t, err, "IMPORT_FAILED")
	// The source's temporary head ref is cleaned up.
	zapAssertNoSourceZapRefs(t, ctx, repo)
}
