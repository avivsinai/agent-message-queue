package cli

// wakeHealthDecision describes a response from the notification loop, separate
// from the operating system's proof that the lock's process still exists.
type wakeHealthDecision struct {
	Status        string `json:"status"`
	Detail        string `json:"detail"`
	InputReadFact string `json:"input_read_fact,omitempty"`
}

type wakeHealthRequest struct {
	reply chan wakeHealthDecision
}

func linuxWakeHealthDecision() wakeHealthDecision {
	return wakeHealthDecision{Status: wakeHealthUnknown, Detail: "wake health protocol is unsupported on Linux", InputReadFact: "unavailable"}
}

const (
	wakeHealthSchema       = 1
	wakeHealthHealthy      = "healthy"
	wakeHealthDegraded     = "degraded"
	wakeHealthUnknown      = "unknown"
	wakeHealthUnresponsive = "unresponsive"
)
