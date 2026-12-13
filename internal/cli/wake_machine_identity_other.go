//go:build !darwin && !linux

package cli

func readWakeBootIDPlatform() string {
	return ""
}
