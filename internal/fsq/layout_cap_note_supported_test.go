//go:build darwin || linux

package fsq

import "testing"

// Bead agent-message-queue-20rf (F1): where the 0700 audit runs there is no
// "did not run" note.
func TestMailboxModeAuditNoteEmptyWhenAuditRuns(t *testing.T) {
	if got := MailboxModeAuditNote(); got != "" {
		t.Fatalf("MailboxModeAuditNote = %q, want empty on darwin/linux", got)
	}
	if !layoutModeAuditSupported {
		t.Fatal("layoutModeAuditSupported = false, want true on darwin/linux")
	}
}
