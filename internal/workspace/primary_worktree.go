package workspace

import (
	"context"
	"fmt"
)

// DiscoverPrimaryWorktree returns the canonical primary checkout from Git's
// worktree registry. It performs one read-only local Git command.
func DiscoverPrimaryWorktree(ctx context.Context, cwd string) (string, error) {
	primary, _, err := DiscoverRegisteredWorktrees(ctx, cwd)
	return primary, err
}

// DiscoverRegisteredWorktrees returns the canonical primary and every
// registered worktree from one read-only local Git command.
func DiscoverRegisteredWorktrees(ctx context.Context, cwd string) (string, []string, error) {
	records, err := worktreeRegistry(ctx, cwd)
	if err != nil {
		return "", nil, err
	}
	if len(records) == 0 || records[0].Path == "" {
		return "", nil, fmt.Errorf("worktree_identity_unreadable: primary checkout is absent")
	}
	paths := make([]string, 0, len(records))
	for _, record := range records {
		if record.Path != "" {
			paths = append(paths, canonicalAuditPath(record.Path))
		}
	}
	return canonicalAuditPath(records[0].Path), paths, nil
}
