//go:build windows

package zapprocess

import (
	"context"
	"errors"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

// ErrUnsupported is the same class of refusal as zapgate.ErrUnsupportedOS:
// slot add is unavailable, so a first-fence scan cannot be requested.
var ErrUnsupported = errors.New("zapprocess: writer scan is not supported on windows")

func listProcesses(context.Context) ([]process, error) {
	return nil, &exitcode.ExitCodeError{Code: exitcode.ExitActionRequired, Err: ErrUnsupported}
}
