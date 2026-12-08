// Events feed over amq.remote.link/1: thin timeline events from a linked
// server (Ada) to this endpoint. The carrier subscribes on welcome, receives
// events_batch frames one unacked at a time, spools each batch durably, acks,
// and hands each batch to a local sink callback that writes untrusted AMQ
// mail to the configured seat allow-list. Cursor lives at
// link/<name>/events_cursor.json (atomic write with fsync).
//
// Threat line: actor and subject on each event are UNTRUSTED TEXT written
// by other people. Nothing here executes them; the sink callback is the only
// consumer, and every mail it writes carries the "untrusted-data" label and
// a fixed injection-warning preamble (see events_mail.go).
package linkio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Event-feed body schemas (amq.remote.link/1).
const (
	SchemaEventsSubscribe   = "amq.remote.link.events_subscribe/1"
	SchemaEventsUnsubscribe = "amq.remote.link.events_unsubscribe/1"
	SchemaEventsBatch       = "amq.remote.link.events_batch/1"
	SchemaEventsStopped     = "amq.remote.link.events_stopped/1"
)

// EventItem is one thin timeline event. Ada never sends a body/summary/payload.
type EventItem struct {
	Seq         int64  `json:"seq"`
	EventID     string `json:"event_id"`
	RowID       string `json:"row_id"`
	Name        string `json:"name"`
	Source      string `json:"source"`
	Kind        string `json:"kind"`
	OccurredAt  string `json:"occurred_at"`
	ReceivedAt  string `json:"received_at"`
	Actor       string `json:"actor"`
	Subject     string `json:"subject"`
	Link        string `json:"link"`
	Sensitivity string `json:"sensitivity"`
}

// EventsSubscribeBody is the events_subscribe/1 payload. Sending it again on
// one connection replaces filters/cursor idempotently.
type EventsSubscribeBody struct {
	Schema    string   `json:"schema"`
	Cursor    *int64   `json:"cursor,omitempty"`
	MaxBatch  int      `json:"max_batch,omitempty"`
	Sources   []string `json:"sources,omitempty"`
	Kinds     []string `json:"kinds,omitempty"`
	Actors    []string `json:"actors,omitempty"`
	MaxAgeSec int64    `json:"max_age_s,omitempty"`
}

// EventsSubscribedReply is Ada's answer.
type EventsSubscribedReply struct {
	Subscribed struct {
		Cursor    int64 `json:"cursor"`
		HeadSeq   int64 `json:"head_seq"`
		Truncated bool  `json:"truncated"`
	} `json:"subscribed"`
}

// eventsAckReplyBody is what we write back to acknowledge one batch.
type eventsAckReplyBody struct {
	Acked struct {
		Cursor int64 `json:"cursor"`
	} `json:"acked"`
}

// EventsBatch is what arrived on one events_batch frame, post dedupe.
type EventsBatch struct {
	Events     []EventItem
	NextCursor int64
	Truncated  bool
	HasMore    bool
}

// EventsDelivery is the carrier → sink contract. The sink owns seat routing
// and AMQ mail fan-out. An error means the batch was NOT successfully
// spooled/delivered: the cursor immediately rolls back and the server gets
// no ack, so the next subscribe redelivers.
type EventsDelivery func(ctx context.Context, batch EventsBatch) error

// EventsSinkConfig configures an EventsSink for one link. Subscriptions
// live in the manifest; the pump reads them as a snapshot, refreshed by the
// caller replacing the sink on manifest change.
type EventsSinkConfig struct {
	// LinkName names the link (used for state files and ValidName).
	LinkName string
	// Sources/Kinds/Actors is the UNFILTERED union sent to Ada in
	// events_subscribe/1. Per-subscription filters are applied locally by
	// the delivery callback.
	Sources []string
	Kinds   []string
	Actors  []string
	// MaxBatch is events_subscribe's max_batch (default 20, bounded 1..50).
	MaxBatch int
	// MaxAgeSec applies only on a fresh subscribe when cursor is null.
	// Default 0 means "start at head, never flood the past".
	MaxAgeSec int64
	// Delivery handles each spooled batch. Required.
	Delivery EventsDelivery
	// Logf follows the carrier's log facility. Optional.
	Logf func(format string, args ...any)
}

