package cli

import (
	"strings"
	"testing"
)

// Regression: init --add named a remedy that could not initialize an existing
// session whose config was missing.
func TestInitAddMissingConfigNamesNormalInitCommand(t *testing.T) {
	root := t.TempDir()
	err := runInit([]string{"--root", root, "--agents", "floor,codex", "--add"})
	if err == nil {
		t.Fatal("init --add succeeded without a config")
	}
	want := "amq init --root " + shellQuotePosix(root) + " --agents floor,codex"
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %q, want working remedy %q", err, want)
	}
	if strings.Contains(err.Error(), "without --add") {
		t.Fatalf("error retains the ambiguous remedy: %q", err)
	}
}
