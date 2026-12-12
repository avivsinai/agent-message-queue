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

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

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
