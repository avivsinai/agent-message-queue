package machineagent

import (
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

// applyLearningAutoAllow runs only after the decision-question flow recorded
// its signed owner answer. File presence is verified separately from the
// classifier; the live classifier check remains an explicit owner operation.
func applyLearningAutoAllow(root *fsq.DeliveryRoot, questionID string) error {
	return claude.ApplyLearningAutoAllow(root, questionID)
}
