package zapworktree

// ZapVerifyClosure tests (slice Z4 prepare): the artifact is verified in a
// private scratch repository, touching no live repository. A good artifact
// verifies; a bundle that omits a named ref is refused before any destination
// effect. Real repositories and real Git plumbing, small histories to stay
// under five seconds.

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// zapMissingBlobBundle builds a self-consistent bundle that carries both the
// head ref and the index ref of the artifact's single worktree, but whose
// index tree references a blob that is not in the pack. The bundle is built by
// hand: a blob id is computed without writing it (hash-object without -w), a
// tree naming that absent blob is written with mktree --missing, and the pack
// holds every object reachable from the head plus that tree — never the blob.
// git bundle create cannot express this (it refuses unavailable objects), so
// the header and pack-objects stream are assembled directly. The fetch's
// connectivity check then refuses because the index tree's blob is missing.
func zapMissingBlobBundle(t *testing.T, repo string, manifest *ZapWorktreeManifest) (bundle []byte, indexTree string) {
	t.Helper()
	ctx := zapTestContext(t)
	tx := zapManifestTx(manifest)
	entry := manifest.Worktrees[0]
	headRef := zapRefHead(tx, entry.ID)
	indexRef := zapRefIndex(tx, entry.ID)
	// A blob id that is never written to the object store.
	blobOut, err := runZapGitStdin(ctx, repo, nil, []byte("demo"), "hash-object", "--stdin")
	if err != nil {
		t.Fatalf("hash-object: %v", err)
	}
	blob := strings.TrimSpace(blobOut.String())
	// A tree that names the absent blob; --missing lets mktree write it.
	treeIn := "100644 blob " + blob + "\tmissing\n"
	treeOut, err := runZapGitStdin(ctx, repo, nil, []byte(treeIn), "mktree", "--missing")
	if err != nil {
		t.Fatalf("mktree: %v", err)
	}
	tree := strings.TrimSpace(treeOut.String())
	// Every object reachable from the head, plus the crafted tree (not the blob).
	objects, err := runZapGit(ctx, repo, "rev-list", "--objects", "--no-object-names", entry.HeadOID)
	if err != nil {
		t.Fatalf("rev-list: %v", err)
	}
	packInput := objects.String() + tree + "\n"
	pack, err := runZapGitStdin(ctx, repo, nil, []byte(packInput), "pack-objects", "--stdout")
	if err != nil {
		t.Fatalf("pack-objects: %v", err)
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "# v2 git bundle\n%s %s\n%s %s\n\n", entry.HeadOID, headRef, tree, indexRef)
	buf.Write(pack.Bytes())
	return buf.Bytes(), tree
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

// The one refusal unique to this function: it proves closure. The bundle
// carries both named refs, but the index tree references a blob the pack does
// not contain, so the fetch's connectivity check refuses and no destination
// ref survives. (The digest-mismatch refusal is already covered by the import
// tests through zapCheckBundleDigest, and the ref/OID-mismatch refusal by
// #2439's regression through zapVerifyBundledRefs, so neither is repeated here.)
func TestZapVerifyClosureRefusesIncompleteClosure(t *testing.T) {
	ctx := zapTestContext(t)
	repo, _, artifact := zapExportOne(t)
	// Read the manifest, build a two-ref bundle whose index tree names an
	// absent blob, and rewrite the artifact with it plus a matching digest and
	// the crafted index tree id.
	manifest, _, _, err := zapReadArtifact(artifact)
	if err != nil {
		t.Fatal(err)
	}
	crafted, indexTree := zapMissingBlobBundle(t, repo, manifest)
	tampered := filepath.Join(t.TempDir(), "tampered.tar")
	zapRewriteArtifact(t, artifact, tampered, func(m *ZapWorktreeManifest) {
		m.Worktrees[0].IndexTree = indexTree
		m.BundleSHA = zapSHA256Hex(crafted)
		m.BundleLen = int64(len(crafted))
	}, crafted)
	_, err = ZapVerifyClosure(ctx, t.TempDir(), tampered)
	// The index tree's blob is absent, so the fetch's connectivity check fails.
	zapAssertRefusal(t, err, "IMPORT_FAILED")
	zapAssertNoSourceZapRefs(t, ctx, repo)
}
