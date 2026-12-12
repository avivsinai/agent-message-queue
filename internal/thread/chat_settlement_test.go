package thread

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestValidChatSettlement(t *testing.T) {
	now := time.Now().UTC()
	opener := &Entry{ID: "question", From: "alpha", To: []string{HumanHandle}, Kind: format.KindQuestion,
		RawTime: now, Occurrences: []Occurrence{{Agent: "alpha", Dir: fsq.MailboxOutboxSent}}}
	chat := &Entry{ID: "chat", From: HumanHandle, To: []string{"alpha"}, Kind: format.KindStatus,
		RawTime: now.Add(time.Second), Occurrences: []Occurrence{{Agent: HumanHandle, Dir: fsq.MailboxOutboxSent}}}
	tests := []struct {
		name   string
		mutate func(*Entry, *Entry)
		want   bool
	}{
		{name: "newer owner message", want: true},
		{name: "older owner message", mutate: func(_, msg *Entry) { msg.RawTime = now }, want: false},
		{name: "not a question", mutate: func(op, _ *Entry) { op.Kind = format.KindTodo }, want: false},
		{name: "not owed to owner", mutate: func(op, _ *Entry) { op.To = []string{"beta"} }, want: false},
		{name: "not addressed to requester", mutate: func(_, msg *Entry) { msg.To = []string{"beta"} }, want: false},
		{name: "inbox copy cannot claim owner", mutate: func(_, msg *Entry) {
			msg.Occurrences = []Occurrence{{Agent: "alpha", Dir: fsq.MailboxInboxNew}}
		}, want: false},
		{name: "agent outbox cannot claim owner", mutate: func(_, msg *Entry) {
			msg.Occurrences = []Occurrence{{Agent: "alpha", Dir: fsq.MailboxOutboxSent}}
		}, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			op, msg := *opener, *chat
			op.Occurrences, msg.Occurrences = append([]Occurrence(nil), opener.Occurrences...), append([]Occurrence(nil), chat.Occurrences...)
			if test.mutate != nil {
				test.mutate(&op, &msg)
			}
			if got := ValidChatSettlement(&op, &msg); got != test.want {
				t.Fatalf("ValidChatSettlement() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestReadOwnerChatMessage(t *testing.T) {
	tests := []struct {
		name      string
		roots     int
		from, raw string
		wantErr   bool
	}{
		{name: "owner outbox", roots: 1},
		{name: "missing", roots: 1, raw: "missing", wantErr: true},
		{name: "wrong sender", roots: 1, from: "alpha", wantErr: true},
		{name: "unreadable", roots: 1, raw: "{", wantErr: true},
		{name: "ambiguous roots", roots: 2, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var roots []ScanRoot
			for i := 0; i < test.roots; i++ {
				root := t.TempDir()
				roots = append(roots, ScanRoot{Root: root})
				if test.raw == "missing" {
					continue
				}
				if err := fsq.EnsureAgentDirs(root, HumanHandle); err != nil {
					t.Fatal(err)
				}
				raw := test.raw
				if raw == "" {
					from := test.from
					if from == "" {
						from = HumanHandle
					}
					message, err := (format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "chat", From: from,
						To: []string{"alpha"}, Thread: "chat", Kind: format.KindStatus, Created: time.Now().UTC().Format(time.RFC3339Nano)}}).Marshal()
					if err != nil {
						t.Fatal(err)
					}
					raw = string(message)
				}
				if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root, HumanHandle), "chat.md"), []byte(raw), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			entry, err := ReadOwnerChatMessage(roots, "chat")
			if (err != nil) != test.wantErr {
				t.Fatalf("ReadOwnerChatMessage() error = %v, wantErr %t", err, test.wantErr)
			}
			if !test.wantErr && (entry.ID != "chat" || len(entry.Occurrences) != 1 || entry.Occurrences[0].Dir != fsq.MailboxOutboxSent) {
				t.Fatalf("owner entry = %+v", entry)
			}
		})
	}
}

func TestChatSettlementIDRequiresOwnerMarker(t *testing.T) {
	marker := &Entry{From: HumanHandle, Kind: format.KindDecision, Labels: []string{SettledThrough},
		Context:     map[string]any{SettledForContextKey: "alpha", SettledInChat: "chat"},
		Occurrences: []Occurrence{{Agent: HumanHandle, Dir: fsq.MailboxOutboxSent}}}
	if id, ok := ChatSettlementID(marker); !ok || id != "chat" {
		t.Fatalf("ChatSettlementID() = %q, %t", id, ok)
	}
	marker.Occurrences[0].Agent = "alpha"
	if _, ok := ChatSettlementID(marker); ok {
		t.Fatal("agent-written marker claimed owner chat settlement")
	}
}
