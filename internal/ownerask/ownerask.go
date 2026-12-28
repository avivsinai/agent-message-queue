// Package ownerask holds the owner's side of open requests: the facts of one
// opener that the board and amq both show, and the project query that finds
// the requests the owner still owes.
package ownerask

import (
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Decision reads a message's decision block. ok is false, and why names the
// reason in one short sentence, when the stored fact says the raw context
// repeated a key, the block does not parse, the task_ref is malformed, or the
// block disagrees with its message's envelope.
func Decision(m thread.Entry) (d format.Decision, ok bool, why string) {
	if m.ContextError != "" {
		return format.Decision{}, false, "the message's context repeats the key " + m.ContextError
	}
	d, present, err := format.ParseDecision(m.Context)
	if err != nil {
		return format.Decision{}, false, err.Error()
	}
	if !present {
		return format.Decision{}, false, ""
	}
	if _, _, err := format.ParseTaskRef(m.Context); err != nil {
		return format.Decision{}, false, err.Error()
	}
	envelope := format.DecisionEnvelope{
		Kind:     m.Kind,
		Opens:    thread.OpensObligation(m.Kind, m.Labels),
		Priority: m.Priority,
		Notify:   m.Notify,
		Timers:   m.ReplyBy != "" || m.NewsBy != "",
	}
	if err := d.CheckEnvelope(envelope); err != nil {
		return format.Decision{}, false, err.Error()
	}
	return d, true, ""
}

// Options are the decision options the owner may pick on the board or in a
// terminal. A permission-learning question keeps only its block, deny and
// write options: the owner answers the others on the phone.
func Options(labels []string, options []format.DecisionOption) []format.DecisionOption {
	if !permlearn.IsQuestion(labels) {
		return options
	}
	return slices.DeleteFunc(slices.Clone(options), func(option format.DecisionOption) bool {
		return option.Label != permlearn.LabelBlock && option.Label != permlearn.DenyDecisionLabel() &&
			option.Label != permlearn.WriteDecisionLabel()
	})
}

// Open reads each root on its own, so a root that cannot be read is reported
// and the others still count. It joins the copies of each message across the
// roots and reduces the whole project once, so a reply or settlement in any
// session closes the request. The cutoff goes only to the reduction: every
// file is read, an opener created before a nonzero cutoff stays listed as
// Expired, and a late reply still closes it.
func Open(roots []thread.ScanRoot, cutoff time.Time) Result {
	var entries []thread.Entry
	skipped := []thread.Skipped{}
	read := 0
	at := map[string]int{}
	for _, root := range roots {
		scan, err := thread.CollectAll([]thread.ScanRoot{root}, time.Time{}, nil, func(path string, err error) error {
			skipped = append(skipped, thread.Skipped{Path: path, Error: err.Error()})
			return nil
		})
		if err != nil {
			skipped = append(skipped, thread.Skipped{Path: root.Root, Error: err.Error()})
			continue
		}
		read++
		for _, entry := range scan.Entries {
			if i, ok := at[entry.ID]; ok {
				entries[i].Occurrences = append(entries[i].Occurrences, entry.Occurrences...)
				continue
			}
			at[entry.ID] = len(entries)
			entries = append(entries, entry)
		}
	}
	red := thread.ReduceObligations(nil, entries, cutoff, nil)
	// Only a message to or from the owner can open or close an owner request.
	apart := func(id, from string) bool {
		return from != thread.HumanHandle && !slices.Contains(entries[at[id]].To, thread.HumanHandle)
	}
	result := Result{
		Owed: slices.DeleteFunc(red.Obligations, func(ob *thread.Obligation) bool {
			return ob.Closed || ob.Owner.Handle != thread.HumanHandle
		}),
		Skipped:    append(skipped, red.Skipped...),
		Unresolved: slices.DeleteFunc(append([]thread.Unresolved{}, red.Unresolved...), func(u thread.Unresolved) bool { return apart(u.ID, u.From) }),
		Ambiguous:  slices.DeleteFunc(append([]thread.Ambiguous{}, red.Ambiguous...), func(a thread.Ambiguous) bool { return apart(a.ID, a.From) }),
		Read:       read,
	}
	// The reduction never opens work from a message whose earlier message is
	// missing, but a request to the owner still waits: list it as open.
	for _, un := range result.Unresolved {
		opener := &entries[at[un.ID]]
		if !thread.OpensObligation(opener.Kind, opener.Labels) {
			continue
		}
		thread.VisitEntryDirectParties(opener, func(requester, owner thread.Participant) {
			if owner.Handle == thread.HumanHandle && owner != requester {
				expired := !cutoff.IsZero() && opener.RawTime.Before(cutoff)
				result.Owed = append(result.Owed, &thread.Obligation{Opener: opener, Owner: owner, Requester: requester, Expired: expired})
			}
		})
	}
	return result
}

// Result is what Open found. Owed holds the obligations of the owner handle
// that are not closed. Skipped names what could not be read or dated: a whole
// root by its directory, or one file. Unresolved and Ambiguous name each
// message to or from the owner whose earlier message is missing, or whose
// effect cannot be decided. Read counts the roots read.
type Result struct {
	Owed       []*thread.Obligation
	Skipped    []thread.Skipped
	Unresolved []thread.Unresolved
	Ambiguous  []thread.Ambiguous
	Read       int
}

// Complete reports whether every root and file was read and every message
// that could hide an owner request was judged. A reply of the owner whose
// earlier message is missing can only close a request, so it does not count.
func (r Result) Complete() bool {
	for _, un := range r.Unresolved {
		if un.From != thread.HumanHandle || slices.Contains(thread.OpenerKinds, un.Kind) {
			return false
		}
	}
	return len(r.Skipped)+len(r.Ambiguous) == 0
}
