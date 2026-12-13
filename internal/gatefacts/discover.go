// Package gatefacts converts workspace discovery to the pure gate's facts.
// Git execution belongs to internal/workspace, not to the gate or adapters.
package gatefacts

import (
	"context"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

// Discover reads the working tree, effective push destinations, current
// branch, remote HEADs, and tags through bounded, read-only Git commands.
func Discover(ctx context.Context, cwd string) (gate.Repository, error) {
	facts, err := workspace.DiscoverRepository(ctx, cwd)
	return gate.Repository{
		Worktree: facts.Worktree, CommonDir: facts.CommonDir,
		GitIdentityResolved: facts.GitIdentityResolved, NotGitRepository: facts.NotGitRepository,
		Remotes:     facts.Remotes,
		PushRemotes: facts.PushRemotes, DefaultBranches: facts.DefaultBranches,
		RemotePushRefs: facts.RemotePushRefs,
		PushTarget:     gate.PushTarget{Remote: facts.PushTarget.Remote, Branch: facts.PushTarget.Branch},
		CurrentBranch:  facts.CurrentBranch, Tags: facts.Tags, TagsComplete: facts.TagsComplete,
	}, err
}

// DiscoverForCall adds branch claims only when the shared gate parser finds a
// branch push. Registry failure stays an incomplete fact for gitPush to report.
func DiscoverForCall(ctx context.Context, policy gate.Policy, facts gate.Facts) (gate.Repository, error) {
	repository, err := Discover(ctx, facts.Cwd)
	if err != nil {
		return repository, err
	}
	facts.Repository = repository
	needed, err := gate.NeedsBranchWorktrees(policy, facts)
	if err == nil && needed {
		repository.BranchWorktrees, repository.BranchWorktreesComplete = workspace.DiscoverBranchWorktrees(ctx, repository.Worktree)
	}
	// Decide owns the user-facing invalid-input result and its audit action.
	return repository, nil
}
