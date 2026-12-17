package machineagent

import (
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

// applyLearningAutoAllow runs only after the decision-question flow recorded
// its signed owner answer. File presence is verified separately from the
// classifier; the live classifier check remains an explicit owner operation.
func applyLearningAutoAllow(root *fsq.DeliveryRoot, questionID string) error {
	return applyLearningAutoAllowEnabled(root, questionID, permlearn.AutoAllowConsentEnabled())
}

func applyLearningAutoAllowEnabled(root *fsq.DeliveryRoot, questionID string, enabled bool) error {
	if !enabled {
		return nil
	}
	return claude.ApplyLearningAutoAllow(root, questionID)
}
