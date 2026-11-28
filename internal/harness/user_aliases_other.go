//go:build !darwin && !linux

package harness

func UserAliases() (Aliases, error) { return nil, nil }
