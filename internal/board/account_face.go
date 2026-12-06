package board

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func kindPhrase(kind usage.AccountKind) string {
	switch kind {
	case usage.KindSubscription:
		return "subscription estimate · not billed"
	case usage.KindMetered:
		return "metered"
	case usage.KindInternal:
		return "internal tokens"
	default:
		return "unknown kind"
	}
}

type trailingModelRow struct {
	ModelUsage
	kind usage.AccountKind
}

func trailingModels(u *UsageView) []trailingModelRow {
	var rows []trailingModelRow
	for _, group := range u.FleetByKind {
		for _, model := range group.Models {
			rows = append(rows, trailingModelRow{model, group.Kind})
		}
	}
	if len(rows) != 0 {
		return rows
	}

	// Earlier publications kept only the fleet-wide trailing model totals.
	// A single billing kind makes that total unambiguous.
	var kind usage.AccountKind
	if len(u.FleetByKind) == 1 {
		kind = u.FleetByKind[0].Kind
	}
	for _, model := range u.FleetModels {
		rows = append(rows, trailingModelRow{model, kind})
	}
	return rows
}

func (r trailingModelRow) figure(w Usage) string {
	switch r.kind {
	case usage.KindInternal:
		return tokenFigure([]Usage{w})
	case "":
		return "cost by kind unavailable"
	default:
		return costFigure(w) + costOrMore(w)
	}
}

func setKindShares(rows []pageCostRow, usageRows []Usage, kinds []usage.AccountKind) {
	totals := map[usage.AccountKind]float64{}
	for i := range rows {
		if i >= len(usageRows) || kinds[i] == "" || kinds[i] == usage.KindInternal || usageRows[i].CostUSD == nil {
			continue
		}
		totals[kinds[i]] += *usageRows[i].CostUSD
	}
	for i := range rows {
		if i >= len(usageRows) || kinds[i] == "" || kinds[i] == usage.KindInternal || usageRows[i].CostUSD == nil || totals[kinds[i]] == 0 {
			continue
		}
		rows[i].Share = shareWords(*usageRows[i].CostUSD / totals[kinds[i]] * 100)
	}
}

func seatKinds(u *UsageView, st SeatTurns) []usage.AccountKind {
	seen := map[usage.AccountKind]bool{}
	var kinds []usage.AccountKind
	for _, a := range u.Accounts {
		for _, wk := range a.Workers {
			if wk.Session == st.Session && wk.Handle == st.Handle && !seen[a.Kind] {
				seen[a.Kind] = true
				kinds = append(kinds, a.Kind)
			}
		}
	}
	return kinds
}

// turnMoney returns the one billing mode the seat turns can support. Split
// turns have counts, but cannot support a single price or a median.
func turnMoney(u *UsageView, st SeatTurns) (usage.AccountKind, bool) {
	if !hasTypedAccount(u) {
		return usage.KindUnknown, true
	}
	kinds := seatKinds(u, st)
	if len(kinds) != 1 || kinds[0] == usage.KindInternal {
		return "", false
	}
	accountKinds := 0
	for _, a := range u.Accounts {
		for _, wk := range a.Workers {
			if wk.Session == st.Session && wk.Handle == st.Handle {
				accountKinds++
				break
			}
		}
	}
	return kinds[0], accountKinds == 1
}

func workerTokens(st SeatTurns, accounts []AccountUsage) string {
	for _, a := range accounts {
		for _, wk := range a.Workers {
			if wk.Session == st.Session && wk.Handle == st.Handle {
				return tokenFigure(wk.Usage)
			}
		}
	}
	return "internal tokens"
}

func activeAccount(a AccountUsage) bool { return a.Active || len(a.ActiveHomes) > 0 }

// quotaHeadline lists current subscription windows, or the allowances
// reported for an account without windows. A balance alone has no denominator.
func quotaHeadline(accounts []AccountUsage, now time.Time) string {
	type figure struct {
		left float64
		text string
	}
	var all []figure
	for _, a := range orderedAccounts(accounts) {
		if !activeAccount(a) || a.Kind != usage.KindSubscription {
			continue
		}
		var windows, allowances []figure
		type limitKey struct{ kind, bucket, name string }
		newest := map[limitKey]usage.Limit{}
		for _, l := range a.Limits {
			key := limitKey{l.Kind, l.Bucket, l.Name}
			if prev, ok := newest[key]; !ok || l.AsOf.After(prev.AsOf) {
				newest[key] = l
			}
		}
		for _, l := range newest {
			if !capFresh(&l, now) {
				continue
			}
			f := figure{left: 101}
			var remaining string
			if used, ok := nearCapUsedPercent(&l); ok {
				f.left = nearCapLeftPercent(&l, used)
				remaining = " · " + percent(f.left) + " left"
			}
			var subject string
			switch l.Kind {
			case "window":
				subject = windowLimitName(l) + " quota"
			case "cap":
				subject = "spend cap"
			case "credits":
				subject = strings.TrimSuffix(credits(l.Balance), ".0") + " credits"
				if l.Unlimited {
					subject = "unlimited credits"
				}
			default:
				continue
			}
			var reset string
			if l.ResetsAt != nil {
				reset = ", resets " + resetTime(*l.ResetsAt, now)
			}
			f.text = accountDisplayName(a) + " · " + strings.TrimSpace(l.Bucket+" "+subject) + remaining + reset
			if l.Kind == "window" {
				windows = append(windows, f)
			} else {
				allowances = append(allowances, f)
			}
		}
		if len(windows) > 0 {
			all = append(all, windows...)
		} else {
			all = append(all, allowances...)
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].left == all[j].left {
			return all[i].text < all[j].text
		}
		return all[i].left < all[j].left
	})
	var parts []string
	for _, f := range all {
		parts = append(parts, f.text)
	}
	return strings.Join(parts, " · ")
}

func writeTypedBreakdown(b *strings.Builder, u *UsageView) {
	window := longestWindow(u)
	var seats strings.Builder
	for _, a := range orderedAccounts(u.Accounts) {
		label := accountProvider(a) + " [" + a.Key + "]"
		for _, wk := range a.Workers {
			w, ok := windowOf(wk.Usage, window)
			if !ok {
				continue
			}
			if a.Kind == usage.KindInternal {
				fmt.Fprintf(&seats, "    %s %s: %s\n", label, wk.Handle, tokenFigure([]Usage{w}))
			} else {
				fmt.Fprintf(&seats, "    %s %s: %s · %s%s\n", label, wk.Handle, kindPhrase(a.Kind), costFigure(w), costOrMore(w))
			}
		}
		if a.Kind == usage.KindInternal && a.OtherSessions > 0 {
			fmt.Fprintf(&seats, "    %s other sessions: %s\n", label, tokenFigure(a.Other))
		}
	}
	if seats.Len() > 0 {
		fmt.Fprintf(b, "  by seat (%s, account-local facts):\n", windowName(window))
		b.WriteString(seats.String())
	}
	models := trailingModels(u)
	if len(models) > 0 {
		fmt.Fprintf(b, "  by trailing model (%s):\n", windowName(window))
		for _, m := range models {
			w, ok := windowOf(m.Usage, window)
			if !ok {
				continue
			}
			fmt.Fprintf(b, "    %s (%s, %s): %s\n", clean(modelName(m.Model)), harnessLabel(m.Harness), kindPhrase(m.kind), m.figure(w))
		}
		if splitsUsageKinds(u) {
			b.WriteString("    Shares are omitted across unlike billing kinds.\n")
		}
	}
}
