//go:build darwin || linux

package main

// Behavior-regression tests taken from reviewer's peer probes of the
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
	"maps"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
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
	// Serial: this probes a specific raw descriptor number (original.Fd()) and
	// asserts EBADF after close. Under t.Parallel a sibling test could reuse
	// that descriptor number, so F_GETFD would succeed and the test would
	// report a false leak. Process-wide descriptor numbers are shared state.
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
// explicit budget test: listening TCP socket descriptors must not grow across
// two in-process hand-overs when each adoption retires its inherited raw FD.
// Regression for agent-message-queue-1iy5 (CI run 48288576055): counting every
// /dev/fd entry picked up unrelated runtime descriptors (such as Go's lazy
// netpoll epoll/eventfd handles on Linux); asserting on listening socket
// descriptors with unowned raw FDs isolates real listener leaks.
func TestInheritedListenerTwoSurvivingHandsDoNotGrowFDCount(t *testing.T) {
	// Serial (CI run 48949586634): this snapshots the process-wide listening
	// descriptor set before and after and asserts it is unchanged. Under
	// t.Parallel sibling tests open and close listeners concurrently, so the
	// before/after sets differ spuriously. The process FD table is shared
	// state, so this test cannot run in parallel.
	before := openListenerDescriptors(t)
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		dupFile, err := tcp.(*net.TCPListener).File()
		if err != nil {
			t.Fatal(err)
		}
		rawFD, err := syscall.Dup(int(dupFile.Fd()))
		_ = dupFile.Close()
		if err != nil {
			t.Fatal(err)
		}
		adopted, err := inheritServeListener([]string{serveRefreshEnvName + "=" + itoa(rawFD) + " " + tcp.Addr().String()})
		if err != nil {
			t.Fatal(err)
		}
		_ = adopted.Close()
	}
	_ = tcp.Close()
	after := openListenerDescriptors(t)
	if !maps.Equal(before, after) {
		t.Fatalf("listener descriptors changed across two hand-overs: before=%v after=%v", before, after)
	}
}

// openListenerDescriptors lists listening TCP socket descriptors owned by this
// process without running lsof or a child process. On Linux it inspects
// /proc/self/fd link targets and filters to socket:[...] entries before probing
// socket options; on Darwin it inspects /dev/fd directly.
func openListenerDescriptors(t *testing.T) map[int]string {
	t.Helper()
	dir := "/dev/fd"
	if runtime.GOOS == "linux" {
		dir = "/proc/self/fd"
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Skipf("platform cannot list %s: %v", dir, err)
	}
	listeners := make(map[int]string)
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil || fd < 3 {
			continue
		}
		target := ""
		if runtime.GOOS == "linux" {
			link, err := os.Readlink(filepath.Join(dir, entry.Name()))
			if err != nil || !strings.HasPrefix(link, "socket:[") {
				continue
			}
			target = link
		}
		soType, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE)
		if err != nil || soType != syscall.SOCK_STREAM {
			continue
		}
		listening, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_ACCEPTCONN)
		if err != nil || listening == 0 {
			continue
		}
		sa, err := syscall.Getsockname(fd)
		if err != nil {
			continue
		}
		addr := listenerSockaddrString(sa)
		if addr == "" {
			continue
		}
		if target != "" {
			listeners[fd] = target + " " + addr
		} else {
			listeners[fd] = addr
		}
	}
	return listeners
}

func listenerSockaddrString(sa syscall.Sockaddr) string {
	switch a := sa.(type) {
	case *syscall.SockaddrInet4:
		return net.JoinHostPort(net.IP(a.Addr[:]).String(), strconv.Itoa(a.Port))
	case *syscall.SockaddrInet6:
		return net.JoinHostPort(net.IP(a.Addr[:]).String(), strconv.Itoa(a.Port))
	default:
		return ""
	}
}
