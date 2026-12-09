package main

import (
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunNewParsesFlagsAfterName(t *testing.T) {
	// The documented form puts NAME before its flags. This command reaches
	// repository resolution instead of rejecting those flags as positionals.
	repo := filepath.Join(t.TempDir(), "missing-repo")
	err := runNew([]string{"alpha", "--root", "/mail", "--repo", repo}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), repo) || !strings.Contains(err.Error(), "rev-parse") {
		t.Fatalf("runNew error = %v, want git resolution for %s", err, repo)
	}
}

func TestUsageErrorsExitTwo(t *testing.T) {
	if got := runWithIO([]string{"new", "alpha", "--json"}, io.Discard, io.Discard); got != 2 {
		t.Fatalf("missing-root exit = %d, want 2", got)
	}
}
