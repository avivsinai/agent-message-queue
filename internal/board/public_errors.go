package board

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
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
	if errors.Is(err, fs.ErrPermission) {
		return prefix + ": permission denied"
	}
	if errors.Is(err, fs.ErrNotExist) {
		return prefix + ": not found"
	}
	if os.IsTimeout(err) {
		return prefix + ": timeout"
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
