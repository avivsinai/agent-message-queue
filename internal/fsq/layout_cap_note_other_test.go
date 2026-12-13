//go:build !darwin && !linux

package fsq

import "testing"

// Bead agent-message-queue-20rf (F1): on a platform with no Unix permission
// bits the doctor audit must say the mode audit did not run, not report every
// directory as compliant.
func TestMailboxModeAuditNotePresentWhenAuditCannotRun(t *testing.T) {
	want := "mailbox mode audit is not available on this platform"
	if got := MailboxModeAuditNote(); got != want {
		t.Fatalf("MailboxModeAuditNote = %q, want %q", got, want)
	}
	if layoutModeAuditSupported {
		t.Fatal("layoutModeAuditSupported = true, want false off darwin/linux")
	}
}
