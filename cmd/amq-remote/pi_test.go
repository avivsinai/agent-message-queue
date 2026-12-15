package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/integrations/pi"
)

// A pi host loads the file bridge-path prints; it must hold the extension
// built into this binary, replacing an older copy.
func TestPiBridgePathWritesTheBuiltInExtension(t *testing.T) {
	privateHelper(t)
	home := t.TempDir()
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
	if err != nil || string(helper) != "private helper fixture" {
		t.Fatalf("fixed helper = %q, %v", helper, err)
	}
	info, err := os.Stat(filepath.Join(home, "pi", "amq-remote"))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("helper mode = %v, %v", info.Mode(), err)
	}
}

// Review of the pi and images code, the bridge-path symlink note: a symlink
// at the extension's path is replaced by a plain file, even when its target holds the built-in extension, so pi never
// runs a file the link can later redirect.
func TestPiBridgePathReplacesASymlink(t *testing.T) {
	privateHelper(t)
	home := t.TempDir()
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

// privateHelper uses the existing executable seam with a stable private
// fixture; the production temporary-binary guard is unchanged.
func privateHelper(t *testing.T) {
	t.Helper()
	base := t.TempDir()
	t.Setenv("TMPDIR", filepath.Join(base, "tmp"))
	if err := os.Mkdir(filepath.Join(base, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	stable := filepath.Join(base, "stable-amq-remote")
	if err := os.WriteFile(stable, []byte("private helper fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldExecutable := serviceExecutable
	serviceExecutable = func() (string, error) { return stable, nil }
	t.Cleanup(func() { serviceExecutable = oldExecutable })
}

func TestPiHelperReplacesAnEqualContentSymlinkWithExactOwnerMode(t *testing.T) {
	home := t.TempDir()
	stable := filepath.Join(home, "stable-amq-remote")
	const content = "private helper fixture"
	if err := os.WriteFile(stable, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, "pi"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "pi", "amq-remote")
	if err := os.Symlink(stable, path); err != nil {
		t.Fatal(err)
	}
	if err := writePiHelper(path, stable); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o700 {
		t.Fatalf("helper mode = %v, %v", info.Mode(), err)
	}
}