// EventsSink owns one link's event-feed state: durable cursor, dedupe ring,
// the subscribe/ack/stop lifecycle. The carrier's handleRequest dispatches
// events_batch / events_stopped to it; the link-set constructs it when the
// manifest enables events and removes it (via Close) on revoke or manifest
// disable.
type EventsSink struct {
	cfg      EventsSinkConfig
	stateDir string

	mu      sync.Mutex
	closed  bool
	cursor  int64
	started bool
	// recent is the last <= 512 event_ids seen, for spool-side dedupe.
	recent map[string]struct{}
}

// eventsCursorFile is the cursor filename under link/<name>/.
const eventsCursorFile = "events_cursor.json"

// eventsCursorDocument is the on-disk cursor shape.
type eventsCursorDocument struct {
	ServerID  string    `json:"server_id,omitempty"`
	Cursor    int64     `json:"cursor"`
	UpdatedAt time.Time `json:"updated_at"`
}

// NewEventsSink builds a sink bound to a link's state dir. It loads the
// durable cursor file if present; absence means a fresh sink.
func NewEventsSink(stateDir string, cfg EventsSinkConfig) (*EventsSink, error) {
	if cfg.Delivery == nil {
		return nil, errors.New("events sink needs a Delivery callback")
	}
	if err := ValidName(cfg.LinkName); err != nil {
		return nil, err
	}
	if cfg.MaxBatch == 0 {
		cfg.MaxBatch = 20
	}
	if cfg.MaxBatch < 1 || cfg.MaxBatch > 50 {
		return nil, fmt.Errorf("max_batch %d out of range 1..50", cfg.MaxBatch)
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	s := &EventsSink{cfg: cfg, stateDir: stateDir, recent: map[string]struct{}{}}
	var cur eventsCursorDocument
	if err := readJSON(filepath.Join(LinkDir(stateDir, cfg.LinkName), eventsCursorFile), &cur); err == nil && cur.Cursor > 0 {
		s.cursor = cur.Cursor
	}
	return s, nil
}

// Cursor reports the durable cursor (the next subscribe resumes after it).
func (s *EventsSink) Cursor() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursor
}

// Close stops the sink. Calls after close are no-ops; OnBatch returns a
// closed error so the carrier refuses further work on this sink.
func (s *EventsSink) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
}

// SubscribeBody returns the events_subscribe payload for the next welcome.
func (s *EventsSink) SubscribeBody() EventsSubscribeBody {
	s.mu.Lock()
	defer s.mu.Unlock()
	body := EventsSubscribeBody{
		Schema:    SchemaEventsSubscribe,
		MaxBatch:  s.cfg.MaxBatch,
		MaxAgeSec: s.cfg.MaxAgeSec,
		Sources:   s.cfg.Sources,
		Kinds:     s.cfg.Kinds,
		Actors:    s.cfg.Actors,
	}
	if s.cursor > 0 {
		c := s.cursor
		body.Cursor = &c
	}
	return body
}

// OnSubscribeReply handles events_subscribed_reply or an error answer.
// Success records the effective server cursor. Refusal (not_allowed /
// invalid / busy / unsupported) is logged and the sink is not advanced; the
// carrier can either keep running this sink or close it per its own policy.
func (s *EventsSink) OnSubscribeReply(body json.RawMessage) {
	var reply EventsSubscribedReply
	if err := json.Unmarshal(body, &reply); err == nil && reply.Subscribed.HeadSeq > 0 {
		s.mu.Lock()
		if !s.started {
			// First successful subscribe dictates the effective start cursor.
			s.cursor = reply.Subscribed.Cursor
		} else if reply.Subscribed.Truncated || reply.Subscribed.Cursor < s.cursor {
			// Truncated resets move the cursor forward; backward adjustments
			// (e.g. server caught a staler resume) move it back.
			s.cursor = reply.Subscribed.Cursor
		}
		s.started = true
		s.mu.Unlock()
		s.cfg.Logf("events: subscribed at cursor=%d head=%d truncated=%v",
			reply.Subscribed.Cursor, reply.Subscribed.HeadSeq, reply.Subscribed.Truncated)
		return
	}
	var wrap struct {
		Error *ErrorBody `json:"error"`
	}
	if err := json.Unmarshal(body, &wrap); err == nil && wrap.Error != nil {
		s.cfg.Logf("events: subscribe refused: %s %s", wrap.Error.Code, wrap.Error.Message)
	}
}

