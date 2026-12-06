package main

import "github.com/avivsinai/agent-message-queue/internal/remote/core"

// liveBusy is an owner's read-only, fixed-text work predicate. It is queried
// only after releasing any other owner's lock, never beneath core.Endpoint.mu.
type liveBusy interface {
	Busy() (busy bool, what string)
}

func busyReason(owners ...liveBusy) (bool, string) {
	for _, owner := range owners {
		if owner == nil {
			continue
		}
		if busy, what := owner.Busy(); busy {
			return true, what
		}
	}
	return false, ""
}

func serveBusy(ep *core.Endpoint, links *linkSet, machines *machineSet, drainer liveBusy) (bool, string) {
	if busy, what := busyReason(ep, links, machines, drainer); busy {
		return true, what
	}
	for _, id := range ep.Targets() {
		attachment, ok := ep.AttachmentOf(id)
		if !ok {
			continue
		}
		if owner, ok := attachment.(liveBusy); ok {
			if busy, what := busyReason(owner); busy {
				return true, what
			}
		}
	}
	return false, ""
}

func (ls *linkSet) Busy() (bool, string) {
	ls.mu.Lock()
	carriers := make([]liveBusy, 0, len(ls.running)+1)
	for _, run := range ls.running {
		carriers = append(carriers, run.carrier)
	}
	pages := ls.pages
	ls.mu.Unlock()
	carriers = append(carriers, pages)
	return busyReason(carriers...)
}
