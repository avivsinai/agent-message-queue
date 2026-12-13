package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

// A successful command may leave a background helper holding stdout. The
// board returns the captured prefix and reports that the output is incomplete.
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
	if err == nil || !strings.Contains(err.Error(), "incomplete output") || string(out) != "held output" {
		t.Fatalf("RunLimited = %q, %v; want held output with an incomplete-output error", out, err)
	}
	if !strings.Contains(logs.String(), "sh command output held open by a descendant after exit; closed after 20ms") {
		t.Fatalf("missing bounded-output log: %q", logs.String())
	}
}

func TestRunLimitedPostExitCancellationReturnsContextError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	dir := t.TempDir()
	gate, pidFile := filepath.Join(dir, "release"), filepath.Join(dir, "pid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer func() { _ = os.WriteFile(gate, []byte("release\n"), 0o600) }()
	type result struct {
		out []byte
		err error
	}
	results := make(chan result, 1)
	go func() {
		out, err := (execRunner{}).runLimited(ctx, dir, []string{"sh", "-c", `(while [ ! -f "$1" ]; do :; done) &
printf 'prefix'
printf '%s\n' "$$" > "$2"
exit 0`, "sh", gate, pidFile}, 1<<20, successOutputGrace)
		results <- result{out: out, err: err}
	}()
	deadline := time.Now().Add(5 * time.Second)
	pid := 0
	for pid == 0 {
		raw, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		if pid == 0 {
			if time.Now().After(deadline) {
				t.Fatal("the command did not write its pid")
			}
			runtime.Gosched()
		}
	}
	for pidAlive(pid) {
		if time.Now().After(deadline) {
			t.Fatal("the command parent did not exit")
		}
		runtime.Gosched()
	}
	cancel()
	var got result
	select {
	case got = <-results:
	case <-time.After(5 * time.Second):
		t.Fatal("post-exit cancellation did not end the output wait")
	}
	if err := os.WriteFile(gate, []byte("release\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("RunLimited = %q, %v; want context.Canceled", got.out, got.err)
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
