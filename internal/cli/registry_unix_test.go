//go:build darwin || linux

package cli

import (
	"strings"
	"testing"
)

// PR #3305 Windows CI: the wake help handler is Unix-only.
func TestWakeHelpPointsToOwningDocs(t *testing.T) {
	output, _, err := captureEnvOutput(t, func() error {
		newWakeStartFlags().usage()
		return nil
	})
	if err != nil {
		t.Fatalf("wake help: %v", err)
	}
	if !strings.Contains(output, "docs/wake-operations.md") {
		t.Fatalf("wake help does not name its operations guide:\n%s", output)
	}
}
