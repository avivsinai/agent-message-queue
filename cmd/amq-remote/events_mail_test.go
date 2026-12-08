package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/linkio"
	"github.com/avivsinai/agent-message-queue/internal/remote/manifest"
)

// TestEventsMail_HappyPathJob: the design's PR 1 acceptance — one batch
// frame produces one ada-events mail in the configured seat's inbox, with
// the fixed injection preamble, kind=event, label=untrusted-data, notify
// default wake (passive is the opt-in alternative). Cursor persisted
// (asserted via the linkio sink test).
func TestEventsMail_HappyPathWritesUntrustedMail(t *testing.T) {
	root := t.TempDir()
	sink := &EventsMailSink{
		Root: root,
		From: "amq-remote",
		Now:  func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) },
	}
	subs := []manifest.EventSubscription{
		{To: []string{"claude"}, Sources: []string{"slack"}, Notify: manifest.EventNotifyPassive},
		{To: []string{"amit"}, Sources: []string{"gmail"}},
	}
	deliver := sink.NewEventsDelivery("ada", subs)
	batch := linkio.EventsBatch{
		Events: []linkio.EventItem{
			{
				Seq:         4822,
				EventID:     "1733660123.004200",
				RowID:       "a9f3c1e0",
				Name:        "slack.dm.received",
				Source:      "slack",
				Kind:        "slack.dm.received",
				OccurredAt:  "2026-12-08T12:14:00Z",
				ReceivedAt:  "2026-12-08T12:15:10Z",
				Actor:       "Avi L.",
				Subject:     "Check the release plan",
				Link:        "https://example.test/x",
				Sensitivity: "normal",
			},
			{
				Seq:        4823,
				EventID:    "second@sftp",
				Source:     "gmail",
				Kind:       "gmail.message.received",
				OccurredAt: "2026-12-08T12:14:30Z",
				Actor:      "Someone Else",
				Subject:    "Hi",
			},
		},
		NextCursor: 4823,
	}
	if err := deliver(context.Background(), batch); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	// "claude" gets only the slack event.
	claudeMail := readOnlyMail(t, root, "claude", "ada-events/ada")
	if !strings.Contains(claudeMail, EventMailPreamble) {
		t.Errorf("mail is missing the injection-warning preamble")
	}
	if !strings.Contains(claudeMail, `"kind": "event"`) && !strings.Contains(claudeMail, `"kind":"event"`) {
		t.Errorf("mail kind is not event:\n%s", claudeMail)
	}
	if !strings.Contains(claudeMail, "untrusted-data") {
		t.Errorf("mail is missing the untrusted-data label")
	}
	if !strings.Contains(claudeMail, "Avi L.") || !strings.Contains(claudeMail, "Check the release plan") {
		t.Errorf("mail body does not carry actor/subject:\n%s", claudeMail)
	}
	// "amit" gets only the gmail event.
	amitMail := readOnlyMail(t, root, "amit", "ada-events/ada")
	if !strings.Contains(amitMail, "Someone Else") {
		t.Errorf("amit mail is missing the gmail event:\n%s", amitMail)
	}
}

// readOnlyMail reads the single mail file delivered to a seat's inbox.
func readOnlyMail(t *testing.T, root, seat, _thread string) string {
	t.Helper()
	newDir := fsq.AgentInboxNew(root, seat)
	entries, err := os.ReadDir(newDir)
	if err != nil {
		t.Fatalf("list inbox: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("want exactly one mail in %s inbox, got %d", seat, len(entries))
	}
	data, err := os.ReadFile(filepath.Join(newDir, entries[0].Name()))
	if err != nil {
		t.Fatalf("read mail: %v", err)
	}
	// Verify the mail round-trips through format.ParseMessage.
	m, err := format.ParseMessage(data)
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	if m.Header.Kind != format.KindEvent {
		t.Errorf("Header.Kind = %q, want %q", m.Header.Kind, format.KindEvent)
	}
	var sawUntrusted bool
	for _, l := range m.Header.Labels {
		if l == EventLabel {
			sawUntrusted = true
		}
	}
	if !sawUntrusted {
		t.Errorf("Labels = %v, must include %q", m.Header.Labels, EventLabel)
	}
	return string(data)
}
