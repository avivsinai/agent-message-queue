//go:build windows

package cli

import (
	"strings"
	"testing"
)

// Review finding: PR #2944 review: on native Windows the removal could never
// succeed and its refusal showed an internal text.
func TestSessionRemoveRefusesNativeWindows(t *testing.T) {
	out, err := captureEnvStdout(t, func() error { return runSessionRemove([]string{"--json", "demo"}) })
	if GetExitCode(err) != ExitUsage || !strings.Contains(out, "unsupported_platform") || !strings.Contains(err.Error(), "not supported on native Windows. Run it in WSL.") {
		t.Fatalf("native Windows removal = %v (%s)", err, out)
	}
}
