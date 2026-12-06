package board

import (
	"fmt"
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
func modelKind(mu ModelUsage, accounts []AccountUsage) usage.AccountKind {
	kind := usage.KindUnknown
	for _, a := range accounts {
		for _, m := range a.Models {
			if m.Harness == mu.Harness && m.Model == mu.Model && kind != usage.KindUnknown && kind != a.Kind {
				return usage.KindUnknown
			}
			kind = a.Kind
		}
	}
	return kind
}

func modelIsInternal(mu ModelUsage, accounts []AccountUsage) bool {
	return modelKind(mu, accounts) == usage.KindInternal
}

func trailingModels(u *UsageView) []ModelUsage { return u.FleetModels }

func setKindShares(rows []pageCostRow, usageRows []Usage, kinds []usage.AccountKind) {
	totals := map[usage.AccountKind]float64{}
	for i := range rows {
		if i >= len(usageRows) || kinds[i] == usage.KindInternal || usageRows[i].CostUSD == nil {
			continue
		}
		totals[kinds[i]] += *usageRows[i].CostUSD
	}
	for i := range rows {
		if i >= len(usageRows) || kinds[i] == usage.KindInternal || usageRows[i].CostUSD == nil || totals[kinds[i]] == 0 {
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

// quotaHeadline selects the tightest current active subscription's window,
// then its reported cap/credit allowance. Prediction never selects a window.
func quotaHeadline(accounts []AccountUsage, now time.Time) string {
	best, allowance := 101.0, ""
	for _, a := range accounts {
		if !activeAccount(a) || a.Kind != usage.KindSubscription {
			continue
		}
		left, words := 101.0, ""
		for i := range a.Limits {
			l := &a.Limits[i]
			if !capFresh(l, now) {
				continue
			}
			used, ok := nearCapUsedPercent(l)
			if !ok || l.Kind != "window" {
				continue
			}
			if leftNow := nearCapLeftPercent(l, used); leftNow < left {
				left, words = leftNow, windowLimitName(*l)+" quota "+percent(leftNow)+" left"
			}
		}
		if words != "" {
			if left < best {
				best, allowance = left, words
			}
			continue
		}
		var caps []string
		for i := range a.Limits {
			l := &a.Limits[i]
			if !capFresh(l, now) {
				continue
			}
			switch l.Kind {
			case "cap":
				if p, ok := nearCapUsedPercent(l); ok {
					caps = append(caps, percent(nearCapLeftPercent(l, p))+" left")
				}
			case "credits":
				caps = append(caps, credits(l.Balance)+" credits")
			}
		}
		if len(caps) > 0 && allowance == "" {
			allowance = "allowance " + strings.Join(caps, " · ")
		}
	}
	return allowance
}

func writeTypedBreakdown(b *strings.Builder, u *UsageView) {
	window := longestWindow(u)
	fmt.Fprintf(b, "  by seat (%s, account-local facts):\n", windowName(window))
	for _, a := range orderedAccounts(u.Accounts) {
		label := accountProvider(a) + " [" + a.Key + "]"
		for _, wk := range a.Workers {
			w, ok := windowOf(wk.Usage, window)
			if !ok {
				continue
			}
			if a.Kind == usage.KindInternal {
				fmt.Fprintf(b, "    %s %s: %s\n", label, wk.Handle, tokenFigure([]Usage{w}))
			} else {
				fmt.Fprintf(b, "    %s %s: %s · %s%s\n", label, wk.Handle, kindPhrase(a.Kind), costFigure(w), costOrMore(w))
			}
		}
		if a.Kind == usage.KindInternal && a.OtherSessions > 0 {
			fmt.Fprintf(b, "    %s other sessions: %s\n", label, tokenFigure(a.Other))
		}
	}
	models := trailingModels(u)
	if len(models) > 0 {
		fmt.Fprintf(b, "  by trailing model (%s):\n", windowName(window))
		for _, m := range models {
			w, ok := windowOf(m.Usage, window)
			if !ok {
				continue
			}
			if modelIsInternal(m, u.Accounts) {
				fmt.Fprintf(b, "    %s (%s, %s): %s\n", modelName(m.Model), harnessLabel(m.Harness), kindPhrase(modelKind(m, u.Accounts)), tokenFigure([]Usage{w}))
			} else {
				fmt.Fprintf(b, "    %s (%s, %s): %s%s\n", modelName(m.Model), harnessLabel(m.Harness), kindPhrase(modelKind(m, u.Accounts)), costFigure(w), costOrMore(w))
			}
		}
		if splitsUsageKinds(u) {
			b.WriteString("    Shares are omitted across unlike billing kinds.\n")
		}
	}
}
