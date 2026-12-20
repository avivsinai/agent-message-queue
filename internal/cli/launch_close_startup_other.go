//go:build !darwin && !linux

package cli

import "github.com/avivsinai/agent-message-queue/internal/launch"

func cleanupClosedStartupSignals(string, []launch.LayoutCloseTarget) error { return nil }
