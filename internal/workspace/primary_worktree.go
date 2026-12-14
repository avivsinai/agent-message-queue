package workspace

import "context"

// DiscoverRegisteredWorktrees returns the canonical primary and every
// registered worktree from one read-only local Git command.
func DiscoverRegisteredWorktrees(ctx context.Context, cwd string) (string, []string, error) {
	facts, err := DiscoverRegisteredWorktreeFacts(ctx, cwd)
	if err != nil {
		return "", nil, err
	}
	return facts.Primary, facts.Worktrees, nil
}
