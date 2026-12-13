package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

// ZapPreparedWorktree records one worktree staged for a transfer, before any
// branch is created or the worktree is moved to its final destination.
type ZapPreparedWorktree struct {
	Entry     ZapWorktreeEntry
	StagePath string
}

// ZapGitCommonDir resolves the literal `git rev-parse --git-common-dir` value
// for a repository or worktree, made absolute.
func ZapGitCommonDir(ctx context.Context, path string) (string, error) {
	out, err := runZapGit(ctx, path, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", zapRefuse("UNSUPPORTED_LAYOUT", "cannot resolve the common dir of %s: %v", path, err)
	}
	value := strings.TrimSpace(out.String())
	if !filepath.IsAbs(value) {
		value = filepath.Join(path, value)
	}
	return filepath.Clean(value), nil
}

// ZapWorktreeAdminDir returns the real git dir of a worktree, resolving the
// .git file pointer of a linked worktree.
func ZapWorktreeAdminDir(worktree string) string {
	return zapWorktreeGitDir(worktree)
}

// ZapPrepareWorktrees reads a worktree export artifact, fetches and verifies
// its bundle, and builds each worktree as a registered detached worktree under
// staging. It stops before branch creation and final placement: activation
// performs the moves and ref updates later. The caller owns staging.
func ZapPrepareWorktrees(ctx context.Context, repoRoot, artifact, staging string) ([]ZapPreparedWorktree, error) {
	manifest, bundle, sidecars, err := zapReadArtifact(artifact)
	if err != nil {
		return nil, err
	}
	// Validate the manifest, bundle digest, OIDs and paths before any effect.
	// Prepare has no --at destinations and no selection, so those maps are empty.
	if err := zapValidateImport(ctx, repoRoot, manifest, bundle, nil, nil); err != nil {
		return nil, err
	}
	for _, entry := range manifest.Worktrees {
		if err := zapVerifySidecars(entry, sidecars); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(staging, 0o700); err != nil {
		return nil, zapRefuse("IMPORT_FAILED", "cannot create the staging directory: %v", err)
	}
	if err := zapFetchBundle(ctx, repoRoot, staging, bundle, manifest); err != nil {
		return nil, err
	}
	tx := zapManifestTx(manifest)
	if err := zapVerifyBundledRefs(ctx, repoRoot, tx, manifest); err != nil {
		return nil, err
	}
	prepared := make([]ZapPreparedWorktree, 0, len(manifest.Worktrees))
	for _, entry := range manifest.Worktrees {
		stage := filepath.Join(staging, entry.ID)
		if err := zapBuildStagedWorktree(ctx, repoRoot, stage, tx, entry, sidecars); err != nil {
			return nil, err
		}
		prepared = append(prepared, ZapPreparedWorktree{Entry: entry, StagePath: stage})
	}
	return prepared, nil
}
