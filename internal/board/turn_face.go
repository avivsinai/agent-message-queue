package board

import (
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

type turnKindFigures map[usage.AccountKind]float64

// turnFigures totals only turns whose account kind is known and billable.
// Mixed seat turns retain counts but cannot claim either kind's money.
func turnFigures(u *UsageView, owner bool, fallback usage.AccountKind) (figures turnKindFigures, partial bool, withheld bool) {
	figures = turnKindFigures{}
	for _, st := range u.SeatTurns {
		cost, unpriced := st.DoorbellCost, st.DoorbellUnpriced
		n := st.DoorbellTurns
		if owner {
			cost, unpriced, n = st.OwnerCost, st.OwnerUnpriced, st.OwnerTurns
		}
		if n == 0 && cost == nil {
			continue
		}
		kind, ok := turnMoney(u, st)
		if !ok {
			withheld = withheld || cost != nil || unpriced > 0
			if fallback != "" {
				kind, ok = fallback, true
			}
		}
		if ok && cost != nil {
			figures[kind] += *cost
		}
		partial = partial || st.Unmeasured > 0 || st.DoorbellUnpriced > 0 || st.OwnerUnpriced > 0 || unpriced > 0
	}
	return figures, partial, withheld
}

func turnFiguresText(figures turnKindFigures, partial, withheld bool) string {
	var lines []string
	for _, kind := range []usage.AccountKind{usage.KindSubscription, usage.KindMetered, usage.KindUnknown} {
		cost, ok := figures[kind]
		if !ok {
			continue
		}
		line := kindPhrase(kind) + " " + dollars(cost)
		if partial {
			line += " (lower bound)"
		}
		lines = append(lines, line)
	}
	if withheld {
		lines = append(lines, "mixed-kind cost withheld")
	}
	return strings.Join(lines, "; ")
}
