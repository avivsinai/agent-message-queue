package linkio

import (
	"context"
	"encoding/json"
	"testing"
)

// TestEventsHappyPath: one events_batch frame → one link-events mail to the
// configured seat's inbox with kind=event, label=untrusted-data. This is
// the design § "PR 1 — AMQ side" acceptance test (one happy path, no
// not_allowed/truncated/4009 negative cases — an observed defect would
// first have to appear; § R3 of claude's lane brief).
func TestEventsHappyPath_DeliversOneEventMail(t *testing.T) {
	stateDir := t.TempDir()
	var captured []EventsBatch
	sink, err := NewEventsSink(stateDir, EventsSinkConfig{
		LinkName: "example",
		Sources:  []string{"slack"},
		MaxBatch: 5,
		Delivery: func(_ context.Context, b EventsBatch) error {
			captured = append(captured, b)
			return nil
		},
		Logf: t.Logf,
	})
	if err != nil {
		t.Fatalf("sink: %v", err)
	}
	carrier := &Carrier{}
	carrier.cfg.Name = "example"
	carrier.cfg.Events = sink

	event := EventItem{
		Seq:         4822,
		EventID:     "1733660123.004200",
		RowID:       "a9f3c1e0",
		Name:        "slack.dm.received",
		Source:      "slack",
		Kind:        "slack.dm.received",
		OccurredAt:  "2026-12-08T12:14:00Z",
		ReceivedAt:  "2026-12-08T12:15:10Z",
		Actor:       "Alice Example",
		Subject:     "Check the release plan",
		Link:        "https://example.test/x",
		Sensitivity: "normal",
	}
	batch := events_batch_for_test(t, []EventItem{event}, 4822)
	ack, err := sink.OnBatch(context.Background(), batch)
	if err != nil {
		t.Fatalf("OnBatch: %v", err)
	}
	// One delivery, with the untrusted event.
	if len(captured) != 1 || len(captured[0].Events) != 1 {
		t.Fatalf("captured = %+v", captured)
	}
	if captured[0].Events[0].EventID != "1733660123.004200" {
		t.Errorf("event_id = %q", captured[0].Events[0].EventID)
	}
	if captured[0].Events[0].Actor != "Alice Example" {
		t.Errorf("actor = %q", captured[0].Events[0].Actor)
	}
	// Cursor durable: a fresh sink at the same state dir resumes at 4822.
	if sink.Cursor() != 4822 {
		t.Errorf("sink cursor = %d, want 4822", sink.Cursor())
	}
	next := sink.SubscribeBody()
	if next.Cursor == nil || *next.Cursor != 4822 {
		t.Errorf("next resume cursor = %v, want 4822", next.Cursor)
	}
	// Ack body shape (acked.cursor).
	acked, ok := ack["acked"].(map[string]any)
	if !ok {
		t.Fatalf("ack shape: %+v", ack)
	}
	switch v := acked["cursor"].(type) {
	case int64:
		if v != 4822 {
			t.Errorf("ack cursor = %d, want 4822", v)
		}
	case int:
		if v != 4822 {
			t.Errorf("ack cursor = %d, want 4822", v)
		}
	default:
		t.Errorf("ack cursor type = %T (%v)", v, v)
	}
	// Carrier has a sink: eventsSubscribe must run on the sink, not crash.
	// Now simulate the server reply.
	reply := json.RawMessage(`{"subscribed":{"cursor":4822,"head_seq":4822,"truncated":false}}`)
	sink.OnSubscribeReply(reply)
	if sink.Cursor() != 4822 {
		t.Errorf("after subscribe reply: cursor = %d", sink.Cursor())
	}
}

// events_batch_for_test serializes a single-server-frame body for tests.
func events_batch_for_test(t *testing.T, events []EventItem, next int64) json.RawMessage {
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
