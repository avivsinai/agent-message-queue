//go:build !darwin && !linux

package fsq

import "testing"

// Bead agent-message-queue-20rf (F1): on a platform with no Unix permission
// bits the inspected mailbox inventory must carry the note that the mode audit
// did not run, not report every directory as compliant. Exercises the real
// InspectMailboxLayout, not an internal boolean.
func TestInspectMailboxLayoutAuditNotePresentWhenAuditCannotRun(t *testing.T) {
	root := openMailboxLayoutTestRoot(t, mailboxLayoutTestRoot(t, "audit-note"))
	inventory, err := InspectMailboxLayout(root)
	if err != nil {
		t.Fatalf("InspectMailboxLayout: %v", err)
	}
	want := "mailbox mode audit is not available on this platform"
	if inventory.AuditNote != want {
		t.Fatalf("inventory.AuditNote = %q, want %q", inventory.AuditNote, want)
	}
}
