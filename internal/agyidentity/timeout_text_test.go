//go:build unix

package agyidentity

import (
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
	err = AcquisitionDeadlineError(15*time.Second, err)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("refusal lost its deadline error chain")
	}
	if err.Error() != "Google CLI did not report its conversation within 15s; it said: Authentication required" {
		t.Fatalf("acquisition deadline gives no actionable handshake explanation: %v", err)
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

}
