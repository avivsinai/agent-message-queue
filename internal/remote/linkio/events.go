// Timeline-event feed over amq.remote.link/1: thin events from a linked
// server to this endpoint. The carrier subscribes on welcome, receives
// events_batch frames one unacked at a time, dedupes, persists a cursor,
// delivers each batch to a local sink callback, and acks.
//
// Cursor lives at link/<name>/events_cursor.json (atomic + fsync via
// fsq.WriteStateFile).
//
// Threat line: actor and subject on each event are UNTRUSTED TEXT from other
// people. The sink callback is the only consumer; every mail it writes
// carries the "untrusted-data" label and a fixed injection-warning preamble.
package linkio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Event-feed body schemas (amq.remote.link/1).
const (
	SchemaEventsSubscribe         = "amq.remote.link.events_subscribe/1"
	SchemaEventsUnsubscribe       = "amq.remote.link.events_unsubscribe/1"
	SchemaEventsUnsubscribedReply = "amq.remote.link.events_ok/1"
	SchemaEventsBatch             = "amq.remote.link.events_batch/1"
	SchemaEventsStopped           = "amq.remote.link.events_stopped/1"
)

// EventItem is one thin timeline event. A compatible server never sends a
// body/summary/payload.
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

// EventsSubscribeBody is the events_subscribe/1 payload. Sending it again
// on one connection replaces filters/cursor idempotently.
type EventsSubscribeBody struct {
	Schema string `json:"schema"`
	// Cursor, when not omitted, is an integer >= 0. 0 means "start at head";
	// > 0 means resume after that upstream sequence. Omitted with
	// max_age_s > 0 opens a bounded replay window.
	Cursor    *int64   `json:"cursor,omitempty"`
	MaxBatch  int      `json:"max_batch,omitempty"`
	Sources   []string `json:"sources,omitempty"`
	Kinds     []string `json:"kinds,omitempty"`
	Actors    []string `json:"actors,omitempty"`
	MaxAgeSec int64    `json:"max_age_s,omitempty"`
}

// EventsSubscribedReplyShape is the server's answer's shape, used for
// decoding.
type EventsSubscribedReplyShape struct {
	Cursor    int64 `json:"cursor"`
	HeadSeq   int64 `json:"head_seq"`
	Truncated bool  `json:"truncated"`
}

// EventsSubscribedReply wraps the shape under the "subscribed" key.
type EventsSubscribedReply struct {
	Subscribed *EventsSubscribedReplyShape `json:"subscribed"`
}

// EventsBatch is what arrived on one events_batch frame, post dedupe, ready
// for local routing by a sink.
type EventsBatch struct {
	Events     []EventItem
	NextCursor int64
	Truncated  bool
	HasMore    bool
}

// EventsDelivery is the carrier → sink contract. An error means the batch
// was NOT successfully delivered: the cursor keeps its prior position, the
// server receives no ack, and it redelivers after re-subscribe.
type EventsDelivery func(ctx context.Context, batch EventsBatch) error

// EventsSinkConfig configures an EventsSink for one link. Filters are the
// union of per-subscription allow-lists, used server-side for widening.
// Delivery is invoked on a dedicated worker goroutine (one in flight) so
// the carrier's readLoop never stalls on fsync work.
type EventsSinkConfig struct {
	LinkName string
	// Sources/Kinds/Actors is the unfiltered union sent to the server.
	// nil means no filter on that dimension (every event allowed).
	Sources  []string
	Kinds    []string
	Actors   []string
	MaxBatch int
	// MaxAgeSec applies only on a fresh subscribe when the cursor is 0 or
	// omitted. Default 0 = start at head.
	MaxAgeSec int64
	Delivery  EventsDelivery
	Logf      func(format string, args ...any)
}

// EventsSink owns one link's event-feed state: durable cursor, dedupe ring,
// the subscribe/ack/stop lifecycle. All OnBatch calls are serialized on a
// single delivery goroutine (see events_batchWorker).
type EventsSink struct {
	cfg      EventsSinkConfig
	stateDir string

	mu sync.Mutex
	// stopped indicates the server told us to stop chasing events on this
	// connection. Reset when the next successful subscribe lands.
	stopped bool
	cursor  int64
	started bool
	// recent is the last ≤ 512 event_ids seen, for spool-side dedupe.
	recent map[string]struct{}
}

// eventsCursorFile is the cursor filename under link/<name>/.
const eventsCursorFile = "events_cursor.json"

// eventsCursorDocument is the on-disk cursor shape.
type eventsCursorDocument struct {
	Cursor    int64     `json:"cursor"`
	UpdatedAt time.Time `json:"updated_at"`
}

// NewEventsSink builds a sink bound to a link's state dir.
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

