package codex

import "testing"

// agent-message-queue-ogfz: an approval remains live through its owner
// response and durable resolution; resolved history does not block refresh.
func TestBusyReportsApprovalUntilResolution(t *testing.T) {
	component := &Attachment{}
	if busy, text := component.Busy(); busy || text != "" {
		t.Fatalf("no live approval Busy() = %t, %q", busy, text)
	}
	component.dialogs = map[string]*openDialog{
		"request": {},
	}
	if busy, text := component.Busy(); !busy || text != "an approval waiting for its response and resolution" {
		t.Fatalf("live approval Busy() = %t, %q", busy, text)
	}
	delete(component.dialogs, "request")
	if busy, text := component.Busy(); busy || text != "" {
		t.Fatalf("resolved approval Busy() = %t, %q", busy, text)
	}
}
