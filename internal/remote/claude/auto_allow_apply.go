package claude

import (
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
)

// ApplyLearningAutoAllow applies one already-recorded signed owner choice.
// File presence is verified separately from the classifier.
func ApplyLearningAutoAllow(root *fsq.DeliveryRoot, questionID string, authorize ...func() (time.Time, error)) error {
	application, err := permlearn.AutoAllowForQuestion(root, questionID)
	if err != nil {
		return err
	}
	if application.Forgotten {
		return fmt.Errorf("%w", permlearn.ErrAutoAllowForgotten)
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
		if err := registry.BeginSettingsRuleWrite(application.SettingsPath, application.Rule, reference, added, authorize...); err != nil {
			return err
		}
		if err := permlearn.BeginAutoAllow(root, application.Key, application.Rule, added, authorize...); err != nil {
			return err
		}
		if len(authorize) > 0 && authorize[0] != nil {
			_, err := authorize[0]()
			return err
		}
		return nil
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
	if err := registry.FinishSettingsRuleWrite(application.SettingsPath, application.Rule, reference, added, authorize...); err != nil {
		return err
	}
	return permlearn.FinishAutoAllow(root, application.Key, application.Rule, added, application.SettingsIdentity, authorize...)
}
