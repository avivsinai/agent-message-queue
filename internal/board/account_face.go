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
		return textCostRowForKind(r.kind, w, false)
	}
}

func setKindShares(rows []pageCostRow, usageRows []Usage, kinds []usage.AccountKind) {
	usageRows = append([]Usage(nil), usageRows...)
	for i := range usageRows {
		if i < len(kinds) && usesListPrice(kinds[i]) {
			usageRows[i] = listPriceUsage(usageRows[i])
		}
	}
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

// quotaItem is one current window or allowance in both Cost faces.
type quotaItem struct {
	Account, Harness, Subject, Reset string
	Credits                          bool
	Remaining                        *quotaRemaining
}

type quotaRemaining float64

func remainingQuota(l *usage.Limit) *quotaRemaining {
	used, ok := nearCapUsedPercent(l)
	if !ok {
		return nil
	}
	left := quotaRemaining(nearCapLeftPercent(l, used))
	return &left
}

func (r quotaRemaining) Label() string { return percent(float64(r)) + " left" }

// Value bounds the meter to its scale while Label retains the reported figure.
func (r quotaRemaining) Value() float64 { return min(100, max(0, float64(r))) }

func (r quotaRemaining) State() string {
	switch {
	case r <= 10:
		return "Critical"
	case r <= 25:
		return "Low"
	default:
		return ""
	}
}

func (q quotaItem) Figure() string {
	if q.Remaining != nil {
		return q.Remaining.Label()
	}
	if q.Credits {
		return q.Subject
	}
	return "Remaining unknown"
}

func (q quotaItem) Caption() string {
	name := q.Harness
	if name == "Claude Code" {
		name = "Claude"
	}
	if q.Credits && q.Remaining == nil {
		return name
	}
	subject := strings.TrimSuffix(q.Subject, " quota")
	// A bucket can already start with the harness name, as in "claude weekly".
	first := subject
	if end := strings.IndexAny(subject, " -_/"); end >= 0 {
		first = subject[:end]
	}
	if strings.EqualFold(first, name) {
		return name + subject[len(first):]
	}
	return strings.TrimSpace(name + " " + subject)
}

func (q quotaItem) sentence() string {
	text := q.Account + " · " + q.Subject
	if q.Remaining != nil {
		text += " · " + q.Remaining.Label()
	}
	if q.Reset != "" {
		text += ", resets " + q.Reset
	}
	return text
}

func (q quotaItem) sortPercent() float64 {
	if q.Remaining == nil {
		return 101
	}
	return float64(*q.Remaining)
}

func quotaHeadline(accounts []AccountUsage, now time.Time) string {
	var parts []string
	for _, item := range quotaItems(accounts, now) {
		parts = append(parts, item.sentence())
	}
	return strings.Join(parts, " · ")
}

// Quotas use the latest reading of each window. A subscription with no
// current windows falls back to its cap and credit allowances.
func quotaItems(accounts []AccountUsage, now time.Time) []quotaItem {
	var all []quotaItem
	for _, a := range orderedAccounts(accounts) {
		if !activeAccount(a) || a.Kind != usage.KindSubscription {
			continue
		}
		var windows, allowances []quotaItem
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
			item := quotaItem{
				Account: accountDisplayName(a), Harness: harnessLabel(a.Harness),
				Subject: strings.TrimSpace(l.Bucket + " " + subject), Credits: l.Kind == "credits",
				Remaining: remainingQuota(&l),
			}
			if l.ResetsAt != nil {
				item.Reset = resetTime(*l.ResetsAt, now)
			}
			if l.Kind == "window" {
				windows = append(windows, item)
			} else {
				allowances = append(allowances, item)
			}
		}
		if len(windows) > 0 {
			all = append(all, windows...)
		} else {
			all = append(all, allowances...)
		}
	}
	sort.Slice(all, func(i, j int) bool {
		left, right := all[i].sortPercent(), all[j].sortPercent()
		if left == right {
			return all[i].sentence() < all[j].sentence()
		}
		return left < right
	})
	return all
}

func writeTypedBreakdown(b *strings.Builder, u *UsageView) {
	window := longestWindow(u)
	var seats strings.Builder
	var cacheWrites strings.Builder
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
				fmt.Fprintf(&seats, "    %s %s: %s\n", label, wk.Handle, textCostRowForKind(a.Kind, w, true))
			}
			if split := cacheWriteSplitText(w, a.Kind); split != "" {
				fmt.Fprintf(&cacheWrites, "    %s %s: %s\n", label, wk.Handle, clean(split))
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
	if cacheWrites.Len() > 0 {
		fmt.Fprintf(b, "  cache writes by seat (%s, account-local facts):\n", windowName(window))
		b.WriteString(cacheWrites.String())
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
