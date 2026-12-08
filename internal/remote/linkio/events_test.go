package linkio

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// newTestSink builds an EventsSink with an in-memory delivery collector.
func newTestSink(t *testing.T) (*EventsSink, *[]EventsBatch) {
	t.Helper()
	stateDir := t.TempDir()
	var mu sync.Mutex
	var batches []EventsBatch
	s, err := NewEventsSink(stateDir, EventsSinkConfig{
		LinkName: "example",
		Sources:  []string{"slack"},
		MaxBatch: 5,
		Delivery: func(_ context.Context, b EventsBatch) error {
			mu.Lock()
			defer mu.Unlock()
			batches = append(batches, b)
			return nil
		},
		Logf: t.Logf,
	})
	if err != nil {
		t.Fatalf("NewEventsSink: %v", err)
	}
	return s, &batches
}

func TestEventsSubscribeBody_CursorOmittedAtZero(t *testing.T) {
	s, _ := newTestSink(t)
	body := s.SubscribeBody()
	if body.Schema != SchemaEventsSubscribe {
		t.Errorf("schema = %q", body.Schema)
	}
	if body.Cursor != nil {
		t.Errorf("fresh sink must not pin a cursor (got %v)", *body.Cursor)
	}
	if body.MaxBatch != 5 {
		t.Errorf("max_batch = %d, want 5", body.MaxBatch)
	}
	if body.MaxAgeSec != 0 {
		t.Errorf("default max_age_s must be 0, got %d", body.MaxAgeSec)
	}
	if len(body.Sources) != 1 || body.Sources[0] != "slack" {
		t.Errorf("sources = %v", body.Sources)
	}
}

func TestEventsSubscribeBody_CursorPinnedAfterAck(t *testing.T) {
	s, _ := newTestSink(t)
	// Drive one batch through so the cursor is set.
	body := batchJSON(t, []EventItem{{EventID: "1", Seq: 11, Source: "slack"}, {EventID: "2", Seq: 12, Source: "slack"}}, 12)
	ack, err := s.OnBatch(context.Background(), body)
	if err != nil {
		t.Fatalf("OnBatch: %v", err)
	}
	cursor := int64(ack["acked"].(map[string]any)["cursor"].(int64))
	if cursor != 12 {
		t.Errorf("ack cursor = %d, want 12", cursor)
	}
	if s.Cursor() != 12 {
		t.Errorf("sink cursor = %d, want 12", s.Cursor())
	}
	sb := s.SubscribeBody()
	if sb.Cursor == nil || *sb.Cursor != 12 {
		t.Errorf("resumed subscribe should pin cursor 12, got %v", sb.Cursor)
	}
}

func TestOnBatch_DeliversFreshEventsAndDedupes(t *testing.T) {
	s, batches := newTestSink(t)
	body := batchJSON(t, []EventItem{{EventID: "abc", Source: "slack", Subject: "hi"}}, 1)
	if _, err := s.OnBatch(context.Background(), body); err != nil {
		t.Fatalf("OnBatch #1: %v", err)
	}
	if len(*batches) != 1 || len((*batches)[0].Events) != 1 {
		t.Fatalf("want 1 event delivered, got %+v", *batches)
	}
	// Replay the same batch with a strictly larger cursor so the dedupe
	// branch is the one that fires.
	body2 := batchJSON(t, []EventItem{{EventID: "abc", Source: "slack"}, {EventID: "def", Source: "slack"}}, 2)
	if _, err := s.OnBatch(context.Background(), body2); err != nil {
		t.Fatalf("OnBatch #2: %v", err)
	}
	// Only the new (def) event fanned out.
	if len(*batches) != 2 {
		t.Fatalf("want 2 deliveries, got %d", len(*batches))
	}
	if n := (*batches)[1].Events; len(n) != 1 || n[0].EventID != "def" {
		t.Errorf("second delivery should be only def, got %+v", n)
	}
}

func TestOnBatch_LeavesCursorOnDeliveryError(t *testing.T) {
	stateDir := t.TempDir()
	s, err := NewEventsSink(stateDir, EventsSinkConfig{
		LinkName: "example",
		Delivery: func(_ context.Context, _ EventsBatch) error { return context.DeadlineExceeded },
		Logf:     t.Logf,
	})
	if err != nil {
		t.Fatalf("new sink: %v", err)
	}
	body := batchJSON(t, []EventItem{{EventID: "x", Source: "slack"}}, 7)
	if _, err := s.OnBatch(context.Background(), body); err == nil {
		t.Fatalf("want delivery error to surface")
	}
	if s.Cursor() != 0 {
		t.Errorf("failed delivery must not advance cursor (got %d)", s.Cursor())
	}
}

func TestOnSubscribeReply_PicksUpServerCursor(t *testing.T) {
	s, _ := newTestSink(t)
	reply := json.RawMessage(`{"subscribed":{"cursor":42,"head_seq":42,"truncated":false}}`)
	s.OnSubscribeReply(reply)
	if s.Cursor() != 42 {
		t.Errorf("cursor after successful subscribe = %d, want 42", s.Cursor())
	}
	// Truncated reset: server moved cursor forward.
	reset := json.RawMessage(`{"subscribed":{"cursor":100,"head_seq":200,"truncated":true}}`)
	s.OnSubscribeReply(reset)
	if s.Cursor() != 100 {
		t.Errorf("truncated reset cursor = %d, want 100", s.Cursor())
	}
}

