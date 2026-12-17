package main

import "github.com/avivsinai/agent-message-queue/internal/board"

// setWatcherHealth retains process-only watcher evidence for the next
// publication. The source pass and the scheduler share it through a mutex;
// an unchanged fact does not create a new generation.
func (r *syncRun) setWatcherHealth(health board.NamedResult) {
	r.healthMu.Lock()
	defer r.healthMu.Unlock()
	r.health = &health
}

func (r *syncRun) clearWatcherHealth() bool {
	r.healthMu.Lock()
	defer r.healthMu.Unlock()
	if r.health == nil {
		return false
	}
	r.health = nil
	return true
}

func (r *syncRun) withWatcherHealth(results []board.NamedResult) []board.NamedResult {
	r.healthMu.Lock()
	defer r.healthMu.Unlock()
	if r.health == nil {
		return results
	}
	out := make([]board.NamedResult, 0, len(results)+1)
	for _, result := range results {
		if result.Name != r.health.Name {
			out = append(out, result)
		}
	}
	out = append(out, *r.health)
	return out
}
