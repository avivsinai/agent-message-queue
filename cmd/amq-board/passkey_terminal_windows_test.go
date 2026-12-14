//go:build windows

package main

import "os"

func setPasskeyTerminalNonblocking(*os.File) error { return nil }
