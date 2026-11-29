//go:build unix

package usage

import (
	"path/filepath"
	"syscall"
	"testing"
)

// Bead agent-message-queue-x36b.14: a recorded session_file pointing at a FIFO
// is opened non-blocking and refused via fstat without hanging.
func TestRecordedSessionFileRefusesFIFOWithoutBlocking(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "pipe.jsonl")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	f, _, reason := openRecordedSessionFile(fifo)
	if f != nil {
		_ = f.Close()
		t.Fatal("FIFO opened as a recorded session file")
	}
	if reason != "not a regular file" {
		t.Fatalf("FIFO reason = %q, want %q", reason, "not a regular file")
	}
}
