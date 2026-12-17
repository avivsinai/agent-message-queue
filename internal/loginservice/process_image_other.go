//go:build !darwin && !linux

package loginservice

import "fmt"

func processImageMatches(int, string) (bool, error) {
	return false, fmt.Errorf("process image inspection is unsupported on this platform")
}
