package board

import (
	"context"
	"errors"
	"fmt"
	"os/exec"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

// PublicCommandDetail returns a fixed operation reason and typed facts only.
// Child stderr and free-form error text stay in private evidence or local logs.
func PublicCommandDetail(prefix string, err error) string {
	if err == nil {
		return prefix
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return prefix + ": deadline exceeded"
	}
	if errors.Is(err, context.Canceled) {
		return prefix + ": context canceled"
	}
	var processExit *exec.ExitError
	if errors.As(err, &processExit) {
		return fmt.Sprintf("%s (exit %d)", prefix, processExit.ExitCode())
	}
	var coded *exitcode.ExitCodeError
	if errors.As(err, &coded) {
		return fmt.Sprintf("%s (exit %d)", prefix, coded.Code)
	}
	return prefix
}
