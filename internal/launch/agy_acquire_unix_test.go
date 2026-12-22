//go:build unix

package launch

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func agyAcquireTestFixture(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "agy-acquire")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAgyAcquireStopsAndReapsProviderStillRunningAfterInit(t *testing.T) {
	// Codex n07j finding 1: an expected stop is not a provider error.
	exe := agyAcquireTestFixture(t, `printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
sleep 5
`)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	event, err := agyAcquire(ctx, exe, t.TempDir(), nil)
	if err != nil || event.ConversationID != "034db48d-88f0-42cb-9a5d-23224a12bb3b" {
		t.Fatalf("agyAcquire() = %#v, %v", event, err)
	}
}

func TestAgyAcquireDoesNotWaitOnDescendantHoldingStdout(t *testing.T) {
	// Codex n07j finding 2: WaitDelay does not cancel synchronous StdoutPipe.
	exe := agyAcquireTestFixture(t, `trap '' TERM
sleep 30 &
printf '%s\n' '{"event":"user","conversation_id":"not-identity"}'
sleep 30 &
wait
`)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := agyAcquire(ctx, exe, t.TempDir(), nil)
	if err == nil || time.Since(start) > 4*time.Second {
		t.Fatalf("agyAcquire() = %v, elapsed %v", err, time.Since(start))
	}
}

func TestAgyAcquireAllowsCallerHandshakeDeadline(t *testing.T) {
	// Codex review 2: cleanup's clock starts after identity, not after spawn.
	exe := agyAcquireTestFixture(t, `sleep 1.4
printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
exec sleep 5
`)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := agyAcquire(ctx, exe, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestAgyAcquireRejectsIndependentNonzeroExit(t *testing.T) {
	// Codex review 2: observed identity never masks a natural exit 23.
	exe := agyAcquireTestFixture(t, `printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
exit 23
`)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := agyAcquire(ctx, exe, t.TempDir(), nil); err == nil {
		t.Fatal("wanted provider exit refusal")
	}
}

func TestAgyAcquireMultiframeInitHasNoDisconnectedSink(t *testing.T) {
	// Codex n07j-r3: nine pre-init events must not stop a host-free acquire.
	exe := agyAcquireTestFixture(t, `i=0
while [ "$i" -lt 9 ]; do printf '%s\n' '{"event":"notice"}'; i=$((i + 1)); done
printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	e, err := agyAcquire(ctx, exe, t.TempDir(), nil)
	if err != nil || e.ConversationID == "" {
		t.Fatalf("agyAcquire = %v, %v", e, err)
	}
}

func TestAgyAcquireRefusesExitedWrapperWithOwnedDescendant(t *testing.T) {
	// Codex n07j-r3: a wrapper exit 23 stays fatal despite its live helper.
	exe := agyAcquireTestFixture(t, `(
sleep .20
printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
exec sleep 2
) &
exit 23
`)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if e, err := agyAcquire(ctx, exe, t.TempDir(), nil); err == nil {
		t.Fatalf("wanted wrapper exit refusal; event=%#v", e)
	}
}

func TestAgyAcquireRejectsIndependentProviderSIGKILLBeforeStop(t *testing.T) {
	// Codex r6: a provider's own kill cannot substitute for our authorized stop.
	exe := agyAcquireTestFixture(t, `printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
kill -KILL "$$"
`)
	probeDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(probeDir, "ps"), []byte("#!/bin/sh\n/bin/sleep 0.10\nexec /bin/ps \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", probeDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if got, err := agyAcquire(ctx, exe, t.TempDir(), nil); err == nil {
		t.Fatalf("acquisition accepted independently killed provider; id=%q", got.ConversationID)
	}
}

func TestAgyAcquireDeadlineNamesConversationHandshake(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nprintf '\nAuthentication required\nsecond-line must not be kept\n' >&2\nexec /bin/sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	// The n07j live run on 2026-11-30 omitted AGY_ADC_AUTH and expired before
	// the provider's init. Keep the refused pane actionable on this real path.
	var pane bytes.Buffer
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_, err := agyAcquire(ctx, executable, t.TempDir(), &pane)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("agyAcquire error = %v", err)
	}
	err = agyAcquisitionDeadlineError(15*time.Second, agyWaitingForConversation(err))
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
		if got := readAgyProviderStderr(strings.NewReader(input)); got != want {
			t.Errorf("bounded first diagnostic = %q, want %q", got, want)
		}
	}

	// Codex's gate reproduction at 6f3049ec: a completed first diagnostic
	// must not stop stderr draining before provider init.
	exe := agyAcquireTestFixture(t, `printf '%s\n' 'Startup notice' >&2
/usr/bin/head -c 524288 /dev/zero >&2
printf '%s\n' '{"event":"init","conversation_id":"034db48d-88f0-42cb-9a5d-23224a12bb3b"}'
exec /bin/sleep 30`)
	ctx2, cancel2 := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel2()
	result, initErr := agyAcquire(ctx2, exe, t.TempDir(), nil)
	if initErr != nil || result.ConversationID != "034db48d-88f0-42cb-9a5d-23224a12bb3b" {
		t.Fatalf("stderr backpressure blocked init: %#v, %v", result, initErr)
	}

	// Codex a0c10fa3 post-stream proof: an observed valid init cannot be
	// expelled by a separate independent cleanup clock crossing the deadline.
	id := "034db48d-88f0-42cb-9a5d-23224a12bb3b"
	exe = agyAcquireTestFixture(t, `printf '%s\n' '{"event":"init","conversation_id":"`+id+`"}'
exec /bin/sleep 3`)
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
	ctx3, cancel3 := context.WithTimeout(t.Context(), 800*time.Millisecond)
	defer cancel3()
	deadline, _ := ctx3.Deadline()
	got, stopErr := agyAcquire(ctx3, exe, t.TempDir(), nil)
	info, markerErr := os.Stat(marker)
	if markerErr != nil || !info.ModTime().Before(deadline) {
		t.Fatalf("no pre-deadline cleanup entry: %v, %v", info, markerErr)
	}
	if stopErr != nil || got.ConversationID != id {
		t.Fatalf("completed init discarded during cleanup: %#v, %v", got, stopErr)
	}
}
