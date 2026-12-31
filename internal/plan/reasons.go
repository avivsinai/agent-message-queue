package plan

import "fmt"

const (
	ReasonOrder          = "order"
	ReasonBuilder        = "builder_has_context"
	ReasonHardRule       = "hard_rule"
	ReasonOwnerGate      = "owner_gate"
	ReasonBuildAdmission = "build_admission"
	ReasonAccountBudget  = "account_budget"
	ReasonNothingReady   = "nothing_ready"
	ReasonNoFreeWorker   = "no_free_worker"
	ReasonOtherSeatFirst = "other_seat_first"
	ReasonStage          = "stage"
)

var reasonText = map[string]string{
	ReasonOrder:          "highest value for each expected hour",
	ReasonBuilder:        "the builder still has the context",
	ReasonHardRule:       "author, reviewer, or ownership rule",
	ReasonOwnerGate:      "one-way work waits for the owner's yes",
	ReasonBuildAdmission: "open builds reached the admission limit",
	ReasonAccountBudget:  "the account window cannot fund another active task",
	ReasonNothingReady:   "no ready item can use this worker",
	ReasonNoFreeWorker:   "no free worker",
	ReasonOtherSeatFirst: "allowed, but another free seat comes first",
	ReasonStage:          "no seat can take it now",
}

func because(code string, numbers map[string]float64) Reason {
	return Reason{Code: code, Numbers: numbers, Text: reasonText[code]}
}

func constraintText(best Stage, hours float64, open, free int) string {
	if open == 0 {
		return "no open work"
	}
	text := fmt.Sprintf("%s. %d open", best.Word(), open)
	if best == Building || best == Review || best == Rework {
		text += ", " + takers(free)
	}
	return fmt.Sprintf("%s; %.1f expected hours", text, hours)
}
