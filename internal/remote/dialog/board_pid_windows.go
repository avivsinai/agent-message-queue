//go:build windows

package dialog

// Windows leaves dialog liveness to its seam, as machineagent does.
func boardPIDAlive(int) bool { return true }
