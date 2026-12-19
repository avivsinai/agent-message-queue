package claude

import (
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
)

// ApplyLearningAutoAllow applies one already-recorded signed owner choice.
// File presence is verified separately from the classifier.
func ApplyLearningAutoAllow(root *fsq.DeliveryRoot, questionID string) error {
	application, err := permlearn.AutoAllowForQuestion(root, questionID)
	if err != nil {
		return err
	}
	if application.Forgotten {
		return fmt.Errorf("permission rule was forgotten; choose Keep blocked")
	}
	if application.Rule == "" || application.Verified {
		return nil
	}
	registry, err := permlearn.OpenSettingsRuleRegistry(application.SettingsPath)
	if err != nil {
		return err
	}
	defer func() { _ = registry.Close() }()
	reference := permlearn.SettingsRuleReference(root, application.Key)
	added, err := EnsureAutoAllowAt(application.SettingsPath, application.SettingsVia, application.SettingsIdentity, application.Rule, func(added bool) error {
		if err := registry.BeginSettingsRuleWrite(application.SettingsPath, application.Rule, reference, added); err != nil {
			return err
		}
		return permlearn.BeginAutoAllow(root, application.Key, application.Rule, added)
	})
	if err != nil {
		return err
	}
	status, err := VerifyAutoAllowAt(application.SettingsPath, application.SettingsVia, application.SettingsIdentity, application.Rule)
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
