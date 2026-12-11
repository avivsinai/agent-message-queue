//go:build !darwin && !linux

package adoption

func processGone(int) bool { return false }
