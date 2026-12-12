//go:build unix

package main

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/linkio"
	"github.com/avivsinai/agent-message-queue/internal/remote/manifest"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Review found the event carrier never admitted the destination queue.
func TestEventCursorCommitsOnlyAfterAdmittedMail(t *testing.T) {
	root := mkTestRoot(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.SlotAdd(root, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(root); err != nil {
		t.Fatal(err)
	}
	mail := &EventsMailSink{Root: root, From: "events"}
	deliver := mail.NewEventsDelivery("example", []manifest.EventSubscription{{To: []string{"bob"}}})
	s, err := linkio.NewEventsSink(t.TempDir(), linkio.EventsSinkConfig{LinkName: "example", Delivery: deliver, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{"schema": linkio.SchemaEventsBatch, "events": []linkio.EventItem{{Seq: 7, EventID: "x", Source: "chat"}}, "next_cursor": 7})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.OnBatch(context.Background(), body); err == nil || s.Cursor() != 0 {
		t.Fatalf("paused cursor=%d err=%v", s.Cursor(), err)
	}
	if _, err := os.Stat(fsq.AgentBase(root, "bob")); !os.IsNotExist(err) {
		t.Fatalf("mailbox changed: %v", err)
	}
	if err := zapgate.Resume(root); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OnBatch(context.Background(), body); err != nil || s.Cursor() != 7 {
		t.Fatalf("resumed cursor=%d err=%v", s.Cursor(), err)
	}
	readOnlyMail(t, root, "bob")
}
