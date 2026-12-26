//go:build !darwin

package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// Review finding: a non-macOS install succeeded and captured nothing.
func TestAgyInstallRefusesNonDarwin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	var output bytes.Buffer
	if code := agySubcommand([]string{"install-prompt-hook"}, strings.NewReader(""), &output); code == 0 {
		t.Fatal("non-macOS install succeeded")
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("refused install wrote files: %v, %v", entries, err)
	}
}
