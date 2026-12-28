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

// Decision is the one reader of a message's decision block, used by the
// board's item options, decided rows and answer resolution, and by amq owner
// list: a stale page cannot answer a message that is no longer valid. ok is
// false, and why names the reason in one short sentence, when the stored fact
// says the raw context repeated a key, the block does not parse, the task_ref
// is malformed, or the block disagrees with its message's envelope.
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

// PermissionLearning reports whether labels mark a permission-learning
// question.
func PermissionLearning(labels []string) bool {
	return slices.Contains(labels, "permlearn")
}

// Options are the decision options the owner may pick on the board or in a
// terminal. A permission-learning question keeps only its block, deny and
// write options: the owner answers the others on the phone.
func Options(labels []string, options []format.DecisionOption) []format.DecisionOption {
	if !PermissionLearning(labels) {
		return options
	}
	return slices.DeleteFunc(slices.Clone(options), func(option format.DecisionOption) bool {
		return option.Label != permlearn.LabelBlock && option.Label != permlearn.DenyDecisionLabel() &&
			option.Label != permlearn.WriteDecisionLabel()
	})
}

// Failure is a root, or one file in it when Path is set, that could not be
// read.
type Failure struct {
	Session string `json:"session"`
	Path    string `json:"path,omitempty"`
	Error   string `json:"error"`
}

// Open reads each root on its own, so a root that cannot be read is reported
// and the others still count. It joins the copies of each message across the
// roots and reduces the whole project once, so a reply or settlement in any
// session closes the request. It returns the obligations of the owner handle
// that are not closed, in opener order. The cutoff goes only to the
// reduction: every file is read, an opener created before a nonzero cutoff
// stays listed as Expired, and a late reply still closes it.
func Open(roots []thread.ScanRoot, cutoff time.Time) ([]*thread.Obligation, []Failure) {
	var entries []thread.Entry
	failed := []Failure{}
	at := map[string]int{}
	for _, root := range roots {
		scan, err := thread.CollectAll([]thread.ScanRoot{root}, time.Time{}, nil, func(path string, err error) error {
			failed = append(failed, Failure{Session: root.Session, Path: path, Error: err.Error()})
			return nil
		})
		if err != nil {
			failed = append(failed, Failure{Session: root.Session, Error: err.Error()})
			continue
		}
		for _, entry := range scan.Entries {
			if i, ok := at[entry.ID]; ok {
				entries[i].Occurrences = append(entries[i].Occurrences, entry.Occurrences...)
				continue
			}
			at[entry.ID] = len(entries)
			entries = append(entries, entry)
		}
	}
	owed := thread.ReduceObligations(nil, entries, cutoff, nil).Obligations
	return slices.DeleteFunc(owed, func(ob *thread.Obligation) bool {
		return ob.Closed || ob.Owner.Handle != thread.HumanHandle
	}), failed
}
