//go:build !darwin && !linux

package machineid

func readPlatform() string {
	return ""
}
