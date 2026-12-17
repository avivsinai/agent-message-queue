//go:build unix

package main

import (
	"errors"
	"os"
	"testing"
	"time"
)

// newDeadlinePipeReader wraps an os.Pipe read end in a deadlineReader, the
// same construction listenWithIdleTimeout applies to os.Stdin.
func newDeadlinePipeReader(t *testing.T, timeout time.Duration) (*deadlineReader, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = r.Close()
		_ = w.Close()
	})
	return &deadlineReader{file: r, timeout: timeout}, w
}

// An idle bridge listen must surface a timeout error and mark the reader
// expired, which is what lets listenWithIdleTimeout classify the failure as
// exit code 4.
func TestDeadlineReaderIdleReadTimesOut(t *testing.T) {
	reader, _ := newDeadlinePipeReader(t, 25*time.Millisecond)
	buf := make([]byte, 8)
	n, err := reader.Read(buf)
	if n != 0 {
		t.Errorf("idle Read consumed %d bytes, want 0", n)
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) || !os.IsTimeout(err) {
		t.Fatalf("idle Read error = %v, want os.ErrDeadlineExceeded", err)
	}
	if !reader.expired() {
		t.Fatal("reader not expired after idle timeout")
	}
}

// Bytes already waiting in the pipe are returned without error and leave the
// reader unexpired.
func TestDeadlineReaderReadyReadReturnsData(t *testing.T) {
	reader, w := newDeadlinePipeReader(t, time.Second)
	if _, err := w.Write([]byte("frame")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 32)
	n, err := reader.Read(buf)
	if err != nil {
		t.Fatalf("ready Read: %v", err)
	}
	if n != len("frame") || string(buf[:n]) != "frame" {
		t.Fatalf("ready Read = %q, want %q", buf[:n], "frame")
	}
	if reader.expired() {
		t.Fatal("reader expired after a successful Read")
	}
}

// Data arriving mid-window must still be delivered: the readiness loop waits
// for the writer instead of returning early once the window opens empty.
func TestDeadlineReaderWaitsForMidWindowData(t *testing.T) {
	reader, w := newDeadlinePipeReader(t, 5*time.Second)
	go func() {
		time.Sleep(50 * time.Millisecond)
		_, _ = w.Write([]byte("late"))
	}()
	buf := make([]byte, 32)
	start := time.Now()
	n, err := reader.Read(buf)
	if err != nil {
		t.Fatalf("waiting Read: %v", err)
	}
	if n != len("late") || string(buf[:n]) != "late" {
		t.Fatalf("waiting Read = %q, want %q", buf[:n], "late")
	}
	if elapsed := time.Since(start); elapsed < 50*time.Millisecond {
		t.Fatalf("waiting Read returned after %s, before the writer delivered data", elapsed)
	}
	if reader.expired() {
		t.Fatal("reader expired after a successful mid-window Read")
	}
}

// A successful Read after a timeout clears the expired state, so a later
// non-timeout failure is not misclassified as an idle exit.
func TestDeadlineReaderSuccessfulReadClearsExpiredState(t *testing.T) {
	reader, w := newDeadlinePipeReader(t, 25*time.Millisecond)
	buf := make([]byte, 8)
	if _, err := reader.Read(buf); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("first Read error = %v, want os.ErrDeadlineExceeded", err)
	}
	if !reader.expired() {
		t.Fatal("reader not expired after idle timeout")
	}
	if _, err := w.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	n, err := reader.Read(buf)
	if err != nil || n != 2 || string(buf[:n]) != "ok" {
		t.Fatalf("second Read = %q, %v, want %q, <nil>", buf[:n], err, "ok")
	}
	if reader.expired() {
		t.Fatal("successful Read did not clear the expired state")
	}
}

// Each Read gets a fresh idle window: after a delivered frame, a following
// Read with no new data times out again.
func TestDeadlineReaderFreshWindowAfterSuccessfulRead(t *testing.T) {
	reader, w := newDeadlinePipeReader(t, 25*time.Millisecond)
	if _, err := w.Write([]byte("a")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 8)
	if n, err := reader.Read(buf); err != nil || n != 1 {
		t.Fatalf("first Read = %d, %v, want 1, <nil>", n, err)
	}
	if _, err := reader.Read(buf); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("second Read error = %v, want os.ErrDeadlineExceeded", err)
	}
	if !reader.expired() {
		t.Fatal("reader not expired after the fresh window elapsed")
	}
}
