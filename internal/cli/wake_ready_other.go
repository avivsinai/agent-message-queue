//go:build !darwin && !linux

package cli

import "context"

func wakeLive(_ context.Context, _, _ string) (bool, string) {
	return false, "wake readiness is not_supported on this platform"
}