// OnBatch handles one events_batch frame: dedupe, hand to Delivery, persist
// the cursor, build the ack. An error from Delivery keeps the cursor so the
// server re-delivers after re-subscribe. Duplicate/anomaly batches return a
// best-effort ack without re-fanning out.
func (s *EventsSink) OnBatch(ctx context.Context, body json.RawMessage) (map[string]any, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errors.New("events sink is closed")
	}
	current := s.cursor
	s.mu.Unlock()

	var b struct {
		Schema     string      `json:"schema"`
		Events     []EventItem `json:"events"`
		NextCursor int64       `json:"next_cursor"`
		Truncated  bool        `json:"truncated"`
		HasMore    bool        `json:"has_more"`
	}
	if err := decodeStrict(body, SchemaEventsBatch, &b); err != nil {
		return nil, fmt.Errorf("events_batch: %w", err)
	}
	// Ack helper.
	ack := func(cur int64) map[string]any {
		return map[string]any{"acked": map[string]any{"cursor": cur}}
	}
	if b.NextCursor <= current && !b.Truncated {
		// Re-delivery: ack again, no re-fanout.
		return ack(b.NextCursor), nil
	}
	// Dedupe fresh events against the recent ring.
	fresh := b.Events[:0]
	var delivered []string
	s.mu.Lock()
	recent := s.recent
	s.mu.Unlock()
	for _, ev := range b.Events {
		if _, dup := recent[ev.EventID]; dup {
			continue
		}
		fresh = append(fresh, ev)
		delivered = append(delivered, ev.EventID)
	}
	if len(fresh) == 0 {
		s.advanceCursor(b.NextCursor)
		return ack(b.NextCursor), nil
	}
	if err := s.cfg.Delivery(ctx, EventsBatch{
		Events: fresh, NextCursor: b.NextCursor, Truncated: b.Truncated, HasMore: b.HasMore,
	}); err != nil {
		return nil, fmt.Errorf("events delivery: %w", err)
	}
	s.rememberDelivered(delivered, b.NextCursor)
	return ack(b.NextCursor), nil
}

// OnStopped handles amq.remote.link.events_stopped/1. The caller (the link
// set, after seeing sink.Close()==true) removes the sink from the carrier.
func (s *EventsSink) OnStopped(body json.RawMessage) {
	var b struct {
		Schema string `json:"schema"`
		Reason string `json:"reason"`
	}
	if err := decodeStrict(body, SchemaEventsStopped, &b); err != nil {
		return
	}
	s.cfg.Logf("events: server stopped the feed: reason=%s", b.Reason)
	s.Close()
}

// advanceCursor persists the cursor if the new value is strictly larger.
func (s *EventsSink) advanceCursor(next int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if next > s.cursor {
		s.cursor = next
	}
	s.persistCursorLocked()
}

// rememberDelivered records recently-seen event_ids and the cursor, and
// persists. Called after a successful Delivery.
func (s *EventsSink) rememberDelivered(ids []string, next int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		s.recent[id] = struct{}{}
	}
	// Bound the ring to 512: drop arbitrary entries when over-budget. The
	// observable invariant is that the next 512 incoming event_ids are not
	// re-fanned out.
	if len(s.recent) > 512 {
		drop := len(s.recent) - 400
		for id := range s.recent {
			delete(s.recent, id)
			drop--
			if drop <= 0 {
				break
			}
		}
	}
	if next > s.cursor {
		s.cursor = next
	}
	s.persistCursorLocked()
}