// Cursor reports the cursor the next subscribe should send.
func (s *EventsSink) Cursor() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursor
}

// Stopped reports whether the most recent server frame was events_stopped.
func (s *EventsSink) Stopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

// ResetStopped clears the stopped flag. The caller invokes this on a fresh
// successful subscribe so a transient stop doesn't poison the next connection.
func (s *EventsSink) ResetStopped() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = false
}

// SubscribeBody returns the events_subscribe payload for the next welcome.
// cursor is omitted as the zero value (start at head).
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

// OnSubscribeReply processes the server's reply.
//
// - A valid reply, even with head_seq == 0 (no events persisted yet), advances
// the cursor, clears stopped, persists the new state.
// - An ErrorReply only logs; the cursor/state are unchanged.
func (s *EventsSink) OnSubscribeReply(body json.RawMessage) {
	var reply EventsSubscribedReply
	if err := json.Unmarshal(body, &reply); err == nil && reply.Subscribed != nil {
		s.mu.Lock()
		prev := s.cursor
		s.cursor = reply.Subscribed.Cursor
		s.started = true
		s.stopped = false // successful subscribe lifts any prior stop flag.
		s.mu.Unlock()
		if path := s.cursorPath(); path != "" {
			_ = s.persistCursor()
		}
		if reply.Subscribed.Truncated {
			s.cfg.Logf("events: server reset the cursor (truncated): %d -> %d; head=%d",
				prev, reply.Subscribed.Cursor, reply.Subscribed.HeadSeq)
		} else {
			s.cfg.Logf("events: subscribed at cursor=%d head=%d",
				reply.Subscribed.Cursor, reply.Subscribed.HeadSeq)
		}
		return
	}
	var wrap struct {
		Error *ErrorBody `json:"error"`
	}
	if err := json.Unmarshal(body, &wrap); err == nil && wrap.Error != nil {
		s.cfg.Logf("events: subscribe refused: %s %s", wrap.Error.Code, wrap.Error.Message)
	}
}

// OnBatch handles one events_batch frame. Idempotent across replays. Returns
// the ack body to send, or an error. Dedupe of `recent` happens while
// holding the lock — serialized callers still need this to be memory-safe.
func (s *EventsSink) OnBatch(ctx context.Context, body json.RawMessage) (map[string]any, error) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil, errors.New("events sink is stopped")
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
	ack := func(cur int64) map[string]any {
		return map[string]any{"acked": map[string]any{"cursor": cur}}
	}
	replayed := b.NextCursor <= current && !b.Truncated
	if replayed {
		return ack(b.NextCursor), nil
	}
	// Dedupe fresh events against the recent ring under the lock.
	fresh := make([]EventItem, 0, len(b.Events))
	var newlySeen []string
	s.mu.Lock()
	for _, ev := range b.Events {
		if _, dup := s.recent[ev.EventID]; dup {
			continue
		}
		fresh = append(fresh, ev)
		newlySeen = append(newlySeen, ev.EventID)
	}
	s.mu.Unlock()
	if len(fresh) == 0 {
		// All events were already seen; advance cursor without fan-out.
		s.recordDelivery(nil, b.NextCursor)
		return ack(b.NextCursor), nil
	}
	if err := s.cfg.Delivery(ctx, EventsBatch{
		Events: fresh, NextCursor: b.NextCursor, Truncated: b.Truncated, HasMore: b.HasMore,
	}); err != nil {
		return nil, fmt.Errorf("events delivery: %w", err)
	}
	s.recordDelivery(newlySeen, b.NextCursor)
	return ack(b.NextCursor), nil
}

// OnStopped handles events_stopped/1 (or a revoke / connection teardown,
// signalled by a nil body). Sets the stopped flag without poisoning the
// sink permanently; a later successful subscribe clears it.
func (s *EventsSink) OnStopped(body json.RawMessage) {
	var b struct {
		Schema string `json:"schema"`
		Reason string `json:"reason"`
	}
	if len(body) > 0 {
		if err := decodeStrict(body, SchemaEventsStopped, &b); err == nil {
			s.cfg.Logf("events: server stopped the feed: reason=%s", b.Reason)
		} else {
			s.cfg.Logf("events: stopped with unparseable body: %v", err)
		}
	} else {
		s.cfg.Logf("events: stopped (revoke or connection close)")
	}
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
}

// recordDelivery rings the dedupe IDs and advances/persists the cursor.
func (s *EventsSink) recordDelivery(ids []string, next int64) {
	s.mu.Lock()
	for _, id := range ids {
		s.recent[id] = struct{}{}
	}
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
	s.mu.Unlock()
	_ = s.persistCursor()
}

