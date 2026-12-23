package zapworktree

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

// ZapPreparedWorktree records one worktree staged for a transfer, before any
// branch is created or the worktree is moved to its final destination.
type ZapPreparedWorktree struct {
	Entry     ZapWorktreeEntry
	StagePath string
}

// ZapGitCommonDir returns the canonical common dir only when path is the
// checkout's own top level, not an arbitrary directory inside it.
func ZapGitCommonDir(ctx context.Context, path string) (string, error) {
	identity, err := workspace.WorktreeGitIdentity(ctx, path)
	if err != nil {
		return "", zapRefuse("UNSUPPORTED_LAYOUT", "cannot resolve the common dir of %s: %v", path, err)
	}
	if !workspace.SameWorktreePath(identity.TopLevel, path) {
		return "", zapRefuse("UNSUPPORTED_LAYOUT", "%s is not the top level of its Git checkout", path)
	}
	return identity.CommonDir, nil
}

// ZapWorktreeAdminDir returns the real git dir of a worktree, resolving the
// .git file pointer of a linked worktree.
func ZapWorktreeAdminDir(worktree string) string {
	return zapWorktreeGitDir(worktree)
}

// ZapReadWorktreeArtifact returns the portable worktree entries for layout
// validation. Preparation still performs the complete import verification
// before any staging effect.
func ZapReadWorktreeArtifact(artifact string) ([]ZapWorktreeEntry, error) {
	manifest, _, _, err := zapReadArtifact(artifact)
	if err != nil {
		return nil, err
	}
	return manifest.Worktrees, nil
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

// ZapRemoveStagedWorktrees removes stageRoot, then the registrations of the
// worktrees directly under it. The caller proves that the transaction
// owning stageRoot is aborted. A repeated call finds nothing to do.
func ZapRemoveStagedWorktrees(ctx context.Context, checkout, stageRoot string) error {
	root, err := canonicalZapWorktreePath(stageRoot)
	if err != nil {
		return zapRefuse("REPAIR_REQUIRED", "cannot resolve the staging directory %s: %v", stageRoot, err)
	}
	info, err := os.Lstat(root)
	if err != nil && !os.IsNotExist(err) {
		return zapRefuse("REPAIR_REQUIRED", "cannot inspect the staging directory %s: %v", root, err)
	}
	if err == nil && !info.IsDir() {
		return zapRefuse("REPAIR_REQUIRED", "staging path %s is not a real directory", root)
	}
	// Git refuses to remove a worktree without its .git file but accepts a
	// missing directory. The files go first, so a repeated call can finish an
	// interrupted removal.
	if err := os.RemoveAll(root); err != nil {
		return zapRefuse("REPAIR_REQUIRED", "cannot remove the staging directory %s: %v", root, err)
	}
	listed, err := runZapGit(ctx, checkout, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return zapRefuse("WORKTREE_LIST_FAILED", "cannot list worktrees: %v", err)
	}
	for _, field := range strings.Split(listed.String(), "\x00") {
		path, ok := strings.CutPrefix(field, "worktree ")
		if !ok || !zapSamePath(filepath.Dir(filepath.Clean(path)), root) {
			continue
		}
		// An interrupted git worktree add leaves its registration locked.
		if _, err := runZapGit(ctx, checkout, "worktree", "remove", "--force", "--force", path); err != nil {
			return zapRefuse("REPAIR_REQUIRED", "cannot remove the staged worktree %s: %v", path, err)
		}
	}
	return nil
}

// ZapInspectWorktree returns selected content and the HEAD tree when the
// actual index matches it. Preparation with retained evidence uses
// ZapInspectWorktreeAgainst to compare the exact prior and final trees.
func ZapInspectWorktree(ctx context.Context, worktree string) (contentDigest, indexTree string, err error) {
	if _, err := os.Lstat(worktree); os.IsNotExist(err) {
		return "absent", "absent", nil
	} else if err != nil {
		return "", "", err
	}
	head, err := runZapGit(ctx, worktree, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return "", "", zapRefuse("UNSUPPORTED_LAYOUT", "cannot resolve parked worktree tree: %v", err)
	}
	tree := strings.TrimSpace(head.String())
	return worktreeIdentity(ctx, worktree, tree, tree)
}

// ZapInspectWorktreeAgainst compares the actual index with the retained trees.
func ZapInspectWorktreeAgainst(ctx context.Context, worktree, priorIndex, finalIndex string) (contentDigest, indexTree string, err error) {
	return worktreeIdentity(ctx, worktree, priorIndex, finalIndex)
}

// ZapLinkedWorktreeIdentity verifies the selected checkout and its complete
// linked administrative binding to commonDir.
func ZapLinkedWorktreeIdentity(ctx context.Context, path, commonDir string) error {
	identity, err := workspace.WorktreeGitIdentity(ctx, path)
	if err != nil || !workspace.SameWorktreePath(identity.TopLevel, path) || !workspace.SameWorktreePath(identity.CommonDir, commonDir) {
		return zapRefuse("UNSUPPORTED_LAYOUT", "%s is not a linked checkout of the selected repository", path)
	}
	if workspace.SameWorktreePath(identity.GitDir, identity.CommonDir) {
		return zapRefuse("UNSUPPORTED_LAYOUT", "%s is the main checkout, not a linked worktree", path)
	}
	if err := workspace.VerifyLinkedWorktreeIdentity(path, identity); err != nil {
		return zapRefuse("UNSUPPORTED_LAYOUT", "invalid linked worktree identity at %s: %v", path, err)
	}
	return nil
}

// ZapGitCheckoutIsMain reports whether Git's administrative directory is the
// common directory, rather than inferring the main checkout from its path.
func ZapGitCheckoutIsMain(ctx context.Context, path string) (bool, string, error) {
	identity, err := workspace.WorktreeGitIdentity(ctx, path)
	if err != nil || !workspace.SameWorktreePath(identity.TopLevel, path) {
		return false, "", zapRefuse("UNSUPPORTED_LAYOUT", "cannot identify Git checkout %s", path)
	}
	return workspace.SameWorktreePath(identity.GitDir, identity.CommonDir), identity.CommonDir, nil
}

// ZapPrepareBranchTargets checks destination refs before a fresh prepare.
// Return preparation records the prior branch value separately for CAS.
func ZapPrepareBranchTargets(ctx context.Context, checkout string, entries []ZapWorktreeEntry) error {
	listed, err := runZapGit(ctx, checkout, "worktree", "list", "--porcelain")
	if err != nil {
		return zapRefuse("WORKTREE_LIST_FAILED", "cannot list worktrees: %v", err)
	}
	checkedOut := map[string]bool{}
	for _, line := range strings.Split(listed.String(), "\n") {
		if branch, ok := strings.CutPrefix(line, "branch refs/heads/"); ok {
			checkedOut[branch] = true
		}
	}
	for _, entry := range entries {
		if entry.Branch == "" {
			continue
		}
		if checkedOut[entry.Branch] {
			return zapRefuse("BRANCH_CONFLICT", "branch %s is checked out in another worktree of the destination", entry.Branch)
		}
		resolved, err := runZapGit(ctx, checkout, "rev-parse", "--verify", "--quiet", zapBranchRef(entry.Branch))
		if err != nil && !workspace.GitExitOne(err) {
			return zapRefuse("UNSUPPORTED_LAYOUT", "cannot inspect destination branch: %v", err)
		}
		if err == nil && strings.TrimSpace(resolved.String()) != entry.HeadOID {
			return zapRefuse("BRANCH_CONFLICT", "branch %s already exists in the destination at a different commit", entry.Branch)
		}
	}
	return nil
}

// ZapPrepareHead returns a staged checkout's full HEAD commit.
func ZapPrepareHead(ctx context.Context, worktree string) (string, error) {
	head, err := runZapGit(ctx, worktree, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(head.String()), nil
}

// ZapWorktreeBranchOld returns the commit a worktree's current branch names.
// An absent or detached branch returns absent.
func ZapWorktreeBranchOld(ctx context.Context, worktree, branch string) (string, error) {
	if branch == "" {
		return "absent", nil
	}
	out, err := runZapGit(ctx, worktree, "rev-parse", "--verify", "--quiet", zapBranchRef(branch))
	if err != nil {
		if workspace.GitExitOne(err) {
			return "absent", nil
		}
		return "", zapRefuse("UNSUPPORTED_LAYOUT", "cannot inspect parked branch: %v", err)
	}
	return strings.TrimSpace(out.String()), nil
}

// ZapCheckPrepareTarget refuses symlink parents and any target that is the
// repository's main worktree or contains the slot root or control directory.
func ZapCheckPrepareTarget(repoRoot, target, slotRoot, control string) error {
	if err := zapRefuseParentSymlinks(repoRoot, target); err != nil {
		return err
	}
	if _, err := os.Lstat(target); err == nil {
		main, _, identityErr := ZapGitCheckoutIsMain(context.Background(), target)
		if identityErr != nil {
			return identityErr
		}
		if main {
			return zapRefuse("UNSUPPORTED_LAYOUT", "the main worktree cannot be a transfer target")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	for _, reserved := range []string{slotRoot, control} {
		if reserved == "" {
			continue
		}
		rel, err := filepath.Rel(target, reserved)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			return zapRefuse("UNSUPPORTED_LAYOUT", "worktree target contains the slot root or control directory")
		}
	}
	return nil
}

// ZapWorktreePathsOverlap reports whether either absolute path contains the
// other. Staging and displacement must never live inside a target.
func ZapWorktreePathsOverlap(a, b string) bool {
	return pathContains(a, b) || pathContains(b, a)
}

func pathContains(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && (rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

// ZapRequireSameDevice checks the source of a worktree move against its destination
// parent using the prepare refusal vocabulary.
func ZapRequireSameDevice(source, target, sourceLabel, parentLabel string) error {
	sourceDevice, err := zapNearestDevice(source)
	if err != nil {
		return err
	}
	parent := filepath.Dir(target)
	for {
		if _, err := os.Lstat(parent); err == nil {
			break
		} else if !os.IsNotExist(err) {
			return zapRefuse("UNSUPPORTED_LAYOUT", "cannot inspect worktree %s parent: %v", parentLabel, err)
		}
		next := filepath.Dir(parent)
		if next == parent {
			return zapRefuse("UNSUPPORTED_LAYOUT", "cannot resolve worktree %s parent", parentLabel)
		}
		parent = next
	}
	targetDevice, err := zapNearestDevice(parent)
	if err != nil {
		return err
	}
	if sourceDevice != targetDevice {
		return zapRefuse("STAGING_CROSS_DEVICE", "%s %q and %s parent %q are on different filesystems", sourceLabel, source, parentLabel, parent)
	}
	return nil
}

// ZapSyncTree syncs regular files and symlinks before their directories,
// walking children before parents so the staged generation is durable.
func ZapSyncTree(root string) error {
	var dirs []string
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return nil
		}
		file, err := openRegularNoFollow(path)
		if err != nil {
			return err
		}
		syncErr := file.Sync()
		closeErr := file.Close()
		if syncErr != nil {
			return syncErr
		}
		return closeErr
	}); err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := fsq.SyncDir(dirs[i]); err != nil {
			return err
		}
	}
	return nil
}

func zapNearestDevice(path string) (uint64, error) {
	for {
		if _, err := os.Lstat(path); err == nil {
			return zapPathDevice(path)
		} else if !os.IsNotExist(err) {
			return 0, zapRefuse("UNSUPPORTED_LAYOUT", "cannot inspect staging device %q: %v", path, err)
		}
		next := filepath.Dir(path)
		if next == path {
			return 0, zapRefuse("UNSUPPORTED_LAYOUT", "cannot resolve staging device")
		}
		path = next
	}
}

// ZapPortablePathsCollide reports path equality, ancestry, case-fold or
// Unicode-normalization collisions using the same portable-name rule as export.
func ZapPortablePathsCollide(a, b string) bool {
	if ZapWorktreePathsOverlap(a, b) {
		return true
	}
	a = filepath.ToSlash(filepath.Clean(a))
	b = filepath.ToSlash(filepath.Clean(b))
	a = normNFC(strings.ToLower(a))
	b = normNFC(strings.ToLower(b))
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}
