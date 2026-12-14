package gatefacts

import (
	"context"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

// QueueScope names the authenticated queue roots and the acting handle.
// Root and BaseRoot are paths established by the CLI or hook's pinned scope.
type QueueScope struct {
	Queue    bool
	Root     string
	BaseRoot string
	Actor    string
}

func resolveSharedCheckout(ctx context.Context, repository gate.Repository, scope QueueScope) (gate.CheckoutKind, gate.SeatPresence) {
	if !scope.Queue {
		return gate.CheckoutUnknown, gate.SeatsAbsent
	}
	checkout := gate.CheckoutUnknown
	primary, worktrees, err := workspace.DiscoverRegisteredWorktrees(ctx, repository.Worktree)
	if err == nil {
		switch (route.Walker{}).RelateTrees(repository.Worktree, primary) {
		case route.TreeRelationSame:
			checkout = gate.CheckoutPrimary
		case route.TreeRelationDifferent:
			for _, worktree := range worktrees[1:] {
				if (route.Walker{}).RelateTrees(repository.Worktree, worktree) == route.TreeRelationSame {
					checkout = gate.CheckoutLinked
					break
				}
			}
		}
	}
	return checkout, sharedSeatPresence(scope)
}

func sharedSeatPresence(scope QueueScope) gate.SeatPresence {
	if scope.Root == "" {
		return gate.SeatsUnknown
	}
	root, err := openScopeRoot(scope.Root)
	if err != nil {
		return gate.SeatsUnknown
	}
	defer func() { _ = root.Close() }()
	var base *fsq.DeliveryRoot
	if scope.BaseRoot != "" && filepath.Clean(scope.BaseRoot) != filepath.Clean(scope.Root) {
		base, err = openScopeRoot(scope.BaseRoot)
		if err != nil {
			return gate.SeatsUnknown
		}
		defer func() { _ = base.Close() }()
	}
	declarations := roster.ForDeliveryRoots(root, base)
	known := declarations.Err() == nil
	handles := map[string]bool{}
	for _, declaration := range declarations {
		known = known && declaration.AgentsKnown
		for _, handle := range declaration.Agents {
			handles[handle] = true
		}
	}
	for _, observedRoot := range []*fsq.DeliveryRoot{root, base} {
		if observedRoot == nil {
			continue
		}
		observed, err := roster.ObservedDeliveryRoot(observedRoot)
		if err != nil {
			return gate.SeatsUnknown
		}
		for _, handle := range observed {
			handles[handle] = true
		}
	}
	delete(handles, thread.HumanHandle)
	delete(handles, scope.Actor)
	if !known {
		return gate.SeatsUnknown
	}
	if len(handles) > 0 {
		return gate.SeatsPresent
	}
	return gate.SeatsAbsent
}

func openScopeRoot(path string) (*fsq.DeliveryRoot, error) {
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		return nil, err
	}
	return fsq.OpenDeliveryRoot(path, identity)
}
