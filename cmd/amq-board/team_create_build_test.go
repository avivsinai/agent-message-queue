//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTeamBoardBuildHonorsParentDeadline(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	t.Cleanup(cancel)
	start := time.Now()
	_, output, err := buildTeamBoardCLI(ctx, t)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("buildTeamBoardCLI error = %v, output %s; want deadline", err, output)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("build returned after %s, beyond the bounded diagnostic window", elapsed)
	}
}
