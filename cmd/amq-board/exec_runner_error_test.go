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
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

// A successful command may leave a background helper holding stdout. The
// board returns the captured prefix and reports that the output is incomplete.
// Maintainer review 19:08Z: forced close must not return a successful prefix.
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
	defer func() { _ = os.WriteFile(gate, []byte("release\n"), 0o600) }()
	type result struct {
		out []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := (execRunner{}).RunLimited(context.Background(), t.TempDir(), []string{"sh", "-c", `(n=0; while [ "$n" -lt 30 ] && [ ! -f "$1" ] && [ -d "${1%/*}" ]; do sleep 1; n=$((n+1)); done) &
printf 'held output'
printf 'drain-warning' >&2
exit 0`, "sh", gate}, 1<<20)
		done <- result{out, err}
	}()
	var out []byte
	var err error
	select {
	case got := <-done:
		out, err = got.out, got.err
	case <-time.After(10 * time.Second):
		t.Fatal("RunLimited did not close output held by a descendant")
	}
	if err == nil || !strings.Contains(err.Error(), "incomplete output") || string(out) != "held output" {
		t.Fatalf("RunLimited = %q, %v; want held output with an incomplete-output error", out, err)
	}
	if !strings.Contains(logs.String(), "sh command output held open by a descendant after exit; closed after 5s") {
		t.Fatalf("missing bounded-output log: %q", logs.String())
	}
}

// Maintainer review 19:08Z: post-exit cancellation preserves the context error.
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
		out, err := (execRunner{}).RunLimited(ctx, dir, []string{"sh", "-c", `(n=0; while [ "$n" -lt 30 ] && [ ! -f "$1" ] && [ -d "${1%/*}" ]; do sleep 1; n=$((n+1)); done) &
printf 'prefix'
printf '%s\n' "$$" > "$2"
exit 0`, "sh", gate, pidFile}, 1<<20)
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

func TestNoGitRepositoryLogsOneCalmNotice(t *testing.T) {
	noGitRepositoryNotice = sync.Once{}
	var logs bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	t.Cleanup(func() {
		noGitRepositoryNotice = sync.Once{}
		log.SetOutput(previous)
		log.SetFlags(flags)
	})

	err := errors.New("git: fatal: not a git repository (or any of the parent directories): .git")
	logPrivateCommandError([]string{"git"}, err)
	logPrivateCommandError([]string{"git"}, err)
	if got := strings.Count(logs.String(), "amq-board: no git repository here; branch and PR facts are off"); got != 1 {
		t.Fatalf("no-repository notices = %d, want 1; log = %q", got, logs.String())
	}
	if strings.Contains(logs.String(), "git failed") {
		t.Fatalf("expected no-repository condition not to look like a crash: %q", logs.String())
	}

	logPrivateCommandError([]string{"git"}, errors.New("git: fatal: bad object HEAD"))
	if !strings.Contains(logs.String(), `amq-board: git failed: "git: fatal: bad object HEAD"`) {
		t.Fatalf("real git error was not preserved: %q", logs.String())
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
