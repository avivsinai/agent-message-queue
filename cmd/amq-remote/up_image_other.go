//go:build !linux

package main

// Darwin's store copy, or the current executable on other platforms, is the
// startable incumbent. Its stable installed locator is tracked independently.
func upIncumbentImage() string { return executablePath() }
