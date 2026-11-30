package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// Codex served-config review of 5e49fef9: the one-shot reader separated
// fatal validation warnings from retirement notices and silently dropped
// the notices; the removal contract needs the notice here as well as Live.
func TestOneShotReadPrintsRetiredSectionWarning(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, ".amq")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, board.ConfigFile), []byte(`{"suggestions":{"endpoint":"http://127.0.0.1:11434","model":"fixture","digest":"`+strings.Repeat("a", 64)+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("PATH", t.TempDir())
	stderr := captureStderr(t, func() { run([]string{"--json"}) })
	if !strings.Contains(stderr, "suggestions were removed in this release") {
		t.Fatalf("one-shot board reader omitted config retirement warning: %q", stderr)
	}
}