// cursorPath returns the absolute path the cursor state should live at,
// or "" when the sink has no state dir (tests).
func (s *EventsSink) cursorPath() string {
	if s.stateDir == "" {
		return ""
	}
	return filepath.Join(LinkDir(s.stateDir, s.cfg.LinkName), eventsCursorFile)
}

// persistCursor writes the cursor file atomically with fsync.
func (s *EventsSink) persistCursor() error {
	s.mu.Lock()
	cur := s.cursor
	s.mu.Unlock()
	path := s.cursorPath()
	if path == "" || cur == 0 {
		return nil
	}
	dir := filepath.Dir(path)
	doc := eventsCursorDocument{Cursor: cur, UpdatedAt: time.Now().UTC()}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := fsq.MkdirAllSynced(filepath.Dir(dir), filepath.Dir(filepath.Dir(dir))); err != nil {
		return err
	}
	_, err = fsq.WriteStateFile(dir, eventsCursorFile, append(data, '\n'), 0o600)
	return err
}

// ControlBytes matches ASCII control characters other than \n. renderers
// strip them before writing into a one-line slot.
var ControlBytes = regexp.MustCompile(`[\x00-\x08\x0b-\x1f\x7f]`)

// ScrubInlineText strips control bytes AND trims newlines to a single space
// for any field destined for a one-line slot in a user-facing renderer
// (subject line, sender label). This is the load-bearing prompt-injection
// boundary: untrusted actor/subject/link text from a linked server must
// never break out of the row format and inject instruction-lookalikes into
// the body.
func ScrubInlineText(s string) string {
	s = ControlBytes.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\n':
			return ' '
		default:
			return r
		}
	}, s)
	s = strings.TrimSpace(s)
	return s
}

// TruncateRunes returns the first n runes of s with a trailing ellipsis if
// truncated; n <= 0 means the input unchanged.
func TruncateRunes(s string, n int) string {
	if n <= 0 {
		return s
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	runes := []rune(s)
	return string(runes[:n]) + "…"
}

// ---- Carrier wiring helpers ----

// eventsAsyncAckRouter encodes the ack body into a Frame and pushes it onto
// the session's control lane. Used on the worker goroutine after OnBatch
// completes (which may do fsync work).
func eventsAsyncAckRouter(sess *session, inReplyTo string, body map[string]any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	frame, err := json.Marshal(Frame{Schema: SchemaFrame, Re: inReplyTo, Gen: sess.gen, Body: raw})
	if err != nil {
		return err
	}
	sess.send(sess.control, frame)
	return nil
}

// eventsAsyncRefuseRouter is the matching refusal helper.
func eventsAsyncRefuseRouter(sess *session, inReplyTo string, e ErrorBody) {
	body, err := json.Marshal(errorReply{Error: e})
	if err != nil {
		return
	}
	frame, err := json.Marshal(Frame{Schema: SchemaFrame, Re: inReplyTo, Gen: sess.gen, Body: body})
	if err == nil {
		sess.send(sess.control, frame)
	}
}

// eventsWork is one queued events_batch to process.
type eventsWork struct {
	sess     *session
	frame    Frame
	resultCh chan struct{}
}

// startEventsWorker launches one worker goroutine per connection that
// serializes fsync/delivery work off the readLoop. Returns a closure the
// readLoop uses to enqueue a frame (never blocking, drops on saturation
// with a busy refusal).
//
// Returns (enqueue, cancel). cancel terminates the worker at connection end.
func startEventsWorker(ctx context.Context, sink *EventsSink, logf func(string, ...any)) (enqueue func(*session, Frame), done func()) {
	ch := make(chan eventsWork)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case w := <-ch:
				ack, err := sink.OnBatch(ctx, w.frame.Body)
				if err != nil {
					logf("events: batch: %v", err)
					eventsAsyncRefuseRouter(w.sess, w.frame.ID, ErrorBody{Code: "busy", Message: err.Error(), RetryAfterMS: 2000})
				} else {
					_ = eventsAsyncAckRouter(w.sess, w.frame.ID, ack)
				}
				close(w.resultCh)
			}
		}
	}()
	var once sync.Once
	done = func() { once.Do(func() { close(ch) }) }
	enqueue = func(sess *session, f Frame) {
		// Best-effort drop when the channel is already backed up: the server
		// only ever has one unacked in flight, so saturation here can only
		// happen across reconnect races. Rejecting triggers a retry from
		// the server on the next subscribe.
		item := eventsWork{sess: sess, frame: f, resultCh: make(chan struct{})}
		select {
		case ch <- item:
		default:
			eventsAsyncRefuseRouter(sess, f.ID, ErrorBody{Code: "busy", Message: "event worker busy", RetryAfterMS: 500})
		}
	}
	return enqueue, done
}
