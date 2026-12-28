//go:build darwin || linux

package link

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Review reproduced make build rejecting its own companion before the
// first release tag. Check the actual path and version in a Go image.
func TestInstalledCompanionFromSameSourceBuild(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+commandPrefix+"amq-link\n\ngo 1.22\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nvar version string\nfunc main() { panic(version) }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	const source = "0.303.0-54-g123456789"
	for _, tc := range []struct {
		installed, caller string
		accept            bool
	}{
		{source, source, true},
		{source, "0.303.0-54-g987654321", false},
		{"0.303.0", "0.303.0", false},
	} {
		cmd := exec.CommandContext(t.Context(), "go", "build", "-ldflags", "-X main.version="+tc.installed, "-o", "amq-link", ".")
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build companion: %v: %s", err, out)
		}
		if err := CheckInstalled(tc.caller); (err == nil) != tc.accept || err != nil && !errors.Is(err, ErrUnavailable) {
			t.Errorf("caller %s, companion %s: %v", tc.caller, tc.installed, err)
		}
	}
}
