//go:build !darwin

package cli

import (
	"fmt"
)

func serveWakeSeatExit(cfg *wakeConfig, request wakeControlExitRequest) wakeControlExitResponse {
	return newWakeExitRefusal(request, "stop_preconditions_unproven", fmt.Sprintf("seat %s: conditional exit needs macOS terminal input evidence", cfg.me))
}

var requestWakeSeatExit = func(_, handle string, _ wakeControlExitRequest) (string, error) {
	return "stop_preconditions_unproven", fmt.Errorf("seat %s: conditional Claude exit needs macOS terminal input evidence", handle)
}
