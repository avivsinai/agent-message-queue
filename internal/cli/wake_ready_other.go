//go:build !darwin && !linux

package cli

func wakeLive(_, _ string) (bool, string) {
	return false, "wake readiness is not_supported on this platform"
}
