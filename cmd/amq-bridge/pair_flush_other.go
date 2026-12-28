//go:build !darwin && !linux

package main

// Platforms without a portable flush call keep the prompt without
// type-ahead protection.
func flushStdinInput() error { return nil }
