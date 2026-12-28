package boardcontract

// The CLI and board use this structured result only when a decision answer
// was refused before any delivery. Every other subprocess failure remains
// an uncertain answer outcome.
const (
	OwnerDecisionClosedCode    = "owner_decision_closed"
	OwnerDecisionPrewriteStage = "before_delivery"
)
