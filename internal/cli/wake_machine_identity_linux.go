//go:build linux

package cli

import (
	"os"
	"strings"
)

func readWakeBootIDPlatform() string {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
