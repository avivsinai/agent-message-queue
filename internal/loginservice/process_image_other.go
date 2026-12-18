//go:build !darwin && !linux

package loginservice

import "fmt"

func processImageVersion(int) (string, error) {
	return "", fmt.Errorf("process image inspection is unsupported on this platform")
}

func processImageMatches(int, string) (bool, error) {
	return false, fmt.Errorf("process image inspection is unsupported on this platform")
}
