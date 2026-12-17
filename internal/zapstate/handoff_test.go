package zapstate

import (
	"bytes"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

func TestRemoteFilesRefusalNamesHostAndCleanup(t *testing.T) {
	_, err := Classify(Root{Key: "base"}, "agents/alice/remote-files/picture.png", []byte("picture"))
	if err == nil || !strings.Contains(err.Error(), "pictures stay on their host") || !strings.Contains(err.Error(), "amq cleanup --history-older-than") {
		t.Fatalf("remote-files refusal = %v", err)
	}
}

func TestArchiveDigestBindsHandoffAndWaiver(t *testing.T) {
	root := Root{Key: "base", Namespace: "ns", Mailboxes: []string{"alice"}}
	msg, err := (format.Message{Header: format.Header{ID: "note", From: "alice", To: []string{"alice"}, Thread: "work/test", Kind: "status", Labels: []string{"zap-handoff"}}, Body: "next step"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	entry, err := Classify(root, "agents/alice/inbox/cur/note.md", msg)
	if err != nil {
		t.Fatal(err)
	}
	// Review found that one seat name can occur in more than one root.
	child := Root{Key: "session/team", Namespace: "team", Mailboxes: []string{"alice"}}
	m := &Manifest{Schema: Schema, Env: "demo", Incarnation: "local", Roots: []Root{root, child}, Entries: []Entry{entry}}
	var archive bytes.Buffer
	write := func() string {
		archive.Reset()
		hash, err := Write(&archive, m, func(Entry) ([]byte, error) { return msg, nil }, Classify)
		if err != nil {
			t.Fatal(err)
		}
		return hash
	}
	offline := write()
	m.Handoffs = []Handoff{{Seat: "alice", Root: "base", ID: "note"}, {Seat: "alice", Root: child.Key, Waived: true}}
	sealed := write()
	if got, err := Verify(&archive, Classify); err != nil || got != sealed || sealed == offline {
		t.Fatalf("offline %s, sealed %s, verified %s: %v", offline, sealed, got, err)
	}
}
