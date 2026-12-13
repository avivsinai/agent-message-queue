package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// SendPeers limits a listed handle to the named peers in both directions.
// Owner and self traffic remain open. An absent map imposes no restrictions.
type SendPeers map[string][]string

func (peers SendPeers) Validate() error {
	for handle, allowed := range peers {
		if handle == thread.HumanHandle {
			return fmt.Errorf("send_peers must not name the owner handle")
		}
		if err := fsq.ValidateHandle(handle); err != nil {
			return fmt.Errorf("send_peers handle: %w", err)
		}
		if len(allowed) == 0 {
			return fmt.Errorf("send_peers for %q must name at least one peer", handle)
		}
		seen := make(map[string]struct{}, len(allowed))
		for _, peer := range allowed {
			if peer == thread.HumanHandle {
				return fmt.Errorf("send_peers for %q must not name the owner handle", handle)
			}
			if err := fsq.ValidateHandle(peer); err != nil {
				return fmt.Errorf("send_peers peer for %q: %w", handle, err)
			}
			if _, duplicate := seen[peer]; duplicate {
				return fmt.Errorf("send_peers for %q repeats %q", handle, peer)
			}
			seen[peer] = struct{}{}
		}
	}
	return nil
}

// SendPeerError reports the one pair and peer list that refused a send.
type SendPeerError struct {
	Sender, Recipient string
	Allowed           []string
}

func (e *SendPeerError) Error() string {
	return fmt.Sprintf("send refused: sender %q cannot message recipient %q; allowed peers: %s",
		e.Sender, e.Recipient, strings.Join(e.Allowed, ", "))
}

// Check reports whether this pair has a rule and whether it is allowed.
func (peers SendPeers) Check(sender, recipient string) (restricted bool, err *SendPeerError) {
	return peers.check(sender, recipient, false)
}

// CheckAcrossProjects refuses every restricted pair. Bare handles and self
// exemptions are local to one project; owner endpoints remain exempt.
func (peers SendPeers) CheckAcrossProjects(sender, recipient string) (restricted bool, err *SendPeerError) {
	return peers.check(sender, recipient, true)
}

func (peers SendPeers) check(sender, recipient string, crossProject bool) (restricted bool, err *SendPeerError) {
	if (sender == recipient && !crossProject) || sender == thread.HumanHandle || isOwnerEndpoint(recipient) {
		return false, nil
	}
	if allowed, ok := peers[recipient]; ok {
		if crossProject || !slices.Contains(allowed, sender) {
			return true, &SendPeerError{Sender: sender, Recipient: recipient, Allowed: allowed}
		}
		restricted = true
	}
	if allowed, ok := peers[sender]; ok {
		if crossProject || !slices.Contains(allowed, recipient) {
			return true, &SendPeerError{Sender: sender, Recipient: recipient, Allowed: allowed}
		}
		restricted = true
	}
	return restricted, nil
}

func isOwnerEndpoint(handle string) bool {
	return handle == thread.HumanHandle || handle == thread.BuzzCarrierHandle || handle == thread.RemoteCarrierHandle
}
