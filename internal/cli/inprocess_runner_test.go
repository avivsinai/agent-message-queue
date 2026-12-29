package cli

import (
	"context"
	"fmt"
	"testing"
)

// inProcessAMQRunner answers the board's read-only amq commands with this
// build's real commands. The launch close preview would ask the terminal
// backend, so it is left unavailable.
type inProcessAMQRunner struct{ t *testing.T }

func (r inProcessAMQRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	if len(argv) < 2 || argv[0] != "amq" || argv[1] == "launch" {
		return nil, fmt.Errorf("%v is not available in this test", argv)
	}
	stdout, _, err := captureEnvOutput(r.t, func() error {
		return Run(append([]string{"--no-update-check"}, argv[1:]...), "test")
	})
	return []byte(stdout), err
}

func (r inProcessAMQRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}
