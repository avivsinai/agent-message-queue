package machineagent

import (
	"fmt"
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
	application, err := permlearn.AutoAllowForQuestion(root, questionID)
	if err != nil || application.Rule == "" || application.Verified || application.Forgotten {
		return err
	}
	registry, err := permlearn.OpenSettingsRuleRegistry(application.SettingsPath)
	if err != nil {
		return err
	}
	defer func() { _ = registry.Close() }()
	reference := permlearn.SettingsRuleReference(root, application.Key)
	added, err := claude.EnsureAutoAllowAt(application.SettingsPath, application.SettingsVia, application.SettingsIdentity, application.Rule, func(added bool) error {
		if err := registry.BeginSettingsRuleWrite(application.SettingsPath, application.Rule, reference, added); err != nil {
			return err
		}
		return permlearn.BeginAutoAllow(root, application.Key, application.Rule, added)
	})
	if err != nil {
		return err
	}
	status, err := claude.VerifyAutoAllowAt(application.SettingsPath, application.SettingsVia, application.SettingsIdentity, application.Rule)
	if err != nil {
		return err
	}
	if !status.Present {
		return fmt.Errorf("auto-mode rule is absent after writing")
	}
	if err := registry.FinishSettingsRuleWrite(application.SettingsPath, application.Rule, reference, added); err != nil {
		return err
	}
	return permlearn.FinishAutoAllow(root, application.Key, application.Rule, added, application.SettingsIdentity)
}
