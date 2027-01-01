//go:build !darwin && !linux

package cli

func dialogHookStatus(string) (string, bool, error) { return "", false, nil }
