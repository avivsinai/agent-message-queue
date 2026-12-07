package main

import (
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunUpEnsureUsesTheInstalledProgramPath(t *testing.T) {
	dir := t.TempDir()
	// StableBinary excludes temporary Go builds, not an explicitly supplied
	// installed image. A scratch HOME gives this image a durable test path.
	t.Setenv("HOME", dir)
	t.Setenv("TMPDIR", filepath.Join(dir, "scratch"))
	installed := filepath.Join(dir, "Applications", "amq-bridge")
	if err := os.MkdirAll(filepath.Dir(installed), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, []byte("not a runnable image; ensure only resolves it"), 0o700); err != nil {
		t.Fatal(err)
	}
	previousArgs := os.Args
	previousOut, previousErr := os.Stdout, os.Stderr
	os.Args = []string{installed}
	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	rErr, wErr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = wOut, wErr
	t.Cleanup(func() {
		os.Args, os.Stdout, os.Stderr = previousArgs, previousOut, previousErr
		_ = rOut.Close()
		_ = rErr.Close()
	})
	t.Setenv("PATH", filepath.Dir(installed))
	err = runUp([]string{"--ensure", "--root", filepath.Join(dir, "root")})
	_ = wOut.Close()
	_ = wErr.Close()
	os.Args, os.Stdout, os.Stderr = previousArgs, previousOut, previousErr
	if err != nil {
		t.Fatal(err)
	}
	out, readErr := io.ReadAll(rOut)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !strings.Contains(string(out), "<string>"+installed+"</string>") {
		t.Fatalf("ensure output does not name installed path %q: %s", installed, out)
	}
}

func TestUpAcceptsNoSelfUpgradeThroughFlagParsing(t *testing.T) {
	if err := runUp([]string{"--no-self-upgrade", "--help"}); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("runUp --no-self-upgrade --help = %v, want help", err)
	}
}
