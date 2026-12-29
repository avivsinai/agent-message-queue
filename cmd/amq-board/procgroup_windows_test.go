//go:build windows

package main

import (
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/windows"
)

// Review finding: a stopped board counted as running on Windows, so
// `passkey add --address` printed a link that nothing answers.
func TestPidAliveSeesAFinishedProcess(t *testing.T) {
	if !pidAlive(os.Getpid()) {
		t.Fatal("this process counts as finished")
	}
	child := exec.Command(os.Args[0], "-test.run=^$")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	// An open handle keeps the pid from being used again.
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(child.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	if pidAlive(child.Process.Pid) {
		t.Fatal("a finished child counts as alive")
	}
}
