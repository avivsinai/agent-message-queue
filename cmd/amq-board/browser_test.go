package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const openTestToken = "0123456789abcdef0123456789abcdef"

func openTestRecord(t *testing.T, storeDir string, pid int) serveRecord {
	t.Helper()
	start := processStart(pid)
	if start == "" {
		t.Skip("process-start identity is unavailable")
	}
	return serveRecord{
		URL: "http://127.0.0.1:4242", Token: openTestToken,
		PID: pid, ProcessStart: start, StoreDigest: storeDigest(storeDir), StartedAt: time.Now(),
	}
}

func writeOpenTestRecord(t *testing.T, storeDir string) serveRecord {
	t.Helper()
	record := openTestRecord(t, storeDir, os.Getpid())
	if err := writeServeFile(record); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestRunBoardScriptUsesRealStdinAndNoTokenArgv(t *testing.T) {
	dir := t.TempDir()
	argvPath := filepath.Join(dir, "argv")
	stdinPath := filepath.Join(dir, "stdin")
	t.Setenv("FAKE_ARGV", argvPath)
	t.Setenv("FAKE_STDIN", stdinPath)
	program := filepath.Join(dir, "fake-browser")
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$FAKE_ARGV\"\ncat > \"$FAKE_STDIN\"\n"
	if err := os.WriteFile(program, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := runBoardScript(t.Context(), []string{program, "fixed-arg"}, openTestToken); err != nil {
		t.Fatal(err)
	}
	argv, err := os.ReadFile(argvPath)
	if err != nil || strings.TrimSpace(string(argv)) != "fixed-arg" || strings.Contains(string(argv), openTestToken) {
		t.Fatalf("real argv = %q, err = %v", argv, err)
	}
	stdin, err := os.ReadFile(stdinPath)
	if err != nil || string(stdin) != openTestToken {
		t.Fatalf("real stdin = %q, err = %v", stdin, err)
	}
}

func TestRunBoardScriptDropsTokenBearingOutput(t *testing.T) {
	program := filepath.Join(t.TempDir(), "fake-browser")
	body := "#!/bin/sh\ntee /dev/stderr\nexit 1\n"
	if err := os.WriteFile(program, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	var runErr error
	stdout, stderr := captureTestOutput(t, func() {
		runErr = runBoardScript(t.Context(), []string{program}, openTestToken)
	})
	if runErr == nil {
		t.Fatal("fake browser failure returned nil")
	}
	for name, output := range map[string]string{"stdout": stdout, "stderr": stderr, "error": runErr.Error()} {
		if strings.Contains(output, openTestToken) {
			t.Errorf("%s contains the token URL: %q", name, output)
		}
	}
}

func TestRunBoardBrowserScriptLimitsEachAttemptToFiveSeconds(t *testing.T) {
	var deadline time.Time
	if err := runBoardBrowserScript(t.Context(), func(ctx context.Context, _ []string, _ string) error {
		var ok bool
		deadline, ok = ctx.Deadline()
		if !ok {
			t.Fatal("browser attempt has no deadline")
		}
		return nil
	}, "script"); err != nil {
		t.Fatal(err)
	}
	limit := time.Until(deadline)
	if limit < 5*time.Second-100*time.Millisecond || limit > 5*time.Second {
		t.Fatalf("browser attempt limit = %v, want 5s", limit)
	}
}

func TestOpenPopupBoardUsesStdin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	storeDir := filepath.Join(t.TempDir(), "store")
	writeOpenTestRecord(t, storeDir)
	calls := 0
	err := openPopupBoard(context.Background(), storeDir, func(ctx context.Context, argv []string, script string) error {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Error("popup browser attempt has no timeout")
		}
		if !slices.Equal(argv, []string{"/usr/bin/osascript", "-"}) {
			t.Errorf("popup argv = %q", argv)
		}
		for _, arg := range argv {
			if strings.Contains(arg, openTestToken) {
				t.Errorf("popup token reached argv %q", arg)
			}
		}
		if !strings.Contains(script, openTestToken) || strings.Contains(script, "Google Chrome") {
			t.Errorf("popup default-browser script = %q", script)
		}
		return nil
	})
	if err != nil || calls != 1 {
		t.Fatalf("popup open: calls = %d, err = %v", calls, err)
	}
}
