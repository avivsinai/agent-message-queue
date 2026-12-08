package main

import (
	"io"
	"strings"
	"testing"
)

func TestRunNewParsesFlagsAfterName(t *testing.T) {
	// The documented form puts NAME before its flags. This command reaches
	// repository resolution instead of rejecting those flags as positionals.
	err := runNew([]string{"alpha", "--root", "/mail", "--repo", "/missing-repo"}, io.Discard)
	if err == nil || strings.Contains(err.Error(), "usage:") {
		t.Fatalf("runNew error = %v, want repository resolution error", err)
	}
}
