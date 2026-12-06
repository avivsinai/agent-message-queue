package board

import "time"

// mergePublishedUsage picks the published spend side. A view's spend is
// one value; the store never mixes numbers across two reads and never
// recomputes Fleet from the account rows. When next reads back less
// completely than the stored complete view (one or more shared-account
// keys regress to partial while no shared key improves), the store keeps
// prev's spend beside next's limits for LimitsStaleAfter from prev's
// last confirmation. The caller supplies confirmedAt, the watch's last
// observed stamp of prev.
//
// Whole-view selection is deliberate. The fleet's window is the trailing
// window per session; account rows move a window to the reset a limit
// names, so per-account recomputation would sum a different window than
// the fleet shows. SeatTurns must come from the same read as the spend.
// And a hold that re-confirmed each quiet pass would never expire:
// HeldSince is carried through each subsequent hold so the figure ages
// out on wall clock.
func mergePublishedUsage(prev, next *UsageView, confirmedAt, now time.Time) *UsageView {
	if next == nil {
		return nil
	}
	if prev == nil {
		return next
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
