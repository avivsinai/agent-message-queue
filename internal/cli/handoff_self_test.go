package cli

import (
	"testing"
)

// Bead agent-message-queue-8m79. A self hand-off exits 2, the usage exit,
// because the command takes a reviewer that is not the sender. On main it
// returned a bare errors.New, which mapped to exit 1.
func TestHandoffToSelfIsAUsageError(t *testing.T) {
	root, request := handoffFixture(t)
	_, err := runHandoffAs(t, root, "bob", request, "bob")
	if err == nil {
		t.Fatal("a self hand-off is not refused")
	}
	if got := GetExitCode(err); got != 2 {
		t.Fatalf("self hand-off exit code = %d, want 2 (usage). err=%v", got, err)
	}
}
