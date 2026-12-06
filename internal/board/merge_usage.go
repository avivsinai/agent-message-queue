package board

import (
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// mergePublishedUsage selects one side of each account's spend rows: a
// manual sync publishes a partial figure beside a watch's complete stored
// view. When next is partial for an account, prev is complete (not partial
// itself), and prev was confirmed within LimitsStaleAfter, that account
// keeps prev's spend rows so a budget-limited manual pass does not lose
// coverage the watch proved. After the freshness bound, or when prev is
// also partial, next's reading is the one that stands.
//
// This is a selection, not a merge of numbers: one side's (Other, Workers,
// Models) rows per account — Fleet and FleetModels are recomputed from
// the selected accounts so no sum can overstate either side. Limits come
// from next wherever a side wins: the fact store keeps the newest reading
// per account. The comment on each View belongs to the side that supplied
// its rows; WindowFrom / WindowTo travel with those rows unchanged.
//
// confirmedAt is the time the watch last confirmed the stored prev (or
// prev's publication time if no stamp is current); the caller supplies it.
// It is not prev.Usage.Fleet's WindowTo: a quiet watch publishes no new
// generation so its own WindowTo ages out while the watch is still alive
// and confirming the same generation at every pass.
//
// SeatTurns and TurnCoverage come from next wherever an account's spend is
// kept from prev; the watch's own next pass publishes a complete view
// in their place. The fast path keeps next unchanged when no account is
// selected from prev; no caller has to prove the recomputation is exact
// in that case.
func mergePublishedUsage(prev, next *UsageView, confirmedAt, now time.Time) *UsageView {
	if next == nil {
		// A pass that turns usage off publishes no view; never resurrect
		// the stored one.
		return nil
	}
	if prev == nil {
		return next
	}
	fresh := !now.Before(confirmedAt) && now.Sub(confirmedAt) <= LimitsStaleAfter
	byKey := make(map[string]AccountUsage, len(prev.Accounts)+len(next.Accounts))
	for _, pa := range prev.Accounts {
		byKey[pa.Key] = pa
	}
	var kept int
	if fresh {
		for _, na := range next.Accounts {
			if pa, ok := byKey[na.Key]; ok && na.Partial && !pa.Partial {
				kept++
			}
		}
	}
	if kept == 0 {
		return next
	}
	out := &UsageView{PricesAsOf: next.PricesAsOf, TurnCoverage: next.TurnCoverage, SeatTurns: next.SeatTurns}
	for _, na := range next.Accounts {
		chosen := na
		if pa, ok := byKey[na.Key]; ok {
			if fresh && na.Partial && !pa.Partial {
				chosen = keepPrevSpentSide(na, pa)
			}
		}
		out.Accounts = append(out.Accounts, chosen)
	}
	// Accounts the merged view's next side does not carry belong to no
	// account this pass: they are not rolled forward from prev.
	out.Fleet = fleetFromSelected(out.Accounts, next.Fleet)
	out.FleetModels = fleetModelsFromSelected(out.Accounts)
	return out
}

// keepPrevSpentSide carries prev's (Other, Workers, Models, OtherSessions,
// Listed*, Unlisted) over next's account metadata, keeps next's Limits
// (the newest per-account fact reading), and keeps prev's account-level
// Partial=false because the watch's complete view is the truth. Detail
// describes the residual read coverage, so it must belong to the
// selected side too — carrying next's budget-limited diagnosis onto
// the watch's complete figure would print "partial: 0 of 10 files" beside a
// view the watch proved whole.
func keepPrevSpentSide(next, prev AccountUsage) AccountUsage {
	next.Other, next.Workers, next.Models = prev.Other, prev.Workers, prev.Models
	next.OtherSessions = prev.OtherSessions
	next.ListedIDs, next.Listed, next.Unlisted = prev.ListedIDs, prev.Listed, prev.Unlisted
	next.Partial = false
	next.Detail = prev.Detail
	return next
}

// fleetFromSelected sums each account's Other and Workers rows per
// window. nextFleet supplies the construction-time window labels and
// time bounds (the [from,to] the snapshot read); sumUsage widens them
// when accounts disagree. Partial ORs across accounts (and stands when
// any account has an uncounted unknown-version session, matching
// WithUsage's fleet stamp); Unknown ORs the per-account unknown reason.
func fleetFromSelected(accounts []AccountUsage, nextFleet []Usage) []Usage {
	out := append([]Usage(nil), nextFleet...)
	for i := range out {
		// Keep Window/Label/from/to construction labels; zero what the
		// selection recomputes.
		label := out[i].Label
		if label == "" {
			switch out[i].Window {
			case "5h":
				label = "last 5 h"
			case "7d":
				label = "last 7 d"
			}
		}
		out[i] = Usage{Window: out[i].Window, WindowFrom: out[i].WindowFrom, WindowTo: out[i].WindowTo, Label: label}
	}
	for _, a := range accounts {
		for _, w := range a.Workers {
			out = sumUsage(out, w.Usage)
		}
		out = sumUsage(out, a.Other)
		for i := range out {
			out[i].Partial = out[i].Partial || a.Partial || a.Unknown != ""
			out[i].Unknown = orUnknown(out[i].Unknown, a.Unknown)
		}
	}
	// A fleet total is no single seat's pace, so it carries no Last seat
	// stamp. Construction's fleet Window bucket uses usage.UsageByWindow
	// without a session's last row, so LastAt and LastContextTokens are
	// zero there; sumUsage would otherwise copy one account's last-stamp
	// up to the fleet. Zero it back.
	for i := range out {
		out[i].LastContextTokens, out[i].LastAt = 0, time.Time{}
	}
	return out
}

func orUnknown(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" || a == b {
		return a
	}
	return a + ", " + b
}

// sessionsUnknown is the OR of every session's Unknown reason, matching
// usage.UsageByWindow's UnknownAggregation.
func sessionsUnknown(sessions []usage.Session) string {
	var u string
	for _, s := range sessions {
		u = orUnknown(u, s.Unknown)
	}
	return u
}

// fleetModelsFromSelected rebuilds FleetModels from each account's Models
// list. ModelUsage entries with identical (model, harness) are summed.
func fleetModelsFromSelected(accounts []AccountUsage) []ModelUsage {
	type key struct{ model, harness string }
	var order []key
	byKey := map[key][]Usage{}
	for _, a := range accounts {
		for _, mu := range a.Models {
			k := key{model: mu.Model, harness: mu.Harness}
			if _, seen := byKey[k]; !seen {
				order = append(order, k)
			}
			// sumUsage carries per-bucket Partial and Unknown from the
			// account model rows, which construction already stamped
			// from the sessions that named that model. Account-level
			// Unknown/Partial would pollute a known model with a
			// different uncounted session's state.
			byKey[k] = sumUsage(byKey[k], mu.Usage)
		}
	}
	out := make([]ModelUsage, 0, len(byKey))
	for _, k := range order {
		out = append(out, ModelUsage{Model: k.model, Harness: k.harness, Usage: byKey[k]})
	}
	return out
}
