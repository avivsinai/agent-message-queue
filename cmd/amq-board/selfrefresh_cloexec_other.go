//go:build !darwin && !linux

package main

import (
	"errors"
	"os"
)

// self-refresh listener hand-over requires atomic descriptor inheritance
// across exec, which the port without FD_CLOEXEC control cannot honor.
// Caller treats the error as "candidate refused per R1: keep the running
// image and continue".
var errHandOverUnavailable = errors.New("listener descriptor hand-over unavailable on this OS")

func clearCloseOnExec(f *os.File) error { return errHandOverUnavailable }
func setCloseOnExec(f *os.File) error   { return errHandOverUnavailable }
