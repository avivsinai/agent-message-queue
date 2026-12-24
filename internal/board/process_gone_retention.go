package board

import "time"

// retainProcessGoneObservation dates each continuous process_gone report at
// its first board reading. Exact seat identity prevents one session's evidence
// from moving to another. A cleared report starts a new observation next time.
func retainProcessGoneObservation(previous, next []RosterEntry, observedAt time.Time) {
	old := make(map[string]RosterEntry, len(previous))
	for _, seat := range previous {
		old[seat.Session+"\x00"+seat.Handle] = seat
	}
	for i := range next {
		seat := &next[i]
		if seat.Doorbell == nil || !seat.Doorbell.ProcessGone {
			seat.ProcessGoneAt = time.Time{}
			continue
		}
		prior, ok := old[seat.Session+"\x00"+seat.Handle]
		if ok && prior.Doorbell != nil && prior.Doorbell.ProcessGone && !prior.ProcessGoneAt.IsZero() {
			seat.ProcessGoneAt = prior.ProcessGoneAt
			continue
		}
		seat.ProcessGoneAt = observedAt
	}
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
