//go:build darwin || linux

package main

// Behavior-regression tests taken from amit7's peer probes of the
// intermediate hand-over draft (bead agent-message-queue-ttue). The peer
// probe reproduced two boundary defects and the lead ordered the probes
// permanently as regression coverage through the no-child tests. The
// shapes are the same; the names describe the behavior.
//
//   - The inherited listener descriptor has an owning *os.File that MUST
//     retire it after net.FileListener wraps it under a new dup'd
//     descriptor (lead #3: "close the *os.File after the listener is
//     made"). Two successive in-process hand-overs must end with the
//     same descriptor count, so the probe asserts the inherited raw
//     descriptor reads invalid after adoption returns.

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

// TestInheritedListenerDescriptorOwnerIsRetiredAfterAdoption verifies that
// after the production adopt-listener path runs, the *os.File used to
// wrap the inherited FD has ALREADY closed its fd, because adopting it
// into a *net.TCPListener left a fresh descriptor behind for the
// http.Server's own ownership. The probe asserts by attempting the
// original numeric descriptor with syscall and expecting EBADF. With
// no owner visible to the test, one hand-over would permanently leak
// one descriptor. The test name describes the behavior; the
// intermediate peer probe lived at a different name with the same body.
func TestInheritedListenerDescriptorOwnerIsRetiredAfterAdoption(t *testing.T) {
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tcp.Close() }()
	original, err := tcp.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = original.Close() }()
	if err := clearCloseOnExec(original); err != nil {
		t.Fatal(err)
	}
	adopted, err := inheritServeListener([]string{serveRefreshEnvName + "=" + fdString(original) + " " + tcp.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	next, err := listenerDup(adopted)
	if err != nil {
		t.Fatalf("second handover lost the concrete TCP listener: %v", err)
	}
	_ = next.Close()
	// Close transfers ownership out of this test fixture before probing the raw
	// original descriptor handed to the environment.
	if err := adopted.Close(); err != nil {
		t.Fatal(err)
	}
	// If inheritServeListener retired the *os.File it built internally,
	// F_GETFD reports EBADF after the owned raw descriptor closes.
	// If the file were dropped without Close, the raw descriptor would remain live.
	if _, _, err := syscall.Syscall(syscall.SYS_FCNTL, original.Fd(), syscall.F_GETFD, 0); err == 0 {
		t.Error("the raw inherited listener descriptor stayed open after net.FileListener duplicated it")
	}
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, original.Fd(), syscall.F_GETFD, 0)
	if !errors.Is(errno, syscall.EBADF) {
		t.Fatalf("probe did not observe a closed inherited descriptor: %v", errno)
	}
}

// TestInheritedListenerTwoSurvivingHandsDoNotGrowFDCount is lead #3's
// explicit budget test: the number of open file descriptors must not
// grow across two in-process hand-overs when each adoption retires its
// owner. A runtime.GC sweep flods finalizers so leaked *os.File objects
// cannot hide behind garbage-collection timing.
func TestInheritedListenerTwoSurvivingHandsDoNotGrowFDCount(t *testing.T) {
	before := openDescriptorCount(t)
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		original, err := tcp.(*net.TCPListener).File()
		if err != nil {
			t.Fatal(err)
		}
		if err := clearCloseOnExec(original); err != nil {
			t.Fatal(err)
		}
		adopted, err := inheritServeListener([]string{serveRefreshEnvName + "=" + fdString(original) + " " + tcp.Addr().String()})
		if err != nil {
			t.Fatal(err)
		}
		_ = adopted.Close()
		_ = original.Close()
	}
	_ = tcp.Close()
	runtime.GC()
	after := openDescriptorCount(t)
	if before != after {
		t.Fatalf("descriptors grew across two hand-overs: before=%d after=%d", before, after)
	}
}

// openDescriptorCount counts entries in /dev/fd (Darwin/Linux equivalent
// exposed by the runtime), which is the cheapest portable way to count
// my own fds without running `lsof` or a child process.
func openDescriptorCount(t *testing.T) int {
	t.Helper()
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		entries, err := os.ReadDir("/dev/fd")
		if err == nil {
			return len(entries)
		}
	}
	t.Skip("platform has no /dev/fd listing; cannot count descriptors")
	return 0
}

var _ = filepath.Separator
