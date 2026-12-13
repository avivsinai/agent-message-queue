package gatefacts

import (
	"context"
	"errors"
	"log"
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

// QueueScope carries declared agents read through authenticated root
// capabilities. Empty means native use with no AMQ seats. No path fallback is
// accepted as queue evidence.
type QueueScope struct {
	Queue       bool
	Agents      []string
	AgentsKnown bool
	Err         error
	ReadBase    func() (agents []string, known bool, err error)
}

var sharedCheckoutResolve = ResolveSharedCheckout

// PrepareSharedCheckout performs the pure covered-command check before any
// new read. Every CLI, hook, permission, and approval-reuse caller shares this
// function, so an uncovered command causes zero registry reads in every path.
func PrepareSharedCheckout(ctx context.Context, cwd string, policy gate.Policy, facts gate.Facts, scope QueueScope) (gate.Facts, error) {
	needed, err := gate.NeedsSharedCheckoutFacts(policy, facts)
	if err != nil || !needed {
		return facts, err
	}
	var evidenceErr error
	facts.Repository, evidenceErr = sharedCheckoutResolve(ctx, cwd, facts.Repository, scope)
	if evidenceErr != nil {
		log.Printf("shared checkout evidence is unknown: %v", evidenceErr)
	}
	return facts, nil
}

// ResolveSharedCheckout lazily reads primary-checkout facts and combines them
// with pinned declared-seat evidence. Failures stay unknown so the pure gate
// asks rather than allowing a covered mutation.
func ResolveSharedCheckout(ctx context.Context, cwd string, repository gate.Repository, scope QueueScope) (gate.Repository, error) {
	repository.Checkout = gate.CheckoutUnknown
	primary, worktrees, err := workspace.DiscoverRegisteredWorktrees(ctx, cwd)
	if err == nil {
		switch (route.Walker{}).RelateTrees(repository.Worktree, primary) {
		case route.TreeRelationSame:
			repository.Checkout = gate.CheckoutPrimary
		case route.TreeRelationDifferent:
			for _, worktree := range worktrees[1:] {
				if (route.Walker{}).RelateTrees(repository.Worktree, worktree) == route.TreeRelationSame {
					repository.Checkout = gate.CheckoutLinked
					break
				}
			}
		}
	}
	if scope.ReadBase != nil {
		agents, known, baseErr := scope.ReadBase()
		scope.Agents = append(slices.Clip(scope.Agents), agents...)
		scope.AgentsKnown = scope.AgentsKnown && known
		scope.Err = errors.Join(scope.Err, baseErr)
	}
	repository.Seats = sharedSeatPresence(scope)
	return repository, errors.Join(err, scope.Err)
}

func sharedSeatPresence(scope QueueScope) gate.SeatPresence {
	if !scope.Queue {
		return gate.SeatsAbsent
	}
	if !scope.AgentsKnown {
		return gate.SeatsUnknown
	}
	for _, handle := range scope.Agents {
		if handle != thread.HumanHandle {
			return gate.SeatsPresent
		}
	}
	return gate.SeatsAbsent
}
