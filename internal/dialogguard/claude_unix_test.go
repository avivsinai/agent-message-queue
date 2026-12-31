//go:build darwin || linux

package dialogguard

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Review finding: close must probe the seat's executable, not the Claude on PATH.
func TestProbeClaudeVersionExecutableContextUsesExactPath(t *testing.T) {
	dir := t.TempDir()
	seat := filepath.Join(dir, "seat-claude")
	pathDir := filepath.Join(dir, "path")
	if err := os.Mkdir(pathDir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(path, version string) {
		t.Helper()
		body := "#!/bin/sh\necho '" + version + " (Claude Code)'\n"
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(seat, "2.1.50")
	write(filepath.Join(pathDir, "claude"), "1.0.0")
	t.Setenv("PATH", pathDir)

	version, known, err := ProbeClaudeVersionExecutableContext(context.Background(), seat)
	if err != nil || !known || version != (ClaudeVersion{2, 1, 50}) {
		t.Fatalf("seat version=%v known=%v err=%v", version, known, err)
	}
	pathVersion, pathKnown, err := ProbeClaudeVersionContext(context.Background())
	if err != nil || !pathKnown || pathVersion != (ClaudeVersion{1, 0, 0}) {
		t.Fatalf("PATH version=%v known=%v err=%v", pathVersion, pathKnown, err)
	}
}
