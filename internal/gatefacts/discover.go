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
	repository, _, err := discover(ctx, cwd)
	return repository, err
}

// discover also reports whether Git stopped answering before its deadline.
func discover(ctx context.Context, cwd string) (gate.Repository, bool, error) {
	facts, err := workspace.DiscoverRepository(ctx, cwd)
	return gate.Repository{
		Worktree: facts.Worktree, CommonDir: facts.CommonDir,
		GitIdentityResolved: facts.GitIdentityResolved, NotGitRepository: facts.NotGitRepository,
		Remotes:     facts.Remotes,
		PushRemotes: facts.PushRemotes, DefaultBranches: facts.DefaultBranches,
		RemotePushRefs: facts.RemotePushRefs,
		PushTarget:     gate.PushTarget{Remote: facts.PushTarget.Remote, Branch: facts.PushTarget.Branch},
		CurrentBranch:  facts.CurrentBranch, Tags: facts.Tags, TagsComplete: facts.TagsComplete,
	}, facts.ProbeTimedOut, err
}

// DiscoverForCall adds only the evidence needed by the parsed call. Branch
// claims and shared-checkout identity derive from one worktree-registry read.
// Roster and identity evidence is separate from Git repository facts.
func DiscoverForCall(ctx context.Context, policy gate.Policy, facts gate.Facts, scope QueueScope) (gate.Facts, error) {
	repository, timedOut, err := discover(ctx, facts.Cwd)
	facts.Repository = repository
	if err != nil {
		return facts, err
	}
	if timedOut {
		// Without a repository identity, later evidence is late evidence: it
		// must not start another Git read or complete an approval identity.
		expired, expire := context.WithCancel(ctx)
		expire()
		ctx = expired
	}
	branchNeeded, branchErr := gate.NeedsBranchWorktrees(policy, facts)
	branchNeeded = branchErr == nil && branchNeeded
	sharedNeeded := gate.NeedsSharedCheckoutFacts(policy, facts)
	var registry workspace.RegisteredWorktreeFacts
	var registryErr error
	if branchNeeded || sharedNeeded && scope.Queue {
		registry, registryErr = workspace.DiscoverRegisteredWorktreeFacts(ctx, repository.Worktree)
	}
	if branchNeeded {
		facts.Repository.BranchWorktrees = registry.BranchWorktrees
		facts.Repository.BranchWorktreesComplete = registryErr == nil
	}
	if sharedNeeded {
		facts.Checkout, facts.Seats = resolveSharedCheckout(repository, scope, registry, registryErr)
	}
	facts = ResolveDirectories(ctx, facts)
	if ctx.Err() != nil {
		// Late directory evidence is not an identity. Keep the ordinary ask
		// path; its owner decision is one-time because the snapshot is incomplete.
		facts.ResolvedDirectories = nil
		facts.DirectoryResolutionComplete = false
	}
	// Decide owns the user-facing invalid-input result and its audit action.
	return facts, nil
}
