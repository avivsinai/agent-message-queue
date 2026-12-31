//go:build !darwin

package cli

import (
	"strings"
	"testing"
)

// Review finding: non-macOS close must use the platform request refusal.
func TestConditionalExitRequestWithoutMacOSRefuses(t *testing.T) {
	reason, err := requestWakeSeatExit("unused-root", "claude-seat", wakeControlExitRequest{}, true)
	if err == nil || reason != "stop_preconditions_unproven" || !strings.Contains(err.Error(), "claude-seat") {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
}

func TestConditionalExitWithoutMacOSReadTimeRefuses(t *testing.T) {
	response := serveWakeSeatExit(&wakeConfig{me: "claude-seat"}, wakeControlExitRequest{Generation: "gen"})
	if response.Outcome != wakeExitRefused || response.Reason != "stop_preconditions_unproven" ||
		!strings.Contains(response.Detail, "claude-seat") || !strings.Contains(response.Detail, "macOS") {
		t.Fatalf("response=%+v, want a named platform refusal", response)
	}
}
