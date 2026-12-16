package config

import (
	"encoding/json"
	"errors"
	"io/fs"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// OwnerQuestionGuidanceRequired reads the per-queue owner-question policy.
// An absent config or policy preserves the released writer's behavior.
func OwnerQuestionGuidanceRequired(root *fsq.DeliveryRoot) (bool, error) {
	data, err := root.ReadRegularNoFollow("meta/config.json")
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var config struct {
		OwnerQuestions *struct {
			RequireGuidance json.RawMessage `json:"require_guidance"`
		} `json:"owner_questions"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return false, errors.New("owner_questions.require_guidance in meta/config.json must be true or false")
	}
	if config.OwnerQuestions == nil || config.OwnerQuestions.RequireGuidance == nil {
		return false, nil
	}
	var required *bool
	if err := json.Unmarshal(config.OwnerQuestions.RequireGuidance, &required); err != nil || required == nil {
		return false, errors.New("owner_questions.require_guidance in meta/config.json must be true or false")
	}
	return *required, nil
}
