package board

import (
	"slices"
	"strings"
	"time"
)

// retainProcessGoneObservation dates each continuous process_gone report at
// its first board reading and returns the dates to keep, by exact seat, so
// one session's evidence never moves to another. Only a doctor reading of the
// seat with a known doorbell and no process_gone ends a report. A seat that
// doctor did not read or could not decide, that an incomplete read left out,
// or whose session directory session list skipped, keeps its date.
func retainProcessGoneObservation(since map[string]time.Time, next []RosterEntry, complete bool, skipped []string, observedAt time.Time) map[string]time.Time {
	kept := make(map[string]time.Time, len(since))
	for key, at := range since {
		if session, _, _ := strings.Cut(key, "/"); !complete || slices.Contains(skipped, session) {
			kept[key] = at
		}
	}
	for i := range next {
		seat := &next[i]
		key := seat.Session + "/" + seat.Handle
		switch {
		case seat.Doorbell != nil && seat.Doorbell.ProcessGone:
			at, ok := since[key]
			if !ok {
				at = observedAt
			}
			seat.ProcessGoneAt, kept[key] = at, at
		case seat.Doorbell != nil && seat.Doorbell.State != "unknown":
			delete(kept, key)
		default:
			if at, ok := since[key]; ok {
				kept[key] = at
			}
		}
	}
	return kept
}

// processGoneRebutted reports activity that proves a process started after the
// board first saw process_gone. A zero timestamp preserves legacy snapshots
// and direct roster entries, which have no first-observation bound.
func processGoneRebutted(a RosterAgent) bool {
	firstSeen := a.ProcessGoneAt
	if firstSeen.IsZero() {
		return false
	}
	if a.LastSentAt.After(firstSeen) || a.LastReadAt.After(firstSeen) {
		return true
	}
	for _, row := range a.Usage {
		if row.AsOf.After(firstSeen) {
			return true
		}
	}
	return false
}
