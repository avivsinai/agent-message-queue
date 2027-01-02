package cli

import (
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// followRetentionIDs retains every follow/end pair. While a follow is live it
// also retains the original and current request and every retained descendant
// that can close or replace it. An ended request needs no target evidence:
// the checked end is final.
func followRetentionIDs(root string) (map[string]bool, error) {
	base, err := sessionBaseRoot(root)
	if err != nil {
		return nil, err
	}
	found, err := ownerProjectFollows(base)
	if err != nil {
		return nil, err
	}
	retained := map[string]bool{}
	live := map[string]bool{}
	for _, follow := range found.Follows {
		retained[follow.Record.ID] = true
		if follow.End != nil {
			retained[follow.End.ID] = true
		}
		if follow.State == thread.FollowEnded {
			continue
		}
		live[follow.Record.ID] = true
		if target := followOriginalTarget(follow.Record); target != "" {
			live[target] = true
		}
		if follow.Target != "" {
			live[follow.Target] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for _, entry := range found.Entries {
			if live[entry.ID] {
				continue
			}
			for _, ref := range entry.Refs {
				if live[ref] {
					live[entry.ID] = true
					changed = true
					break
				}
			}
		}
	}
	for id := range live {
		retained[id] = true
	}
	return retained, nil
}
