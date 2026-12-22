package dialogguard

import (
	"errors"
	"fmt"
	"os/exec"
)

// ClaudeProbeError reports that a present Claude executable did not yield a
// readable version. Installation must leave existing hook entries untouched.
type ClaudeProbeError struct {
	Err error
}

func (e *ClaudeProbeError) Error() string {
	return "read the Claude Code version: " + e.Err.Error()
}

func (e *ClaudeProbeError) Unwrap() error { return e.Err }

// ClaudeProbeMayInstallBase reports whether an unavailable probe permits the
// base hooks: only an absent executable or a platform with no probe does.
func ClaudeProbeMayInstallBase(err error) bool {
	return errors.Is(err, exec.ErrNotFound) || errors.Is(err, errors.ErrUnsupported)
}

// RefuseClaudeProbeError preserves a failed probe as a typed installation
// error. Absence and unsupported platforms return nil for base installation.
func RefuseClaudeProbeError(err error) error {
	if err == nil || ClaudeProbeMayInstallBase(err) {
		return nil
	}
	return &ClaudeProbeError{Err: fmt.Errorf("%w", err)}
}
