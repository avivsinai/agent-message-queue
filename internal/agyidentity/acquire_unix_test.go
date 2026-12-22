//go:build unix

package agyidentity

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func acquireTestFixture(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "agy-acquire")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAcquireStopsAndReapsProviderStillRunningAfterInit(t *testing.T) {
	// Codex n07j finding 1: an expected stop is not a provider error.
	exe := acquireTestFixture(t, `printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
sleep 5
`)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	event, err := Acquire(ctx, exe, t.TempDir(), nil)
	if err != nil || event.ConversationID != "034db48d-88f0-42cb-9a5d-23224a12bb3b" {
		t.Fatalf("Acquire() = %#v, %v", event, err)
	}
}

func TestAcquireDoesNotWaitOnDescendantHoldingStdout(t *testing.T) {
	// Codex n07j finding 2: WaitDelay does not cancel synchronous StdoutPipe.
	exe := acquireTestFixture(t, `trap '' TERM
sleep 30 &
printf '%s\n' '{"event":"user","conversation_id":"not-identity"}'
sleep 30 &
wait
`)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := Acquire(ctx, exe, t.TempDir(), nil)
	if err == nil || time.Since(start) > 20*time.Second {
		t.Fatalf("Acquire() = %v, elapsed %v", err, time.Since(start))
	}
}

func TestAcquireAllowsCallerHandshakeDeadline(t *testing.T) {
	// Codex review 2: cleanup's clock starts after identity, not after spawn.
	exe := acquireTestFixture(t, `sleep 1.4
printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
exec sleep 5
`)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := Acquire(ctx, exe, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestAcquireRejectsIndependentNonzeroExit(t *testing.T) {
	// Codex review 2: observed identity never masks a natural exit 23.
	exe := acquireTestFixture(t, `printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
exit 23
`)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := Acquire(ctx, exe, t.TempDir(), nil); err == nil {
		t.Fatal("wanted provider exit refusal")
	}
}

func TestAcquireMultiframeInitHasNoDisconnectedSink(t *testing.T) {
	// Codex n07j-r3: nine pre-init events must not stop a host-free acquire.
	exe := acquireTestFixture(t, `i=0
while [ "$i" -lt 9 ]; do printf '%s\n' '{"event":"notice"}'; i=$((i + 1)); done
printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
`)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	e, err := Acquire(ctx, exe, t.TempDir(), nil)
	if err != nil || e.ConversationID == "" {
		t.Fatalf("Acquire = %v, %v", e, err)
	}
}

func TestAcquireRefusesExitedWrapperWithOwnedDescendant(t *testing.T) {
	// Codex n07j-r3: a wrapper exit 23 stays fatal despite its live helper.
	exe := acquireTestFixture(t, `(
sleep .20
printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
exec sleep 2
) &
exit 23
`)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if e, err := Acquire(ctx, exe, t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "provider agy identity acquisition exited") {
		t.Fatalf("wanted wrapper exit refusal; event=%#v, error=%v", e, err)
	}
}

func TestAcquireRejectsIndependentProviderSIGKILLBeforeStop(t *testing.T) {
	// Codex r6: a provider's own kill cannot substitute for our authorized stop.
	exe := acquireTestFixture(t, `printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
kill -KILL "$$"
`)
	probeDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(probeDir, "ps"), []byte("#!/bin/sh\n/bin/sleep 0.10\nexec /bin/ps \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", probeDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	if got, err := Acquire(ctx, exe, t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "provider agy identity acquisition exited") {
		t.Fatalf("acquisition accepted independently killed provider; id=%q, error=%v", got.ConversationID, err)
	}
}
