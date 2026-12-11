//go:build !unix

package main

import "os/exec"

// Platforms without process groups retain the command timeout but cannot
// promise descendant cleanup.
func setDialProcessGroup(*exec.Cmd) {}

func killDialProcessGroup(*exec.Cmd) error { return nil }
