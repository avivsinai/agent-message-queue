package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

// A successful command may leave a background helper holding stdout. The
// board returns the output that exists instead of waiting for that helper.
func TestRunLimitedBoundsDescendantOutputAfterSuccess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	gate := filepath.Join(t.TempDir(), "release")
	var logs bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	start := time.Now()
	out, err := (execRunner{}).runLimited(context.Background(), t.TempDir(), []string{"sh", "-c", `(while [ ! -f "$1" ]; do :; done) &
printf 'held output'
exit 0`, "sh", gate}, 1<<20, 20*time.Millisecond)
	if err := os.WriteFile(gate, []byte("release\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("RunLimited blocked for %v", elapsed)
	}
	if err != nil || string(out) != "held output" {
		t.Fatalf("RunLimited = %q, %v; want held output without an error", out, err)
	}
	if !strings.Contains(logs.String(), "sh command output held open by a descendant after exit; closed after 20ms") {
		t.Fatalf("missing bounded-output log: %q", logs.String())
	}
}

func TestCommandErrorKeepsPrivateLogAndTypedExitForEveryTool(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\nprintf 'root=/private/provider.json\\n' >&2\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	var logs bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	_, err := (execRunner{}).Run(context.Background(), dir, []string{"gh", "api", "user"})
	var coded *exitcode.ExitCodeError
	if !errors.As(err, &coded) || coded.Code != 7 {
		t.Fatalf("command error = %T %v", err, err)
	}
	if got := board.PublicCommandDetail("gh api graphql failed", err); got != "gh api graphql failed (exit 7)" {
		t.Fatalf("public detail = %q", got)
	}
	if !strings.Contains(logs.String(), "root=/private/provider.json") {
		t.Fatalf("private command log lost the raw cause: %q", logs.String())
	}
}
