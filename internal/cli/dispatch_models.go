package cli

import (
	"errors"
	"fmt"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func differentReviewModelRequired(root *fsq.DeliveryRoot) (bool, error) {
	raw, err := root.ReadRegularNoFollow("meta/config.json")
	if errors.Is(err, os.ErrNotExist) {
		return false, root.VerifyBase()
	}
	if err != nil {
		return false, err
	}
	config, err := format.ParseContextStrict(raw)
	if err != nil {
		return false, err
	}
	value, present := config["dispatch"]
	if !present {
		return false, nil
	}
	settings, ok := value.(map[string]any)
	if !ok {
		return false, errors.New("dispatch must be an object")
	}
	value, present = settings["require_different_review_model"]
	if !present {
		return false, nil
	}
	required, ok := value.(bool)
	if !ok {
		return false, errors.New("dispatch.require_different_review_model must be a boolean")
	}
	return required, nil
}

func loadDispatchReviewModels(root *fsq.DeliveryRoot, events []boardcontract.ReviewModelEvent) (*boardcontract.ReviewModelsResponse, error) {
	required, err := differentReviewModelRequired(root)
	if err != nil {
		return nil, &dispatch.ModelRefusal{Reason: "review_model_policy_invalid", Detail: fmt.Sprintf("read base-root dispatch policy: %v", err)}
	}
	if !required {
		return nil, nil
	}
	identity, err := fsq.StableTreeIdentityInfo(root.FileInfo())
	if err != nil {
		return nil, &dispatch.ModelRefusal{Reason: "review_model_source_unavailable", Detail: err.Error()}
	}
	resp, err := execQueryReviewModels(root.Base(), identity, events)
	if err != nil {
		if GetExitCode(err) == ExitActionRequired {
			return nil, err
		}
		return nil, &dispatch.ModelRefusal{Reason: "review_model_source_unavailable", Detail: err.Error()}
	}
	if err := root.VerifyBase(); err != nil {
		return nil, &dispatch.ModelRefusal{Reason: "review_model_source_unavailable", Detail: err.Error()}
	}
	return &resp, nil
}
