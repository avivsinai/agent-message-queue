//go:build !darwin && !linux

package dialogguard

import (
	"fmt"
	"runtime"
)

// InstalledClaudeVersion reports no known Claude Code version on a platform
// whose hook installer AMQ does not support.
func InstalledClaudeVersion() (ClaudeVersion, bool) { return ClaudeVersion{}, false }

// ProbeClaudeVersion reports a known-unavailable version where AMQ cannot
// install host-proof hooks; there is no provider process to probe.
func ProbeClaudeVersion() (ClaudeVersion, bool, error) {
	return ClaudeVersion{}, false, fmt.Errorf("Claude version probe is not supported on %s", runtime.GOOS)
}

// ClaudeAt reports Unsupported: this platform has no wake, so a doorbell
// never answers a dialog and no guard is needed.
func ClaudeAt(string) (state, detail string) {
	return Unsupported, ""
}

// InstallClaudeAt installs nothing: this platform has no wake.
func InstallClaudeAt(string, string) (bool, error) { return false, nil }
