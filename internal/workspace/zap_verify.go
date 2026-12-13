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
// resolve to objects of the declared id and type, and the head's history and
// the index tree's contents are fully present. It touches no live
// repository: every check runs in an os.MkdirTemp git repository created
// under dir, which is removed again. The manifest is returned so the caller
// can inspect what was verified.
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
	// under the caller-given dir and removed on every return path.
	scratch, err := os.MkdirTemp(dir, "amq-zap-verify-")
	if err != nil {
		return nil, zapRefuse("IMPORT_FAILED", "cannot create the verification scratch directory: %v", err)
	}
	defer os.RemoveAll(scratch)
	if _, err := runZapGit(ctx, scratch, "init", "--quiet"); err != nil {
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
	// Bind each manifest entry to the fetched refs and confirm the object
	// closure resolves: the head is a commit with complete history, the index
	// is a tree whose entries are all present.
	for _, entry := range manifest.Worktrees {
		if err := zapVerifyEntryClosure(ctx, scratch, manifest, entry); err != nil {
			return nil, err
		}
	}
	return manifest, nil
}

// zapVerifyEntryClosure checks one manifest entry against the fetched refs:
// the transaction head ref resolves to a commit equal to HeadOID, the index
// ref resolves to a tree equal to IndexTree, and the head's reachable objects
// and the index tree's entries are all present in the scratch repository.
func zapVerifyEntryClosure(ctx context.Context, scratch string, manifest *ZapWorktreeManifest, entry ZapWorktreeEntry) error {
	tx := zapManifestTx(manifest)
	headRef, indexRef := zapRefHead(tx, entry.ID), zapRefIndex(tx, entry.ID)
	head, err := runZapGit(ctx, scratch, "rev-parse", "--verify", headRef+"^{commit}")
	if err != nil {
		return zapRefuse("DIGEST_MISMATCH", "worktree %s: bundled head ref did not resolve to a commit: %v", entry.Path, err)
	}
	if strings.TrimSpace(head.String()) != entry.HeadOID {
		return zapRefuse("DIGEST_MISMATCH", "worktree %s: bundled head %s does not match the manifest head %s", entry.Path, strings.TrimSpace(head.String()), entry.HeadOID)
	}
	index, err := runZapGit(ctx, scratch, "rev-parse", "--verify", indexRef+"^{tree}")
	if err != nil {
		return zapRefuse("DIGEST_MISMATCH", "worktree %s: bundled index ref did not resolve to a tree: %v", entry.Path, err)
	}
	if strings.TrimSpace(index.String()) != entry.IndexTree {
		return zapRefuse("DIGEST_MISMATCH", "worktree %s: bundled index %s does not match the manifest index %s", entry.Path, strings.TrimSpace(index.String()), entry.IndexTree)
	}
	// rev-list --objects walks the head's full reachable closure and fails on
	// any promised-but-missing object; ls-tree -r resolves every blob the
	// index tree references.
	if _, err := runZapGit(ctx, scratch, "rev-list", "--objects", entry.HeadOID); err != nil {
		return zapRefuse("ARTIFACT_CORRUPT", "worktree %s: the head history is incomplete: %v", entry.Path, err)
	}
	if _, err := runZapGit(ctx, scratch, "ls-tree", "-r", entry.IndexTree); err != nil {
		return zapRefuse("ARTIFACT_CORRUPT", "worktree %s: the index tree is incomplete: %v", entry.Path, err)
	}
	return nil
}
