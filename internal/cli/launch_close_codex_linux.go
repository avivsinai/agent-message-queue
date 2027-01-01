package cli

import (
	"context"
	"errors"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func checkCodexClose(context.Context, launch.StopSeatsRequest, closeStopWakeItem, launch.LayoutCloseTarget, bool) error {
	return errors.New("this platform cannot verify live delivery through the Codex terminal wake")
}
