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
