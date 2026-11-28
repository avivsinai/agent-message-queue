//go:build windows

package cli

import "os/exec"

// cursorOwnProcessGroup has no process-group equivalent on Windows: the
// command runs ungrouped and cancellation kills the child only. A
// grandchild that holds the output pipe ends when the pipes close through
// cmd.WaitDelay.
func cursorOwnProcessGroup(cmd *exec.Cmd) {}
