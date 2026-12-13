//go:build darwin || linux

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTeamBoardBuildHonorsParentDeadline(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\nsleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, output, err := buildTeamBoardCLI(ctx, t)
	if err == nil || !strings.Contains(err.Error(), "build board CLI") || !strings.Contains(err.Error(), context.DeadlineExceeded.Error()) {
		t.Fatalf("buildTeamBoardCLI error = %v, output %s; want named deadline", err, output)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("build returned after %s, beyond the bounded diagnostic window", elapsed)
	}
}
