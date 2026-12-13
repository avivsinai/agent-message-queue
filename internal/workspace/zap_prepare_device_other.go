//go:build !darwin && !linux

package workspace

import "fmt"

func zapPathDevice(path string) (uint64, error) {
	return 0, fmt.Errorf("UNSUPPORTED_LAYOUT: filesystem device inspection is unavailable on this platform")
}
