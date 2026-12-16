package launch

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// IdleTerminals returns the candidate terminal IDs that are still present and
// at an idle shell. It is deliberately read-only and never closes a terminal.
func (b *GhosttyBackend) IdleTerminals(ctx context.Context, candidateIDs []string) ([]string, error) {
	candidates := map[string]bool{}
	for _, id := range candidateIDs {
		normalized, err := normalizeGhosttyUUID(id)
		if err != nil {
			return nil, fmt.Errorf("previous terminal %s: %w", id, err)
		}
		candidates[normalized] = true
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	windows, err := b.listWindowIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("list restored terminals: %w", err)
	}
	present := map[string]bool{}
	for _, window := range windows {
		terminals, err := b.windowTerminals(ctx, window)
		if err != nil {
			return nil, fmt.Errorf("list terminals in window %s: %w", window, err)
		}
		for _, id := range terminals {
			if candidates[id] {
				present[id] = true
			}
		}
	}
	ids := make([]string, 0, len(present))
	for id := range present {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	idle := make([]string, 0, len(ids))
	for _, id := range ids {
		tty, err := b.run(ctx, "terminal-tty", id)
		if err != nil || !strings.HasPrefix(tty, "/dev/") {
			return nil, fmt.Errorf("terminal %s is unreadable", id)
		}
		raw, err := b.run(ctx, "terminal-processes", strings.TrimPrefix(tty, "/dev/"))
		if err != nil {
			return nil, fmt.Errorf("terminal %s process table is unreadable: %w", id, err)
		}
		if _, err := ghosttyPaneForeground(raw); err != nil {
			continue
		}
		idle = append(idle, id)
	}
	return idle, nil
}
