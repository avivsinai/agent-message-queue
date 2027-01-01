package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBoardWatchLockRefusesSecondWatcherUntilRelease(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	release, err := startBoardWatchLock(missing, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("missing board directory: %v", err)
	}
	release()
	if _, err := os.Lstat(filepath.Join(missing, "watch.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing board lock: %v", err)
	}
	var output bytes.Buffer
	release, err = startBoardWatchLock(dir, &output)
	if err != nil {
		t.Fatal(err)
	}
	second, err := startBoardWatchLock(dir, &output)
	if !errors.Is(err, errBoardWatcherRunning) {
		t.Fatalf("second watcher error: %v", err)
	}
	if second != nil {
		second()
		t.Fatal("second watcher returned a release function")
	}
	want := fmt.Sprintf("another board watcher runs on this board (pid %d); stop it first, or use that one\n", os.Getpid())
	if output.String() != want {
		t.Fatalf("refusal %q, want %q", output.String(), want)
	}
	release()
	output.Reset()
	release, err = startBoardWatchLock(dir, &output)
	if err != nil {
		t.Fatalf("watcher after release: %v", err)
	}
	release()
}

func TestBoardWatchIntentProbeDoesNotWrite(t *testing.T) {
	dir := t.TempDir()
	release, err := startBoardWatchIntentLock(dir, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, refreshRequestDir, "watch-wanted.lock")
	old := time.Unix(100, 0)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if wanted, err := boardWatchWanted(dir); err != nil || !wanted {
		t.Fatalf("held intent: wanted=%t err=%v", wanted, err)
	}
	release()
	if wanted, err := boardWatchWanted(dir); err != nil || wanted {
		t.Fatalf("free intent: wanted=%t err=%v", wanted, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(old) {
		t.Fatalf("probe changed intent time to %s", info.ModTime())
	}
}

func TestBoardWatchIntentLockWaitsThroughProbe(t *testing.T) {
	dir := t.TempDir()
	requests := filepath.Join(dir, refreshRequestDir)
	if err := os.MkdirAll(requests, 0o700); err != nil {
		t.Fatal(err)
	}
	probe, err := startBoardLock(filepath.Join(requests, "watch-wanted.lock"), &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		release func()
		err     error
	}
	acquired := make(chan result, 1)
	go func() {
		release, err := startBoardWatchIntentLock(dir, &bytes.Buffer{})
		acquired <- result{release, err}
	}()
	time.AfterFunc(200*time.Millisecond, probe)
	select {
	case got := <-acquired:
		if got.err != nil {
			t.Fatal(got.err)
		}
		got.release()
	case <-time.After(5 * time.Second):
		t.Fatal("intent lock did not wait through the probe")
	}
}

func TestWaitBoardWatchLockWaitsForRelease(t *testing.T) {
	dir := t.TempDir()
	release, err := startBoardWatchLock(dir, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		release func()
		err     error
	}
	acquired := make(chan result, 1)
	started := time.Now()
	go func() {
		release, err := waitBoardWatchLock(context.Background(), dir, &bytes.Buffer{})
		acquired <- result{release, err}
	}()
	time.AfterFunc(200*time.Millisecond, release)
	select {
	case got := <-acquired:
		if got.err != nil {
			t.Fatal(got.err)
		}
		got.release()
	case <-time.After(5 * time.Second):
		t.Fatal("watch lock wait did not finish")
	}
	if elapsed := time.Since(started); elapsed < 100*time.Millisecond {
		t.Fatalf("watch lock returned immediately: %s", elapsed)
	}
}
