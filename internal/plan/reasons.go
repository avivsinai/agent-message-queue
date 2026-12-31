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
)

var reasonText = map[string]string{
	ReasonOrder:          "highest value for each expected hour",
	ReasonBuilder:        "the builder still has the context",
	ReasonHardRule:       "author, reviewer, or ownership rule",
	ReasonOwnerGate:      "one-way work waits for the owner's yes",
	ReasonBuildAdmission: "open builds reached the admission limit",
	ReasonAccountBudget:  "the account window cannot fund another active task",
	ReasonNothingReady:   "no ready item can use this worker",
}

func because(code string, numbers map[string]float64) Reason {
	return Reason{Code: code, Numbers: numbers, Text: reasonText[code]}
}

func constraintText(best Stage, hours float64, open int) string {
	if open == 0 {
		return "no open work"
	}
	return fmt.Sprintf("%s: %.1f expected hours; %d open", best, hours, open)
}
