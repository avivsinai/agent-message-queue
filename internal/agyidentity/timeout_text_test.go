//go:build unix

package agyidentity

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

func TestAcquireDeadlineNamesConversationHandshake(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nprintf '\nAuthentication required\nsecond-line must not be kept\n' >&2\nexec /bin/sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	// The n07j live run on 2026-11-30 omitted AGY_ADC_AUTH and expired before
	// the provider's init. Keep the refused pane actionable on this real path.
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_, err := Acquire(ctx, executable, t.TempDir())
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
	var pane bytes.Buffer
	if writeErr := WriteProviderStderrForPane(&pane, err); writeErr != nil || pane.String() != "Google CLI said: Authentication required\n" {
		t.Fatalf("pane diagnostic = %q, %v", pane.String(), writeErr)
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
	result, initErr := Acquire(ctx2, exe, t.TempDir())
	if initErr != nil || result.ConversationID != "034db48d-88f0-42cb-9a5d-23224a12bb3b" {
		t.Fatalf("stderr backpressure blocked init: %#v, %v", result, initErr)
	}

}
