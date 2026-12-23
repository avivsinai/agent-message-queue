package cli

import (
	"errors"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func checkRemovedReviewModelOption(root *fsq.DeliveryRoot) error {
	raw, err := root.ReadRegularNoFollow("meta/config.json")
	if errors.Is(err, os.ErrNotExist) {
		if err := root.VerifyBase(); err != nil {
			return exitcode.ActionRequiredError("read base-root meta/config.json: %v", err)
		}
		return nil
	}
	if err != nil {
		return exitcode.ActionRequiredError("read base-root meta/config.json: %v", err)
	}
	if err := root.VerifyBase(); err != nil {
		return exitcode.ActionRequiredError("read base-root meta/config.json: %v", err)
	}
	config, err := format.ParseContextStrict(raw)
	if err != nil {
		return exitcode.ActionRequiredError("parse base-root meta/config.json: %v", err)
	}
	settings, ok := config["dispatch"].(map[string]any)
	if !ok {
		return nil
	}
	value, present := settings["require_different_review_model"]
	if !present {
		return nil
	}
	if enabled, ok := value.(bool); ok && !enabled {
		return nil
	}
	return exitcode.ActionRequiredError("dispatch.require_different_review_model was removed; delete it from meta/config.json")
}
