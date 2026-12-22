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
		return root.VerifyBase()
	}
	if err != nil {
		return err
	}
	if err := root.VerifyBase(); err != nil {
		return err
	}
	config, err := format.ParseContextStrict(raw)
	if err != nil {
		return err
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
