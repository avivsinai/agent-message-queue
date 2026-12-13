package workspace

import (
	"context"
	"os"
	"strings"
)

// ZapVerifyClosure proves a worktree artifact is complete in a private
// scratch repository before any destination accepts it: the bundle digest
// matches the manifest, every sidecar digest and size matches, the bundle
// carries exactly the head and index refs the manifest names, those refs
// resolve to objects of the declared id and type, and the object closure is
// fully present. It touches no live repository: every check runs in an
// os.MkdirTemp git repository created under dir, which is removed again. The
// manifest is returned so the caller can inspect what was verified.
//
// This is the Z4 prepare step's content gate (DESIGN §4): every check that
// can fail runs here, ahead of the ownership transaction, so activation never
// fails on content. The destination repeats the same fetch through
// ZapWorktreeImport once the grant is accepted.
func ZapVerifyClosure(ctx context.Context, dir, artifact string) (*ZapWorktreeManifest, error) {
	manifest, bundle, sidecars, err := zapReadArtifact(artifact)
	if err != nil {
		return nil, err
	}
	// Digest and sidecar checks are pre-effect: no repository exists yet.
	if err := zapCheckBundleDigest(bundle, manifest); err != nil {
		return nil, err
	}
	for _, entry := range manifest.Worktrees {
		if err := zapVerifySidecars(entry, sidecars); err != nil {
			return nil, err
		}
	}
	// The scratch repository is the disposable destination. It is created
	// under the caller-given dir and removed on every return path. Its object
	// format must match the artifact's, or a SHA-256 artifact would be
	// fetched into a SHA-1 repository and fail to resolve.
	scratch, err := os.MkdirTemp(dir, "amq-zap-verify-")
	if err != nil {
		return nil, zapRefuse("IMPORT_FAILED", "cannot create the verification scratch directory: %v", err)
	}
	defer os.RemoveAll(scratch)
	initArgs := []string{"init", "--quiet"}
	if format := zapManifestObjectFormat(manifest); format != "" {
		initArgs = append(initArgs, "--object-format="+format)
	}
	if _, err := runZapGit(ctx, scratch, initArgs...); err != nil {
		return nil, zapRefuse("IMPORT_FAILED", "cannot initialize the verification repository: %v", err)
	}
	// Manifest field and OID-length checks run against the scratch repo's
	// object format before the fetch names any ref.
	if err := zapValidateManifest(ctx, scratch, manifest); err != nil {
		return nil, err
	}
	if err := zapValidateOIDLengths(ctx, scratch, manifest); err != nil {
		return nil, err
	}
	// Fetch the bundle's head and index refs into the scratch repo's private
	// namespace. A bundle that omits a named ref fails the fetch.
	if err := zapFetchBundle(ctx, scratch, scratch, bundle, manifest); err != nil {
		return nil, err
	}
	// Bind each manifest entry to the fetched refs: the ref's own object id
	// must equal the manifest's, and the object type must be the declared
	// one. rev-parse without a peel operator returns the ref's direct target,
	// so a commit stored under the index ref cannot satisfy the tree check.
	for _, entry := range manifest.Worktrees {
		if err := zapVerifyEntryRefs(ctx, scratch, manifest, entry); err != nil {
			return nil, err
		}
	}
	// One connectivity check over the fetched refs proves the whole object
	// closure is present, including the blobs the index trees reference;
	// unlike ls-tree, fsck fails when a referenced blob is missing.
	if err := zapVerifyConnectivity(ctx, scratch, manifest); err != nil {
		return nil, err
	}
	return manifest, nil
}

// zapManifestObjectFormat returns "sha256" when the manifest's object ids are
// 64 hex characters, "sha1" for 40, and "" when there is nothing to infer
// from (no worktrees). The manifest's OID lengths are validated against the
// repository's actual format later by zapValidateOIDLengths.
func zapManifestObjectFormat(manifest *ZapWorktreeManifest) string {
	for _, entry := range manifest.Worktrees {
		switch len(entry.HeadOID) {
		case 64:
			return "sha256"
		case 40:
			return "sha1"
		}
	}
	return ""
}

// zapVerifyEntryRefs checks one manifest entry against the fetched refs: the
// head ref's own object id must equal HeadOID and be a commit, and the index
// ref's own object id must equal IndexTree and be a tree.
func zapVerifyEntryRefs(ctx context.Context, scratch string, manifest *ZapWorktreeManifest, entry ZapWorktreeEntry) error {
	tx := zapManifestTx(manifest)
	if err := zapVerifyRefType(ctx, scratch, zapRefHead(tx, entry.ID), entry.HeadOID, "commit", entry.Path); err != nil {
		return err
	}
	return zapVerifyRefType(ctx, scratch, zapRefIndex(tx, entry.ID), entry.IndexTree, "tree", entry.Path)
}

// zapVerifyRefType resolves ref to its direct object id, requires it to equal
// wantOID, and requires the object's type to be wantType.
func zapVerifyRefType(ctx context.Context, scratch, ref, wantOID, wantType, path string) error {
	oid, err := runZapGit(ctx, scratch, "rev-parse", "--verify", ref)
	if err != nil {
		return zapRefuse("DIGEST_MISMATCH", "worktree %s: bundled ref %s did not resolve: %v", path, ref, err)
	}
	gotOID := strings.TrimSpace(oid.String())
	if gotOID != wantOID {
		return zapRefuse("DIGEST_MISMATCH", "worktree %s: bundled ref %s is %s, not the manifest's %s", path, ref, gotOID, wantOID)
	}
	typ, err := runZapGit(ctx, scratch, "cat-file", "-t", wantOID)
	if err != nil {
		return zapRefuse("ARTIFACT_CORRUPT", "worktree %s: object %s is not present: %v", path, wantOID, err)
	}
	if gotType := strings.TrimSpace(typ.String()); gotType != wantType {
		return zapRefuse("DIGEST_MISMATCH", "worktree %s: object %s is a %s, not the expected %s", path, wantOID, gotType, wantType)
	}
	return nil
}

// zapVerifyConnectivity runs one fsck connectivity check over the fetched
// transaction refs. It fails when any object reachable from those refs —
// history, trees, or the blobs the index trees reference — is missing.
func zapVerifyConnectivity(ctx context.Context, scratch string, manifest *ZapWorktreeManifest) error {
	tx := zapManifestTx(manifest)
	args := []string{"fsck", "--connectivity-only", "--no-dangling"}
	for _, entry := range manifest.Worktrees {
		args = append(args, zapRefHead(tx, entry.ID), zapRefIndex(tx, entry.ID))
	}
	if _, err := runZapGit(ctx, scratch, args...); err != nil {
		return zapRefuse("ARTIFACT_CORRUPT", "the artifact's object closure is incomplete: %v", err)
	}
	return nil
}
