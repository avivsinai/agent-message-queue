//go:build !linux

package adoption

func processKernelOnly(int) (bool, error) { return false, nil }
