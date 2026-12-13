package gatefacts

import (
	"context"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

// QueueScope is an authenticated queue root and its base. Empty means native
// use with no AMQ seats; it never falls back to ambient directory discovery.
type QueueScope struct {
	Root     string
	BaseRoot string
}

// ResolveSharedCheckout lazily reads primary-checkout and declared-seat facts
// for a command already matched by gate.NeedsSharedCheckoutFacts. Failures stay
// unknown so the pure gate asks rather than allowing a covered mutation.
func ResolveSharedCheckout(ctx context.Context, cwd string, repository gate.Repository, scope QueueScope) gate.Repository {
	repository.Checkout = gate.CheckoutUnknown
	primary, err := workspace.DiscoverPrimaryWorktree(ctx, cwd)
	if err == nil {
		switch (route.Walker{}).RelateTrees(repository.Worktree, primary) {
		case route.TreeRelationSame:
			repository.Checkout = gate.CheckoutPrimary
		case route.TreeRelationDifferent:
			repository.Checkout = gate.CheckoutLinked
		}
	}
	repository.Seats = sharedSeatPresence(scope)
	return repository
}

func sharedSeatPresence(scope QueueScope) gate.SeatPresence {
	if scope.Root == "" {
		if scope.BaseRoot != "" {
			return gate.SeatsUnknown
		}
		return gate.SeatsAbsent
	}
	base := scope.BaseRoot
	if base == "" {
		base = scope.Root
	}
	declarations := roster.For(scope.Root, base)
	if declarations.Err() != nil {
		return gate.SeatsUnknown
	}
	for _, declaration := range declarations {
		for _, handle := range declaration.Agents {
			if handle != thread.HumanHandle {
				return gate.SeatsPresent
			}
		}
	}
	return gate.SeatsAbsent
}
