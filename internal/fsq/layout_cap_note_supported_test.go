//go:build darwin || linux

package fsq

import "testing"

// Bead agent-message-queue-20rf (F1): where the 0700 audit runs, the inspected
// mailbox inventory carries no "did not run" note. Exercises the real
// InspectMailboxLayout, not an internal boolean.
func TestInspectMailboxLayoutAuditNoteEmptyWhenAuditRuns(t *testing.T) {
	root := openMailboxLayoutTestRoot(t, mailboxLayoutTestRoot(t, "audit-note"))
	inventory, err := InspectMailboxLayout(root)
	if err != nil {
		t.Fatalf("InspectMailboxLayout: %v", err)
	}
	if inventory.AuditNote != "" {
		t.Fatalf("inventory.AuditNote = %q, want empty on darwin/linux", inventory.AuditNote)
	}
}
