//go:build !darwin

package cli

import (
	"fmt"
)

var preflightClaudeExit = func(wakeControlExitRequest) (string, error) {
	return "stop_preconditions_unproven", fmt.Errorf("conditional exit needs macOS terminal input evidence")
}

func claudeExitPrefersStopSignal(wakeControlExitRequest) bool { return false }

func validateWakeSeatExit(*wakeConfig, wakeControlExitRequest) (string, error) {
	return "stop_preconditions_unproven", fmt.Errorf("conditional exit needs macOS terminal input evidence")
}

func serveWakeSeatExit(cfg *wakeConfig, request wakeControlExitRequest) wakeControlExitResponse {
	return newWakeExitRefusal(request, "stop_preconditions_unproven", fmt.Sprintf("seat %s: conditional exit needs macOS terminal input evidence", cfg.me))
}

var requestWakeSeatExit = func(_, handle string, _ wakeControlExitRequest, _ bool) (string, error) {
	return "stop_preconditions_unproven", fmt.Errorf("seat %s: conditional Claude exit needs macOS terminal input evidence", handle)
}
