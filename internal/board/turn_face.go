package board

import (
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

type turnAmount struct {
	dollars         float64
	priced, partial bool
}

// turnValues selects one money pair and its matching unpriced count.
// Metered figures remain native. Estimate/public figures use only the pair
// added for list-price comparisons; neither side determines the other's
// completeness or its denominator.
func turnValues(st SeatTurns, kind usage.AccountKind) (doorbell, owner, median *float64, unpriced int64) {
	if kind == usage.KindMetered {
		return st.DoorbellCost, st.OwnerCost, st.DoorbellMedian,
			st.DoorbellUnpriced + st.OwnerUnpriced
	}
	return st.DoorbellListPriceCost, st.OwnerListPriceCost, st.DoorbellListPriceMedian,
		st.listPriceUnpriced()
}

func turnFigures(u *UsageView) (map[usage.AccountKind]turnAmount, bool) {
	figures := make(map[usage.AccountKind]turnAmount)
	withheld := false
	for _, st := range u.SeatTurns {
		kind, ok := turnMoney(u, st)
		if !ok {
			withheld = withheld || st.DoorbellCost != nil || st.DoorbellUnpriced > 0
			continue
		}
		if kind == "" {
			kind = usage.KindUnknown
		}
		amount := figures[kind]
		doorbell, _, _, unpriced := turnValues(st, kind)
		if doorbell != nil {
			amount.dollars += *doorbell
			amount.priced = true
		}
		amount.partial = amount.partial || st.Unmeasured > 0 || st.TruncatedPrompts > 0 || unpriced > 0 || st.DoorbellTurns > 0 && doorbell == nil
		figures[kind] = amount
	}
	return figures, withheld
}

func turnFiguresText(figures map[usage.AccountKind]turnAmount, withheld bool) string {
	var lines []string
	for _, kind := range []usage.AccountKind{usage.KindSubscription, usage.KindMetered, usage.KindUnknown} {
		amount, ok := figures[kind]
		if !ok || !amount.priced {
			continue
		}
		line := kindPhrase(kind) + " " + dollars(amount.dollars)
		if amount.partial {
			line += " (lower bound)"
		}
		lines = append(lines, line)
	}
	if withheld {
		lines = append(lines, "mixed-kind cost withheld")
	}
	return strings.Join(lines, "; ")
}
