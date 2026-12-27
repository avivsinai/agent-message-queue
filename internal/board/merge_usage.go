package board

import "time"

// mergePublishedUsage picks the published spend side. A view's spend is
// one value; the store never mixes numbers across two reads and never
// recomputes Fleet from the account rows. When next reads back less
// completely than the stored complete view (one or more shared-account
// keys regress to partial while no shared key improves), the store keeps
// prev's spend beside next's limits for LimitsStaleAfter from HeldSince.
// The hold's clock is HeldSince and it does not move across quiet passes;
// the quiet path in commitStateFrom ends once the hold expires.
// A newer read that another process published stays in the same way, unless
// it is the less complete one.
func mergePublishedUsage(prev, next *UsageView, confirmedAt, now time.Time) *UsageView {
	if next == nil {
		return nil
	}
	if prev == nil {
		return next
	}
	if supersedes(prev, next, now) {
		out := *prev
		out.ModelStops = next.ModelStops
		if out.HeldSince.IsZero() && (!next.HeldSince.IsZero() || now.Sub(prev.ReadAt()) > LimitsStaleAfter) {
			out.HeldSince = prev.ReadAt()
		}
		return &out
	}
	if !lessComplete(next, prev) {
		return next
	}
	since := prev.HeldSince
	if since.IsZero() {
		since = confirmedAt
	}
	if now.Sub(since) > LimitsStaleAfter {
		return next
	}
	out := *prev
	// A spend hold never carries an old transcript stop onto a new turn.
	out.ModelStops = next.ModelStops
	out.HeldSince = since
	// Limits and the account identity carriers travel with next wherever
	// the keys match; nothing else changes hands.
	byKey := make(map[string]AccountUsage, len(next.Accounts))
	for _, na := range next.Accounts {
		byKey[na.Key] = na
	}
	out.Accounts = append([]AccountUsage(nil), prev.Accounts...)
	for i := range out.Accounts {
		pa := &out.Accounts[i]
		if na, ok := byKey[pa.Key]; ok {
			pa.Limits = na.Limits
			pa.Kind = na.Kind
			pa.KindSource = na.KindSource
			pa.Plan = na.Plan
			pa.RemoteKey = na.RemoteKey
			pa.Provider = na.Provider
			pa.Label = na.Label
			pa.Active = na.Active
			pa.ActiveHomes = na.ActiveHomes
			pa.Unattributed = na.Unattributed
		}
	}
	return &out
}

// supersedes reports that prev has figures and next has only older ones or
// none: a one-shot sync published beside a watch that still holds the read
// of its last child. A prev that is less complete than next does not
// supersede it. A prev far in the future is a corrected clock.
func supersedes(prev, next *UsageView, now time.Time) bool {
	at := prev.ReadAt()
	if at.IsZero() || at.Sub(now) > LimitsStaleAfter {
		return false
	}
	return next.NotReadWhy != "" || !next.ReadAt().IsZero() && next.ReadAt().Before(at) && !lessComplete(prev, next)
}

// lessComplete compares next's and prev's accounts by key. It reports
// true only when at least one shared key regresses (next.Partial &&
// !prev.Partial) and no shared key improves (prev.Partial && !next.Partial).
// A key present in next but absent from prev is better in next; a key
// present only in prev is neutral.
func lessComplete(next, prev *UsageView) bool {
	byKey := make(map[string]bool, len(prev.Accounts))
	for _, pa := range prev.Accounts {
		byKey[pa.Key] = pa.Partial
	}
	regressedAny := false
	for _, na := range next.Accounts {
		prevPartial, present := byKey[na.Key]
		if !present {
			return false
		}
		if prevPartial && !na.Partial {
			return false
		}
		if !prevPartial && na.Partial {
			regressedAny = true
		}
	}
	return regressedAny
}
