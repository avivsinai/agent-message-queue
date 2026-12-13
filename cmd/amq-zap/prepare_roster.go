package main

import (
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
)

// mergeRoster combines the parked and incoming portable rosters without
// writing either root. Local version and creation evidence remain authoritative;
// incoming-only handles append in manifest order. Portable rosters reject
// unknown keys and policy, so neither can be silently dropped by the merge.
func mergeRoster(parked, incoming []byte) ([]byte, error) {
	local, err := zapstate.Roster(parked)
	if err != nil {
		return nil, fmt.Errorf("PARKED_DIVERGED: invalid parked roster: %v", err)
	}
	remote, err := zapstate.Roster(incoming)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(local.Agents))
	for _, handle := range local.Agents {
		seen[handle] = true
	}
	for _, handle := range remote.Agents {
		if !seen[handle] {
			seen[handle] = true
			local.Agents = append(local.Agents, handle)
		}
	}
	merged, err := config.MarshalPreservingUnknowns(parked, local)
	if err != nil {
		return nil, err
	}
	return append(merged, '\n'), nil
}
