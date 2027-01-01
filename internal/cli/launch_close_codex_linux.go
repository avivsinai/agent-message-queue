package cli

import (
	"context"
	"errors"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func closeCodexSeat(_ context.Context, _ launch.StopSeatsRequest, _ closeStopWakeItem, target *launch.LayoutCloseTarget, _ bool) (string, error) {
	return codexCloseRefusal(target, errors.New("this platform cannot verify live delivery through the Codex terminal wake"))
}
