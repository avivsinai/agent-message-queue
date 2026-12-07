//go:build darwin || linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

func TestUpStatusOneLineWithoutNewlineIsLegacy(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "bridge", "up.pid")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := xferv3.HoldPID(root, "1.2.3", func() error {
		if err := os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			return err
		}
		status := readUpRefreshStatus(root)
		want := "up pid " + strconv.Itoa(os.Getpid()) + " predates self-refresh; restart amq-bridge up once"
		if status == nil || status.line("amq-bridge") != want {
			t.Fatalf("one-line status = %+v, want %q", status, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestInstalledMetadataReaderFollowsSymlink(t *testing.T) {
	target := filepath.Join(t.TempDir(), "amq-bridge")
	if err := os.Link(os.Args[0], target); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(target), "installed-link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	version, err := readUpVersionFromInstalledPath(link)
	if err == nil && version != "" {
		return
	}
	if err == nil || errors.Is(err, syscall.ELOOP) || !strings.Contains(err.Error(), "embedded version is unavailable") || !strings.Contains(err.Error(), target) {
		t.Fatalf("symlink metadata = %q, %v; want resolved target metadata read", version, err)
	}
}

func TestUpStatusSharedReadersDoNotImpersonateAnStoppedOwner(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "bridge", "up.pid")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())+"\nversion=1.2.3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	held, err := lock.TryLockShared(file)
	if err != nil || !held {
		t.Fatalf("test reader lock = %v, %v", held, err)
	}
	status := readUpRefreshStatus(root)
	if status != nil {
		t.Fatalf("another reader lookalike = %+v, want no live-up claim", status)
	}
}

func TestUpStatusNamesRunningReleaseWhileRefreshIsAvailable(t *testing.T) {
	status := &upRefreshStatus{pid: 1234, running: "1.2.3"}
	want := "up pid 1234 runs amq-bridge 1.2.3"
	if line := status.line("amq-bridge"); line != want {
		t.Fatalf("status = %q, want %q", line, want)
	}
}
