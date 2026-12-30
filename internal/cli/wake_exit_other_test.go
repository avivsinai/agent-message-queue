//go:build !darwin

package cli

import (
	"strings"
	"testing"
)

func TestConditionalExitWithoutMacOSReadTimeRefuses(t *testing.T) {
	response := serveWakeSeatExit(&wakeConfig{me: "claude-seat"}, wakeControlExitRequest{Generation: "gen"})
	if response.Outcome != wakeExitRefused || response.Reason != "stop_preconditions_unproven" ||
		!strings.Contains(response.Detail, "claude-seat") || !strings.Contains(response.Detail, "macOS") {
		t.Fatalf("response=%+v, want a named platform refusal", response)
	}
}
