package board

import (
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

type turnAmount struct {
	dollars         float64
	priced, partial bool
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
		if st.DoorbellCost != nil {
			amount.dollars += *st.DoorbellCost
			amount.priced = true
		}
		amount.partial = amount.partial || st.Unmeasured > 0 || st.DoorbellUnpriced > 0 || st.OwnerUnpriced > 0 || st.DoorbellTurns > 0 && st.DoorbellCost == nil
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
