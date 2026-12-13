package workspace

import (
	"context"
	"os"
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
	defer func() { _ = os.RemoveAll(scratch) }()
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
	// Bind every manifest entry to the fetched refs in one batched check: each
	// ref's own object id and type must equal the manifest's (no peeling, so a
	// commit stored under the index ref cannot satisfy the tree check).
	if err := zapVerifyBundledRefs(ctx, scratch, zapManifestTx(manifest), manifest); err != nil {
		return nil, err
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
