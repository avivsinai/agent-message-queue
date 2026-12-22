package zapworktree

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

// ZapWorktreeIdentity is the complete recorded state of one linked checkout.
type ZapWorktreeIdentity struct {
	Path          string
	Head          string
	Branch        string
	AdminDir      string
	CommonDir     string
	ContentDigest string
	IndexTree     string
}

// VerifyZapWorktreeIdentity verifies one checkout as a whole before a caller
// records or changes it. The first differing field names the absolute path.
func VerifyZapWorktreeIdentity(ctx context.Context, expected ZapWorktreeIdentity) (ZapWorktreeIdentity, error) {
	var err error
	for _, item := range []struct {
		name  string
		value *string
	}{{"path", &expected.Path}, {"admin dir", &expected.AdminDir}, {"common dir", &expected.CommonDir}} {
		if *item.value == "" {
			continue
		}
		*item.value, err = canonicalZapWorktreePath(*item.value)
		if err != nil {
			return ZapWorktreeIdentity{}, zapRefuse("REPAIR_REQUIRED", "cannot resolve worktree %s: %v", item.name, err)
		}
	}
	actual, err := workspace.WorktreeGitIdentity(ctx, expected.Path)
	if err != nil {
		return ZapWorktreeIdentity{}, err
	}
	if err := workspace.VerifyLinkedWorktreeIdentity(expected.Path, actual); err != nil {
		return ZapWorktreeIdentity{}, err
	}
	result := expected
	result.AdminDir, result.CommonDir = actual.GitDir, actual.CommonDir
	if expected.AdminDir != "" && filepath.Clean(actual.GitDir) != filepath.Clean(expected.AdminDir) {
		return ZapWorktreeIdentity{}, zapRefuse("PLAN_MISMATCH", "worktree admin dir differs at %s", expected.Path)
	}
	if expected.CommonDir != "" && filepath.Clean(actual.CommonDir) != filepath.Clean(expected.CommonDir) {
		return ZapWorktreeIdentity{}, zapRefuse("PLAN_MISMATCH", "worktree common dir differs at %s", expected.Path)
	}
	head, err := runZapGit(ctx, expected.Path, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return ZapWorktreeIdentity{}, zapRefuse("REPAIR_REQUIRED", "cannot inspect HEAD at %s: %v", expected.Path, err)
	}
	result.Head = strings.TrimSpace(head.String())
	if expected.Head != "" && result.Head != expected.Head {
		return ZapWorktreeIdentity{}, zapRefuse("PLAN_MISMATCH", "worktree HEAD differs at %s", expected.Path)
	}
	result.Branch = ""
	branch, branchErr := runZapGit(ctx, expected.Path, "symbolic-ref", "--quiet", "HEAD")
	if branchErr != nil && !workspace.GitExitOne(branchErr) {
		return ZapWorktreeIdentity{}, zapRefuse("REPAIR_REQUIRED", "cannot inspect symbolic HEAD at %s: %v", expected.Path, branchErr)
	}
	if branchErr == nil {
		result.Branch = strings.TrimPrefix(strings.TrimSpace(branch.String()), "refs/heads/")
	}
	if result.Branch != expected.Branch {
		return ZapWorktreeIdentity{}, zapRefuse("PLAN_MISMATCH", "worktree symbolic HEAD differs at %s", expected.Path)
	}
	if expected.ContentDigest == "" && expected.IndexTree == "" {
		return result, nil
	}
	content, index, err := worktreeIdentity(ctx, expected.Path, expected.IndexTree)
	if err != nil {
		return ZapWorktreeIdentity{}, err
	}
	result.ContentDigest, result.IndexTree = content, index
	if content != expected.ContentDigest {
		return ZapWorktreeIdentity{}, zapRefuse("PLAN_MISMATCH", "worktree content differs at %s", expected.Path)
	}
	if index != expected.IndexTree {
		return ZapWorktreeIdentity{}, zapRefuse("PLAN_MISMATCH", "worktree index differs at %s", expected.Path)
	}
	return result, nil
}