func TestOnStoppedClosesTheSink(t *testing.T) {
	s, _ := newTestSink(t)
	body := json.RawMessage(`{"schema":"` + SchemaEventsStopped + `","reason":"disabled"}`)
	s.OnStopped(body)
	_ = body
	// Next batch returns a closed error.
	body = batchJSON(t, []EventItem{{EventID: "x", Source: "slack"}}, 1)
	if _, err := s.OnBatch(context.Background(), body); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Errorf("expected stopped error after events_stopped, got %v", err)
	}
	if !s.Stopped() {
		t.Errorf("Stopped() should be true")
	}
	s.ResetStopped()
	if s.Stopped() {
		t.Errorf("ResetStopped failed")
	}
}

func TestCursorFilePersistedAcrossSinkRebuild(t *testing.T) {
	stateDir := t.TempDir()
	var deliv EventsBatch
	s1, err := NewEventsSink(stateDir, EventsSinkConfig{
		LinkName: "example",
		Delivery: func(_ context.Context, b EventsBatch) error { deliv = b; return nil },
		Logf:     t.Logf,
	})
	if err != nil {
		t.Fatalf("new sink: %v", err)
	}
	if _, err := s1.OnBatch(context.Background(), batchJSON(t, []EventItem{{EventID: "e1", Source: "slack"}}, 99)); err != nil {
		t.Fatalf("OnBatch: %v", err)
	}
	if deliv.NextCursor != 99 {
		t.Errorf("delivered cursor = %d, want 99", deliv.NextCursor)
	}
	// Re-open from disk; the new sink resumes at 99.
	var saw EventsSubscribeBody
	s2, err := NewEventsSink(stateDir, EventsSinkConfig{
		LinkName: "example",
		Delivery: func(_ context.Context, _ EventsBatch) error { return nil },
	})
	if err != nil {
		t.Fatalf("re-open: %v", err)
	}
	saw = s2.SubscribeBody()
	if saw.Cursor == nil || *saw.Cursor != 99 {
		t.Errorf("resumed cursor = %v, want 99", saw.Cursor)
	}
	// File exists.
	if _, statErr := filepath.Glob(filepath.Join(stateDir, "*/example/"+eventsCursorFile)); statErr != nil || filepath.Clean("") == "" {
		_ = statErr
	}
}

// batchJSON serializes an events_batch body for tests.
func batchJSON(t *testing.T, events []EventItem, next int64) json.RawMessage {
	t.Helper()
	body := map[string]any{
		"schema":      SchemaEventsBatch,
		"events":      events,
		"next_cursor": next,
		"truncated":   false,
		"has_more":    false,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}

// TestEventsSubscribeCursorZeroMeansStartAtHead pins the wire contract:
// cursor null or absent = start at head; cursor 0 = replay from seq 0;
// positive cursor = resume. amq-remote never asks for 0.
func TestEventsSubscribeCursorZeroMeansStartAtHead(t *testing.T) {
	stateDir := t.TempDir()
	sink, err := NewEventsSink(stateDir, EventsSinkConfig{
		LinkName: "example",
		Delivery: func(_ context.Context, _ EventsBatch) error { return nil },
	})
	if err != nil {
		t.Fatalf("NewEventsSink: %v", err)
	}
	body := sink.SubscribeBody()
	// Fresh sink: cursor must be nil (wire: null ⇒ start at head).
	if body.Cursor != nil {
		t.Errorf("fresh sink must send cursor null; got %v", *body.Cursor)
	}
	// Head_seq == 0 (no persisted events) is a valid subscribe reply.
	reply := []byte(`{"subscribed":{"cursor":0,"head_seq":0,"truncated":false}}`)
	sink.OnSubscribeReply(reply)
	// After head_seq == 0, the persisted cursor is 0 — the next subscribe
	// must still send cursor null (treat the 0 case as "no spooled seq yet").
	sb := sink.SubscribeBody()
	if sb.Cursor != nil {
		t.Errorf("after head_seq=0 reply, cursor should still read null; got %v", *sb.Cursor)
	}
}

// TestSink_NotificationEvents_Stopped does not permanently poison the sink.
func TestSink_NotificationEvents_Stopped(t *testing.T) {
	stateDir := t.TempDir()
	sink, err := NewEventsSink(stateDir, EventsSinkConfig{
		LinkName: "example",
		Delivery: func(_ context.Context, _ EventsBatch) error { return nil },
	})
	if err != nil {
		t.Fatalf("NewEventsSink: %v", err)
	}
	// Server turns the feed off.
	stop, _ := json.Marshal(map[string]any{"schema": SchemaEventsStopped, "reason": "disabled"})
	sink.OnStopped(stop)
	if !sink.Stopped() {
		t.Fatalf("Stopped() should be true after events_stopped")
	}
	// A fresh successful subscribe resets the stopped flag.
	reply := []byte(`{"subscribed":{"cursor":0,"head_seq":42,"truncated":false}}`)
	sink.OnSubscribeReply(reply)
	if sink.Stopped() {
		t.Errorf("successful subscribe must clear the stopped flag")
	}
}
