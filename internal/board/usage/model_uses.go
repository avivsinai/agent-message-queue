package usage

import (
	"cmp"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// ModelUse says that one conversation of a seat used Model from From to To.
// It holds no path and no text. Uses is the number of responses that one read
// counted in the interval, so it is a lower bound for an interval that is
// longer than the read.
type ModelUse struct {
	Harness        string    `json:"harness"`
	ConversationID string    `json:"conversation_id"`
	Model          string    `json:"model"`
	Subagent       bool      `json:"subagent,omitempty"`
	From           time.Time `json:"from"`
	To             time.Time `json:"to"`
	Uses           int       `json:"uses"`
}

// ModelUses holds the uses of each seat, keyed by RosterKey.UseKey.
type ModelUses map[string][]ModelUse

// UseKey is the seat's key in ModelUses.
func (k RosterKey) UseKey() string { return k.Session + "/" + k.Handle }

// modelUseGap is the time without a use that ends an interval.
const modelUseGap = 30 * time.Minute

// HistoryHasAllUses reports whether the usage history keeps the uses of this
// harness. The other harnesses have only the uses of the board's read span.
func HistoryHasAllUses(harness string) bool { return harness == Claude || harness == Pi }

// compareUseKey orders uses by what they are a use of.
func compareUseKey(a, b ModelUse) int {
	subagent := 0
	if a.Subagent != b.Subagent {
		subagent = 1
		if b.Subagent {
			subagent = -1
		}
	}
	return cmp.Or(cmp.Compare(a.Harness, b.Harness), cmp.Compare(a.ConversationID, b.ConversationID),
		cmp.Compare(a.Model, b.Model), subagent)
}

// joinUses joins the uses of one seat that are no more than modelUseGap
// apart. count gives the uses of two joined intervals.
func joinUses(uses []ModelUse, count func(earlier, later ModelUse) int) []ModelUse {
	slices.SortStableFunc(uses, func(a, b ModelUse) int {
		return cmp.Or(compareUseKey(a, b), a.From.Compare(b.From), a.To.Compare(b.To))
	})
	joined := uses[:0]
	for _, next := range uses {
		if len(joined) > 0 {
			last := &joined[len(joined)-1]
			if compareUseKey(*last, next) == 0 && next.From.Sub(last.To) <= modelUseGap {
				last.Uses = count(*last, next)
				if next.To.After(last.To) {
					last.To = next.To
				}
				continue
			}
		}
		joined = append(joined, next)
	}
	// Time order keeps the place of older rows when a new one is added.
	slices.SortStableFunc(joined, func(a, b ModelUse) int { return cmp.Or(a.From.Compare(b.From), compareUseKey(a, b)) })
	return joined
}

// add records one response. A response that names no model is not evidence of
// one, so it is left out.
func (uses ModelUses) add(seat RosterKey, ref SessionRef, model string, subagent bool, at time.Time) {
	if model == "" {
		return
	}
	at = at.UTC()
	uses[seat.UseKey()] = append(uses[seat.UseKey()], ModelUse{
		Harness: ref.Harness, ConversationID: ref.ID, Model: model, Subagent: subagent, From: at, To: at, Uses: 1,
	})
}

func (uses ModelUses) joinResponses() {
	for seat, rows := range uses {
		uses[seat] = slices.Clip(joinUses(rows, func(a, b ModelUse) int { return a.Uses + b.Uses }))
	}
}

// Merge returns the uses of held and read together, without those that ended
// before floor. It changes neither, and to merge one read again changes
// nothing: two intervals that overlap hold the same responses.
func (uses ModelUses) Merge(read ModelUses, floor time.Time) ModelUses {
	var merged ModelUses
	for _, side := range []ModelUses{uses, read} {
		for seat, rows := range side {
			for _, row := range rows {
				if !row.To.Before(floor) {
					if merged == nil {
						merged = ModelUses{}
					}
					merged[seat] = append(merged[seat], row)
				}
			}
		}
	}
	for seat, rows := range merged {
		merged[seat] = joinUses(rows, func(a, b ModelUse) int {
			if b.From.After(a.To) {
				return a.Uses + b.Uses
			}
			return max(a.Uses, b.Uses)
		})
	}
	return merged
}

// ModelUses returns the uses of the mapped conversations that the usage
// history does not keep. Like ModelObservations it leaves out a conversation
// that the read did not cover completely.
func (r Report) ModelUses(mapping Mapping) ModelUses {
	uses := ModelUses{}
	r.eachCompleteSession(mapping, func(seat RosterKey, session Session) {
		if HistoryHasAllUses(session.Harness) {
			return
		}
		for _, event := range session.events {
			if !event.at.IsZero() {
				uses.add(seat, SessionRef{Harness: session.Harness, ID: session.ID}, event.model, event.nonNative, event.at)
			}
		}
	})
	uses.joinResponses()
	return uses
}

// HistoryModelUses returns the uses of the mapped conversations that the
// usage history keeps. It opens only the records of those conversations and
// of the transcripts they were forked from. An unreadable record gives an
// error beside the uses of the others.
func HistoryModelUses(store edge.HistoryPersistence, mapping Mapping) (ModelUses, error) {
	uses := ModelUses{}
	index, err := store.LoadIndex()
	if err != nil {
		return uses, err
	}
	var failed []error
	seen := map[uint64]bool{}
	done := map[string]bool{}
	// read reports whether it knows the responses of path. A fork copies the
	// responses of its parent, so the parent comes first and keeps them; the
	// fork of an unknown parent cannot tell which ones are its own.
	var read func(path string) bool
	read = func(path string) bool {
		if known, ok := done[path]; ok {
			return known
		}
		done[path] = false
		if parent := index.Files[path].Parent; parent != "" && !read(filepath.Clean(parent)) {
			return false
		}
		record, found, err := store.LoadRecord(path)
		if err != nil {
			failed = append(failed, err)
		}
		if err != nil || !found {
			return false
		}
		for _, row := range record.Rows {
			if row.At <= 0 || seen[row.Hash] {
				continue
			}
			seen[row.Hash] = true
			ref := historyRowSession(record, row)
			if seat, ok := mapping[ref]; ok {
				uses.add(seat, ref, resolveString(record.Strings, row.Refs[2]), row.Subagent, time.Unix(0, row.At))
			}
		}
		done[path] = true
		return true
	}
	for _, path := range slices.Sorted(maps.Keys(index.Files)) {
		file := index.Files[path]
		if _, ok := mapping[SessionRef{Harness: file.Harness, ID: file.Session}]; ok && HistoryHasAllUses(file.Harness) {
			read(path)
		}
	}
	uses.joinResponses()
	return uses, errors.Join(failed...)
}
