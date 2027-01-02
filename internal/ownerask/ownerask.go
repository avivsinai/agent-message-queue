// Package ownerask holds the owner's side of open requests: the facts of one
// opener that the board and amq both show, and the project query that finds
// the requests the owner still owes. DecisionLabel is the one rule by which
// the phone and amq owner answer turn the owner's typed text into an option.
package ownerask

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzevent"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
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

// DecisionLabel returns the label of the option that the owner's typed answer
// names, by one rule for the phone and the terminal. The text as typed names
// the option whose label folds to it, with case and Unicode form folded.
// Else, after leading chat mentions, it is an option number (1 is the first
// option) or such a label. A text that two labels fold to names no option.
func DecisionLabel(options []format.DecisionOption, answer string) (string, bool) {
	raw := strings.TrimSpace(answer)
	if label, matched, ambiguous := matchLabel(options, raw); matched || ambiguous {
		return label, matched
	}
	words := buzzevent.DropMentions(raw)
	if number, ok := dialog.OptionNumber(words); ok {
		if number < 1 || number > len(options) {
			return "", false
		}
		return options[number-1].Label, true
	}
	label, matched, _ := matchLabel(options, words)
	return label, matched
}

func matchLabel(options []format.DecisionOption, text string) (label string, matched, ambiguous bool) {
	folded := foldLabel(text)
	for _, option := range options {
		if foldLabel(option.Label) != folded {
			continue
		}
		if label != "" {
			return "", false, true
		}
		label = option.Label
	}
	return label, label != "", false
}

func foldLabel(text string) string {
	return cases.Fold().String(norm.NFC.String(text))
}

// OptionChoices names each option by its number and label, as in
// "1 (Ship) or 2 (Wait)".
func OptionChoices(options []format.DecisionOption) string {
	choices := make([]string, 0, len(options))
	for i, option := range options {
		choices = append(choices, fmt.Sprintf("%d (%s)", i+1, option.Label))
	}
	return strings.Join(choices, " or ")
}

// Open reads each root on its own, so a root, or one mailbox folder of it,
// that cannot be read is reported and the others still count. It joins the
// copies of each message across the roots and reduces the whole project once,
// so a reply or settlement in any session closes the request. The cutoff goes
// only to the reduction: every file is read, an opener created before a
// nonzero cutoff stays listed as Expired, and a late reply still closes it. A
// non-nil cache supplies the headers of the files that did not change since
// its last Open, and keeps the headers of this one.
func Open(roots []thread.ScanRoot, cutoff time.Time, cache *Cache) Result {
	var entries []thread.Entry
	skipped := []thread.Skipped{}
	read := 0
	at := map[string]int{}
	kept := map[string]thread.CachedHeader{}
	opened := 0
	for _, root := range roots {
		root.SkipUnread = true
		before := len(skipped)
		var headers thread.HeaderCache
		if cache != nil {
			headers = rootHeaders{headers: cache.headers, root: root.Root}
		}
		scan, err := thread.CollectAllCached([]thread.ScanRoot{root}, time.Time{}, headers, func(path string, err error) error {
			skipped = append(skipped, thread.Skipped{Path: path, Error: err.Error()})
			return nil
		})
		if err != nil {
			skipped = append(skipped, thread.Skipped{Path: root.Root, Error: err.Error()})
			continue
		}
		if !slices.ContainsFunc(skipped[before:], func(sk thread.Skipped) bool { return NotRead(sk, root.Root) }) {
			read++
		}
		opened += scan.HeaderReads
		if cache != nil {
			keep(kept, scan)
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
	if cache != nil {
		cache.headers = kept
	}
	// The unresolved messages come from a reduction without the settled
	// rule of Requests, so the coverage still names each gap.
	red := thread.ReduceObligations(roots, entries, cutoff, nil)
	owner, ambiguous := Requests(entries, cutoff)
	// Only a message to or from the owner can open or close an owner request.
	apart := func(id, from string) bool {
		return from != thread.HumanHandle && !slices.Contains(entries[at[id]].To, thread.HumanHandle)
	}
	found := Result{
		Owner:      owner,
		Owed:       slices.DeleteFunc(slices.Clone(owner), func(ob *thread.Obligation) bool { return ob.Closed }),
		Skipped:    append(skipped, red.Skipped...),
		Unresolved: slices.DeleteFunc(red.Unresolved, func(u thread.Unresolved) bool { return apart(u.ID, u.From) }),
		Ambiguous:  slices.DeleteFunc(ambiguous, func(a thread.Ambiguous) bool { return apart(a.ID, a.From) }),
		Read:       read,
		Opened:     opened,
		Entries:    entries,
		roots:      roots,
		reduction:  red,
	}
	found.refreshFollows()
	return found
}

// Requests returns the obligations of the owner handle in entries, open and
// closed, and the ambiguous messages of the same reduction. It counts a
// missing earlier message as settled, as the board counts what it pruned: a
// request whose earlier message is gone still waits unless a later message
// closed it. A follow-up whose first request is gone is listed until a
// message closes the follow-up itself.
func Requests(entries []thread.Entry, cutoff time.Time) ([]*thread.Obligation, []thread.Ambiguous) {
	held := make(map[string]bool, len(entries))
	for _, entry := range entries {
		held[entry.ID] = true
	}
	red := thread.ReduceObligations(nil, entries, cutoff, func(id string) bool { return !held[id] })
	return slices.DeleteFunc(red.Obligations, func(ob *thread.Obligation) bool {
		return ob.Owner.Handle != thread.HumanHandle
	}), red.Ambiguous
}

// Result is what Open found. Owner holds every obligation of the owner
// handle, and Owed the ones that are not closed. Skipped names what could not
// be read or dated: a whole root by its directory, one mailbox folder, or one
// file. Unresolved and Ambiguous name each message to or from the owner whose
// earlier message is missing, or whose effect cannot be decided. Read counts
// the roots whose folders were all read, and Opened the files opened in the
// roots that count reads.
type Result struct {
	Owner          []*thread.Obligation
	Owed           []*thread.Obligation
	Skipped        []thread.Skipped
	Unresolved     []thread.Unresolved
	Ambiguous      []thread.Ambiguous
	Read           int
	Opened         int
	Entries        []thread.Entry
	Follows        []thread.Follow
	FollowControls map[string]thread.FollowControl
	FollowCoverage thread.FollowCoverage
	roots          []thread.ScanRoot
	reduction      *thread.Reduction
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

// NotRead reports whether sk is one of roots or a mailbox folder in one of
// them, so any message of that root may be missing. A skipped file is only
// the message it is named for.
func NotRead(sk thread.Skipped, roots ...string) bool {
	return slices.ContainsFunc(roots, func(root string) bool {
		agents := filepath.Join(root, "agents") + string(filepath.Separator)
		return sk.Path == root || strings.HasPrefix(sk.Path, agents) && filepath.Ext(sk.Path) != ".md"
	})
}

// Missed reports whether a read that no longer lists request id may have
// missed it, so the request may still wait: one of roots, the roots that held
// the request, was not read in full, a skipped file is named for it, or an
// earlier message of the request could not be read or dated. A missing earlier
// message does not count: the list decides that.
func Missed(skipped []thread.Skipped, unresolved []thread.Unresolved, id string, roots ...string) bool {
	return slices.ContainsFunc(skipped, func(sk thread.Skipped) bool {
		return NotRead(sk, roots...) || filepath.Base(sk.Path) == id+".md"
	}) || slices.ContainsFunc(unresolved, func(un thread.Unresolved) bool { return un.ID == id && un.Reason == "skipped" })
}
