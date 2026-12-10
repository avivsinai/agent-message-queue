package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPeerPairWritesNothingUntilFingerprintIsSet(t *testing.T) {
	called := false
	old := lookAmqBridge
	lookAmqBridge = func() (string, error) {
		called = true
		return "/bin/false", nil
	}
	t.Cleanup(func() { lookAmqBridge = old })

	err := runPeerPair([]string{"--root", t.TempDir(), "amq1:box:host=box generation=1 public=aa;x25519=" + strings.Repeat("ab", 32)})
	if err == nil {
		t.Fatal("peer pair without confirm = nil")
	}
	if !strings.Contains(err.Error(), "confirm-fingerprint") {
		t.Fatalf("error = %v", err)
	}
	if called {
		t.Fatal("looked up amq-bridge before confirm")
	}
}

func TestPeerPairExecsAddThenLine(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "amq-bridge")
	body := "#!/bin/sh\nprintf '%s\\n' \"$0\" \"$@\" >>\"$AMQ_PAIR_LOG\"\nif [ \"$1\" = peer ] && [ \"$2\" = line ]; then printf 'amq1:mac:local\\n'; fi\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "log")
	t.Setenv("AMQ_PAIR_LOG", logPath)
	old := lookAmqBridge
	lookAmqBridge = func() (string, error) { return script, nil }
	t.Cleanup(func() { lookAmqBridge = old })

	fp := strings.Repeat("a", 26)
	line := "amq1:box:host=box generation=1 public=aa;x25519=" + strings.Repeat("ab", 32)
	if err := runPeerPair([]string{"--root", dir, "--confirm-fingerprint", fp, "--allow-in", "codex", line}); err != nil {
		t.Fatalf("runPeerPair: %v", err)
	}
	got, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(got)
	if !strings.Contains(text, "peer\nadd\n") || !strings.Contains(text, "--confirm-fingerprint\n"+fp+"\n") || !strings.Contains(text, "peer\nline\n") {
		t.Fatalf("bridge argv log = %q", text)
	}
}

func TestPeerPairDialOnlyExecsBridgeWithTTYStreams(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "amq-bridge")
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" >\"$AMQ_PAIR_LOG\"\ncat >\"$AMQ_PAIR_STDIN\"\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	logPath, stdinPath := filepath.Join(dir, "log"), filepath.Join(dir, "stdin")
	t.Setenv("AMQ_PAIR_LOG", logPath)
	t.Setenv("AMQ_PAIR_STDIN", stdinPath)
	old := lookAmqBridge
	lookAmqBridge = func() (string, error) { return script, nil }
	defer func() { lookAmqBridge = old }()
	oldStdin := os.Stdin
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("operator answer\n")); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	os.Stdin = reader
	defer func() { os.Stdin = oldStdin; _ = reader.Close() }()
	if err := runPeerPair([]string{"--root", dir, "--dial", "linux", "--allow-in", "codex", "--remote-allow-in", "claude", "--remote-root", "/srv/amq", "--remote-bin", "/opt/amq-bridge", "--", "ssh", "host"}); err != nil {
		t.Fatal(err)
	}
	argv, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(argv)); got != "peer\npair\n--root\n"+dir+"\n--dial\nlinux\n--allow-in\ncodex\n--remote-allow-in\nclaude\n--remote-root\n/srv/amq\n--remote-bin\n/opt/amq-bridge\n--timeout\n1m0s\n--\nssh\nhost" {
		t.Fatalf("argv = %q", got)
	}
	stdin, err := os.ReadFile(stdinPath)
	if err != nil || string(stdin) != "operator answer\n" {
		t.Fatalf("stdin = %q, %v", stdin, err)
	}
}
