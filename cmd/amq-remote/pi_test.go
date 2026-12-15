package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/integrations/pi"
)

// A pi host loads the file bridge-path prints; it must hold the extension
// built into this binary, replacing an older copy.
func TestPiBridgePathWritesTheBuiltInExtension(t *testing.T) {
	home := t.TempDir()
	stable, err := exec.LookPath("amq-remote")
	if err != nil {
		t.Skip("amq-remote is not installed")
	}
	oldExecutable := serviceExecutable
	serviceExecutable = func() (string, error) { return stable, nil }
	t.Cleanup(func() { serviceExecutable = oldExecutable })
	stale := filepath.Join(home, "pi", "amq-bridge.ts")
	if err := os.MkdirAll(filepath.Dir(stale), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("// older bridge\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path, err := writePiBridge(home)
	if err != nil {
		t.Fatal(err)
	}
	if path != stale {
		t.Fatalf("path = %q, want %q", path, stale)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(pibridge.Source) == 0 || !bytes.Equal(got, pibridge.Source) {
		t.Fatalf("file holds %d bytes, want the %d-byte built-in extension", len(got), len(pibridge.Source))
	}
	helper, err := os.ReadFile(filepath.Join(home, "pi", "amq-remote"))
	if err != nil || len(helper) == 0 {
		t.Fatalf("fixed helper is empty or unreadable: %d bytes, %v", len(helper), err)
	}
}

// Review of the pi and images code, the bridge-path symlink note: a symlink
// at the extension's path is replaced by a plain file, even when its target holds the built-in extension, so pi never
// runs a file the link can later redirect.
func TestPiBridgePathReplacesASymlink(t *testing.T) {
	home := t.TempDir()
	stable, err := exec.LookPath("amq-remote")
	if err != nil {
		t.Skip("amq-remote is not installed")
	}
	oldExecutable := serviceExecutable
	serviceExecutable = func() (string, error) { return stable, nil }
	t.Cleanup(func() { serviceExecutable = oldExecutable })
	target := filepath.Join(home, "elsewhere.ts")
	if err := os.WriteFile(target, pibridge.Source, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, "pi"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(home, "pi", "amq-bridge.ts")); err != nil {
		t.Fatal(err)
	}
	path, err := writePiBridge(home)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("%s is %v, %v; want a regular file", path, info.Mode(), err)
	}
}
