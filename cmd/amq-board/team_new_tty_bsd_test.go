//go:build darwin || freebsd

package main

import (
	"testing"
	"time"

	"github.com/creack/pty"
)

// The original confirmation path returned bad address on macOS and left stale
// input able to decline the action. This uses a pty, never a terminal window.
func TestTeamNewConfirmFlushesPendingInput(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	if _, err := master.WriteString("stale\n"); err != nil {
		t.Fatal(err)
	}
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		time.Sleep(100 * time.Millisecond)
		_, _ = master.WriteString("\n")
	}()
	defer func() { <-writerDone }()
	confirmed, err := confirmTeamNewTTY(newTeamNewInput(slave), slave)
	if err != nil || !confirmed {
		t.Fatalf("pty confirmation = %t, err=%v", confirmed, err)
	}
}
