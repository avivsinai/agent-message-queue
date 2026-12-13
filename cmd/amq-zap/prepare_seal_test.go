//go:build darwin || linux

package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
)

func TestVerifyParkedRootSealRefusesChangedPortableEntry(t *testing.T) {
	one, err := (format.Message{Header: format.Header{ID: "one", From: "alice", To: []string{"bob"}, Thread: "work/test", Created: "2026-01-01T00:00:00Z"}, Body: "one"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	sealed, _, err := zapstate.Read(bytes.NewReader(buildRootArchive(t, "proj", "aabbccddeeff00112233445566778899", map[string][]byte{"agents/alice/outbox/sent/one.md": one})), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyParkedRootSeal(sealed, sealed); err != nil {
		t.Fatal(err)
	}
	changed := *sealed
	changed.Entries = append([]zapstate.Entry(nil), sealed.Entries...)
	changed.Entries[0].SHA256 = strings.Repeat("0", 64)
	if err := verifyParkedRootSeal(&changed, sealed); err == nil || !strings.Contains(err.Error(), "PARKED_DIVERGED") {
		t.Fatalf("changed parked entry error = %v", err)
	}
}
