package machineagent

import (
	"fmt"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

// applyLearningAutoAllow runs only after the decision-question flow recorded
// its signed owner answer. File presence is verified separately from the
// classifier; the live classifier check remains an explicit owner operation.
func applyLearningAutoAllow(root *fsq.DeliveryRoot, questionID string) error {
	application, err := permlearn.AutoAllowForQuestion(root, questionID)
	if err != nil || application.Rule == "" || application.Verified || application.Forgotten {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	path, err := claude.AutoModeSettingsPath(home)
	if err != nil {
		return err
	}
	if _, err := claude.EnsureAutoAllow(path, application.Rule, func(added bool) error {
		return permlearn.BeginAutoAllow(root, application.Key, application.Rule, added)
	}); err != nil {
		return err
	}
	status, err := claude.VerifyAutoAllow(path, application.Rule)
	if err != nil {
		return err
	}
	if !status.Present {
		return fmt.Errorf("auto-mode rule is absent after writing")
	}
	return permlearn.FinishAutoAllow(root, application.Key, application.Rule)
}
