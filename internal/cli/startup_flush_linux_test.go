//go:build linux

package cli

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/creack/pty"
)

// Round-1 source review: Linux TCFLSH takes its selector by value.
func TestFlushTerminalInputDiscardsPendingLinuxInput(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = master.Close() }()
	defer func() { _ = slave.Close() }()
	if _, err := master.Write([]byte("pending doorbell")); err != nil {
		t.Fatal(err)
	}
	if err := flushTerminalInput(int(slave.Fd())); err != nil {
		t.Fatalf("flush Linux terminal input: %v", err)
	}
	if err := slave.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 32)
	n, err := slave.Read(buffer)
	if n != 0 {
		t.Fatalf("pending input survived flush: %q", buffer[:n])
	}
	if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("read after flush: %v", err)
	}
}
