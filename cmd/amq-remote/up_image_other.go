//go:build !linux

package main

import "os"

// executablePath returns the path to the current amq-remote binary.
func executablePath() string {
	path, err := os.Executable()
	if err != nil {
		return os.Args[0]
	}
	return path
}

// Darwin's store copy, or the current executable on other platforms, is the
// startable incumbent. Its stable installed locator is tracked independently.
func upIncumbentImage() string { return executablePath() }
