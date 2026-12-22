//go:build unix

package agyidentity

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAcquireDeadlineNamesConversationHandshake(t *testing.T) {
	helper, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AMQ_TEST_HELPER", helper)
	t.Setenv("AMQ_TEST_HELPER_LIVE", "1")
	executable := acquireTestFixture(t, `exec "$AMQ_TEST_HELPER" -test.run '^TestAcquireDiagnosticProviderHelper$'`)
	var pane bytes.Buffer
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_, err = Acquire(ctx, executable, t.TempDir(), &pane)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Acquire error = %v", err)
	}
	err = AcquisitionDeadlineError(15*time.Second, WaitingForConversation(err))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("refusal lost its deadline error chain")
	}
	if err.Error() != "Google CLI did not report its conversation within 15s" {
		t.Fatalf("acquisition deadline gives no actionable handshake explanation: %v", err)
	}
	if pane.String() != "Google CLI said: Authentication required\n" {
		t.Fatalf("pane diagnostic = %q", pane.String())
	}
	// Peer review of exact head 794f7a3f reproduced leading-space loss and
	// the multibyte limit boundary with these two direct reader inputs.
	for input, want := range map[string]string{
		strings.Repeat(" ", 600) + "Authentication required": "Authentication required",
		strings.Repeat("a", 199) + "é":                       strings.Repeat("a", 199),
	} {
		if got := readProviderStderr(strings.NewReader(input)); got != want {
			t.Errorf("bounded first diagnostic = %q, want %q", got, want)
		}
	}

	// Codex's gate reproduction at 6f3049ec: a completed first diagnostic
	// must not stop stderr draining before provider init.
	exe := acquireTestFixture(t, `printf '%s\n' 'Startup notice' >&2
/usr/bin/head -c 524288 /dev/zero >&2
printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
exec /bin/sleep 30`)
	ctx2, cancel2 := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel2()
	result, initErr := Acquire(ctx2, exe, t.TempDir(), nil)
	if initErr != nil || result.ConversationID != "034db48d-88f0-42cb-9a5d-23224a12bb3b" {
		t.Fatalf("stderr backpressure blocked init: %#v, %v", result, initErr)
	}

	// Codex a0c10fa3 post-stream proof: an observed valid init cannot be
	// expelled by a separate independent cleanup clock crossing the deadline.
	id := "034db48d-88f0-42cb-9a5d-23224a12bb3b"
	dir := t.TempDir()
	marker := filepath.Join(dir, "entered")
	t.Setenv("AMQ_GATE_PS_ENTERED", marker)
	if writeErr := os.WriteFile(filepath.Join(dir, "ps"), []byte(`#!/bin/sh
: > "$AMQ_GATE_PS_ENTERED"
/bin/sleep 1.2
exec /bin/ps "$@"
`), 0o700); writeErr != nil {
		t.Fatal(writeErr)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Record probe entry before the provider can be reaped. The delayed ps
	// still crosses the acquisition deadline; the assertion is unchanged.
	probe := exec.Command(filepath.Join(dir, "ps"), "-o", "pid=")
	if probeErr := probe.Start(); probeErr != nil {
		t.Fatal(probeErr)
	}
	go func() { _ = probe.Wait() }()
	var info os.FileInfo
	var markerErr error
	for markerDeadline := time.Now().Add(time.Second); time.Now().Before(markerDeadline); {
		info, markerErr = os.Stat(marker)
		if markerErr == nil {
			break
		}
		if !errors.Is(markerErr, os.ErrNotExist) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if markerErr != nil {
		t.Fatal(markerErr)
	}
	exe = acquireTestFixture(t, `printf '%s\n' '{"event":"init","conversation_id":"`+id+`"}'
exec /bin/sleep 3`)
	ctx3, cancel3 := context.WithTimeout(t.Context(), 800*time.Millisecond)
	defer cancel3()
	deadline, _ := ctx3.Deadline()
	got, stopErr := Acquire(ctx3, exe, t.TempDir(), nil)
	if markerErr != nil || !info.ModTime().Before(deadline) {
		t.Fatalf("no pre-deadline cleanup entry: %v, %v", info, markerErr)
	}
	if stopErr != nil || got.ConversationID != id {
		t.Fatalf("completed init discarded during cleanup: %#v, %v", got, stopErr)
	}
}

func TestDrainProviderStderrClosesRetainedWriter(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	defer func() { _ = reader.Close() }()
	if _, err := writer.WriteString("Authentication required\n"); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() { done <- readProviderStderr(reader) }()
	var pane bytes.Buffer
	started := time.Now()
	drainProviderStderr(make(chan string, 1), done, func() { _ = reader.Close() }, &pane)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("drain waited for retained writer: %v", elapsed)
	}
	if pane.String() != "Google CLI said: Authentication required\n" {
		t.Fatalf("pane diagnostic = %q", pane.String())
	}
}

func TestAcquireErrorDoesNotWaitForEscapedStderrDescendant(t *testing.T) {
	// PR #2829 r1: wait for the detached descendant to retain only stderr.
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	provider := acquireTestFixture(t, `printf 'Authentication required\n' >&2
"$AMQ_TEST_HELPER" -test.run '^TestAcquireEscapedProviderHelper$'
while [ ! -e "$AMQ_TEST_HELPER_READY" ]; do /bin/sleep 0.01; done
exit 23`)
	helper, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AMQ_TEST_HELPER", helper)
	t.Setenv("AMQ_TEST_HELPER_LIVE", "1")
	t.Setenv("AMQ_TEST_HELPER_READY", ready)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var pane bytes.Buffer
	started := time.Now()
	_, err = Acquire(ctx, provider, dir, &pane)
	if err == nil {
		t.Fatal("provider exit was accepted")
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("acquisition waited for escaped stderr writer: %v", elapsed)
	}
	if pane.String() != "Google CLI said: Authentication required\n" {
		t.Fatalf("pane diagnostic = %q", pane.String())
	}
}

func TestAcquireEscapedProviderHelper(t *testing.T) {
	if os.Getenv("AMQ_TEST_HELPER_LIVE") != "1" {
		t.Skip("fixture helper")
	}
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		os.Exit(2)
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^TestAcquireEscapedStderrHelper$")
	cmd.Stdout = null
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		os.Exit(3)
	}
	if err := cmd.Process.Release(); err != nil {
		os.Exit(4)
	}
}

func TestAcquireEscapedStderrHelper(t *testing.T) {
	if os.Getenv("AMQ_TEST_HELPER_LIVE") != "1" {
		t.Skip("fixture helper")
	}
	if err := os.WriteFile(os.Getenv("AMQ_TEST_HELPER_READY"), nil, 0o600); err != nil {
		os.Exit(3)
	}
	time.Sleep(2 * time.Second)
}

func TestAcquireDiagnosticProviderHelper(t *testing.T) {
	if os.Getenv("AMQ_TEST_HELPER_LIVE") != "1" {
		t.Skip("fixture helper")
	}
	_, _ = os.Stderr.WriteString("\nAuthentication required\nsecond-line must not be kept\n")
	time.Sleep(30 * time.Second)
}
