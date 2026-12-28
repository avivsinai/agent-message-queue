//go:build darwin || linux

package linkipc

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// Review found that a process killed between its bind and its chmod left a
// socket that every later start refused.
func TestLeftoverSocketOfAnyModeIsReplaced(t *testing.T) {
	// Short enough for a Unix socket path under any TMPDIR.
	home, err := os.MkdirTemp("/tmp", "link")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	if home, err = filepath.EvalSymlinks(home); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	first, err := ListenCompanion()
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	leftover, err := net.ListenUnix("unix", &net.UnixAddr{Name: first.path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	leftover.SetUnlinkOnClose(false)
	_ = leftover.Close()
	if err := os.Chmod(first.path, 0o755); err != nil {
		t.Fatal(err)
	}
	next, err := ListenCompanion()
	if err != nil {
		t.Fatal(err)
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
}
