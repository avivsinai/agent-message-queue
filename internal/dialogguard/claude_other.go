//go:build !darwin && !linux

package dialogguard

import (
	"errors"
	"fmt"
	"runtime"
)

// InstalledClaudeVersion reports no known Claude Code version on a platform
// whose hook installer AMQ does not support.
func InstalledClaudeVersion() (ClaudeVersion, bool) { return ClaudeVersion{}, false }

// ProbeClaudeVersion reports a known-unavailable version where AMQ cannot
// install host-proof hooks; there is no provider process to probe.
func ProbeClaudeVersion() (ClaudeVersion, bool, error) {
	return ClaudeVersion{}, false, fmt.Errorf("a Claude version probe on %s: %w", runtime.GOOS, errors.ErrUnsupported)
}

// ClaudeAt reports Unsupported: this platform has no wake, so a doorbell
// never answers a dialog and no guard is needed.
func ClaudeAt(string) (state, detail string) {
	return Unsupported, ""
}

// InstallClaudeAt installs nothing: this platform has no wake.
func InstallClaudeAt(string, string) (bool, error) { return false, nil }
