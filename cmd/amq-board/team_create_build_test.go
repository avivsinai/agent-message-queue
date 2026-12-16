//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTeamBoardBuildHonorsParentDeadline(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\nexec sleep 4\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	t.Cleanup(cancel)
	// Reset the shared Once so the deadline-triggered build actually runs.
	boardTestMu.Lock()
	boardTestOnce = sync.Once{}
	boardTestExe, boardTestErr = "", nil
	oldTestDir := amqTestDir
	amqTestDir = t.TempDir()
	boardTestMu.Unlock()
	start := time.Now()
	_, err := collectTeamCreatePublicFaces(ctx, t, teamRealCLIFixture{}, nil, "", "", nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("collect faces error = %v, want deadline", err)
	}
	if !strings.Contains(err.Error(), "collect CLI faces: build board CLI") {
		t.Fatalf("collect faces error = %v, want failed step", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("collect faces returned after %s, beyond the bounded diagnostic window", elapsed)
	}
	// Restore for subsequent tests.
	boardTestMu.Lock()
	boardTestOnce = sync.Once{}
	boardTestExe, boardTestErr = "", nil
	amqTestDir = oldTestDir
	boardTestMu.Unlock()
}
