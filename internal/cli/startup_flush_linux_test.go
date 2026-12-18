//go:build linux

package cli

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/creack/pty"
)

// Linux ioctl contract: TCFLSH takes its selector by value.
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
	// SyscallConn keeps the file in the poller. File.Fd would make it blocking
	// and disable the read deadline when the flush correctly leaves no input.
	raw, err := slave.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var flushErr error
	if err := raw.Control(func(fd uintptr) { flushErr = flushTerminalInput(int(fd)) }); err != nil {
		t.Fatal(err)
	}
	if flushErr != nil {
		t.Fatalf("flush Linux terminal input: %v", flushErr)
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
