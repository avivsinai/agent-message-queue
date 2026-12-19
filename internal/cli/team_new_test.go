package cli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestTeamBoardCompanionAtRequiresSibling(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	dir := t.TempDir()
	amq := filepath.Join(dir, "amq")
	if err := os.WriteFile(amq, []byte("fake"), 0o700); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	t.Setenv("PATH", other)
	if err := os.WriteFile(filepath.Join(other, "amq-board"), []byte("not a sibling"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := teamBoardCompanionAt(amq); err == nil {
		t.Fatal("PATH fallback was accepted")
	}
	board := filepath.Join(dir, "amq-board")
	if err := os.WriteFile(board, []byte("fake"), 0o700); err != nil {
		t.Fatal(err)
	}
	path, err := teamBoardCompanionAt(amq)
	if err != nil || path != board {
		t.Fatalf("companion path = %q, err=%v", path, err)
	}
}

func TestTeamBoardCompanionVersionMustMatch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	previous := cliVersion
	cliVersion = "v1.2.3"
	t.Cleanup(func() { cliVersion = previous })
	board := filepath.Join(t.TempDir(), "amq-board")
	if err := os.WriteFile(board, []byte("#!/bin/sh\nprintf '%s\\n' '1.2.3'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := validateTeamBoardCompanionVersion(context.Background(), board); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(board, []byte("#!/bin/sh\nprintf '%s\\n' '1.2.4'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := validateTeamBoardCompanionVersion(context.Background(), board); err == nil {
		t.Fatal("mismatched companion version was accepted")
	}
}
