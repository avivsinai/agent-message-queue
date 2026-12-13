//go:build unix

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

// Review found a retry duplicated the first delivery when a later route was paused.
func TestEventsAdmitBatchBeforeDelivery(t *testing.T) {
	project := t.TempDir()
	src, other := filepath.Join(project, ".agent-mail"), t.TempDir()
	for _, root := range []string{src, other} {
		if err := fsq.EnsureRootDirs(root); err != nil {
			t.Fatal(err)
		}
	}
	config, err := json.Marshal(map[string]any{"root": ".agent-mail", "project": "home", "peers": map[string]string{"peer": other}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".amqrc"), config, 0600); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.SlotAdd(other, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(other); err != nil {
		t.Fatal(err)
	}
	mail := &EventsMailSink{Root: src, From: "events"}
	deliver := mail.NewEventsDelivery("example", []manifest.EventSubscription{{To: []string{"bob", "alice@peer"}}})
	batch := linkio.EventsBatch{Events: []linkio.EventItem{{Seq: 7, EventID: "x", Source: "chat"}}}
	if err := deliver(context.Background(), batch); err == nil || !strings.Contains(err.Error(), "ZAP_GATE_CLOSED") {
		t.Fatalf("paused destination: %v", err)
	}
	if _, err := os.Stat(fsq.AgentBase(src, "bob")); !os.IsNotExist(err) {
		t.Fatal("first delivery committed before the paused route was admitted")
	}
	if err := zapgate.Resume(other); err != nil {
		t.Fatal(err)
	}
	if err := deliver(context.Background(), batch); err != nil {
		t.Fatal(err)
	}
	readOnlyMail(t, src, "bob")
	readOnlyMail(t, other, "alice")
}
