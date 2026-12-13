package workspace

import (
	"context"
	"fmt"
)

// DiscoverPrimaryWorktree returns the canonical primary checkout from Git's
// worktree registry. It performs one read-only local Git command.
func DiscoverPrimaryWorktree(ctx context.Context, cwd string) (string, error) {
	records, err := worktreeRegistry(ctx, cwd)
	if err != nil {
		return "", err
	}
	if len(records) == 0 || records[0].Path == "" {
		return "", fmt.Errorf("worktree_identity_unreadable: primary checkout is absent")
	}
	return canonicalAuditPath(records[0].Path), nil
}
