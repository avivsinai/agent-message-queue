//go:build darwin || freebsd

package main

import (
	"io"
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
	for _, terminal := range []io.Closer{master, slave} {
		t.Cleanup(func() {
			if err := terminal.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	if _, err := master.WriteString("stale\n"); err != nil {
		t.Fatal(err)
	}
	stopWriting := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				_, _ = master.WriteString("\n")
			case <-stopWriting:
				return
			}
		}
	}()
	defer func() {
		close(stopWriting)
		<-writerDone
	}()
	type confirmation struct {
		confirmed bool
		err       error
	}
	result := make(chan confirmation, 1)
	go func() {
		confirmed, err := confirmTeamNewTTY(newTeamNewInput(slave), slave)
		result <- confirmation{confirmed: confirmed, err: err}
	}()
	select {
	case answer := <-result:
		if answer.err != nil || !answer.confirmed {
			t.Fatalf("pty confirmation = %t, err=%v", answer.confirmed, answer.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("pty confirmation did not return within 10 seconds")
	}
}