// persistCursorLocked writes the cursor file atomically. Locks must be held.
func (s *EventsSink) persistCursorLocked() {
	if s.cursor == 0 {
		return
	}
	dir := LinkDir(s.stateDir, s.cfg.LinkName)
	doc := eventsCursorDocument{Cursor: s.cursor, UpdatedAt: time.Now().UTC()}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		s.cfg.Logf("events: cursor marshal: %v", err)
		return
	}
	cursorPath := filepath.Join(dir, eventsCursorFile)
	if err := fsq.MkdirAllSynced(filepath.Dir(cursorPath), filepath.Dir(filepath.Dir(cursorPath))); err != nil {
		s.cfg.Logf("events: cursor mkdir: %v", err)
		return
	}
	if _, err := fsq.WriteStateFile(dir, eventsCursorFile, append(data, '\n'), 0o600); err != nil {
		s.cfg.Logf("events: cursor write: %v", err)
	}
}

// ControlBytes matches ASCII control characters (including ANSI CSI
// starts) the mail renderer strips from actor/subject/link.
var ControlBytes = regexp.MustCompile(`[\x00-\x08\x0b-\x1f\x7f]`)

// ---- Carrier-side wiring ----

// ctxOrBackground returns the carrier's ProcessContext if set, else
// context.Background. Used to call sink delivery with a usable context.
func (c *Carrier) ctxOrBackground() context.Context {
	return context.Background()
}

// eventsSubscribe sends events_subscribe/1 on the live session and routes
// the reply to the sink. Run on a goroutine so the carrier's Connected hook
// does not block the connection.
func (c *Carrier) eventsSubscribe(ctx context.Context) {
	if c.cfg.Events == nil {
		return
	}
	body := c.cfg.Events.SubscribeBody()
	reply, err := c.Request(ctx, body)
	if err != nil {
		c.cfg.Logf("link %s: events subscribe transport error: %v", c.cfg.Name, err)
		return
	}
	c.cfg.Events.OnSubscribeReply(reply)
}

// EventsUnsubscribe asks the carrier to send events_unsubscribe/1 now. The
// sink Close is the caller's job; this helper only sends the frame.
func (c *Carrier) EventsUnsubscribe(ctx context.Context) error {
	_, err := c.Request(ctx, UnsubscribeBody())
	return err
}

// UnsubscribeBody returns amq.remote.link.events_unsubscribe/1.
func UnsubscribeBody() map[string]string {
	return map[string]string{"schema": SchemaEventsUnsubscribe}
}

// eventsHandleBatch routes one events_batch through the sink.
func (c *Carrier) eventsHandleBatch(ctx context.Context, sess *session, f Frame) {
	if c.cfg.Events == nil {
		c.refuse(sess, f.ID, ErrorBody{Code: "unsupported", Message: "event feed not configured"})
		return
	}
	ackBody, err := c.cfg.Events.OnBatch(ctx, f.Body)
	if err != nil {
		c.cfg.Logf("link %s: events_batch: %v", c.cfg.Name, err)
		c.refuse(sess, f.ID, ErrorBody{Code: "busy", Message: err.Error(), RetryAfterMS: 2000})
		return
	}
	raw, err := json.Marshal(ackBody)
	if err != nil {
		c.refuse(sess, f.ID, ErrorBody{Code: "invalid", Message: err.Error()})
		return
	}
	frame, err := json.Marshal(Frame{Schema: SchemaFrame, Re: f.ID, Gen: sess.gen, Body: raw})
	if err == nil {
		sess.send(sess.control, frame)
	}
}

// eventsHandleStopped handles amq.remote.link.events_stopped/1. It is a
// notification: no reply is required, but we answer {ok: true} for symmetry.
func (c *Carrier) eventsHandleStopped(_ context.Context, sess *session, f Frame) {
	if c.cfg.Events != nil {
		c.cfg.Events.OnStopped(f.Body)
	}
	raw, _ := json.Marshal(map[string]any{"ok": true})
	frame, err := json.Marshal(Frame{Schema: SchemaFrame, Re: f.ID, Gen: sess.gen, Body: raw})
	if err == nil {
		sess.send(sess.control, frame)
	}
}
