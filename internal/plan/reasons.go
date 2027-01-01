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
	ReasonReleaseDue     = "release_due"
	ReasonStalled        = "stalled"
)

var reasonText = map[string]string{
	ReasonOrder:          "first by priority and the time it still needs",
	ReasonBuilder:        "this seat built it and still knows it",
	ReasonOwnerGate:      "it cannot be undone, so the owner must agree first",
	ReasonBuildAdmission: "it has as many open builds as the plan allows",
	ReasonAccountBudget:  "its account has too little usage left for one more task",
	ReasonNothingReady:   "there is no work for it now",
	ReasonNoFreeWorker:   "all its workers are busy",
	ReasonOtherSeatFirst: "it may take it, but another free seat comes first",
	ReasonStage:          "no seat can take it now",
}

func because(code string, numbers map[string]float64) Reason {
	return Reason{Code: code, Numbers: numbers, Text: reasonText[code]}
}

func constraintTextReady(best Stage, hours float64, ready, blocked, backlog, free int) string {
	if ready+blocked+backlog == 0 {
		return "no open work"
	}
	text := fmt.Sprintf("%s. %d ready, %d blocked, %d backlog, %s", best.Word(), ready, blocked, backlog, takers(free))
	return fmt.Sprintf("%s; about %.1f h of work left", text, hours)
}

func constraintText(best Stage, hours float64, open, free int) string {
	if open == 0 {
		return "no open work"
	}
	text := fmt.Sprintf("%s. %d open", best.Word(), open)
	if best == Building || best == Review || best == Rework {
		text += ", " + takers(free)
	}
	return fmt.Sprintf("%s; about %.1f h of work left", text, hours)
}
