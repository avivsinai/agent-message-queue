package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"testing"
)

func TestBoardWatchLockRefusesSecondWatcherUntilRelease(t *testing.T) {
	dir := t.TempDir()
	var output bytes.Buffer
	release, err := startBoardWatchLock(dir, &output)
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
