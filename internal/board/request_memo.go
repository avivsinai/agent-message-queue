package board

import (
	"sync"
	"time"
)

// RequestMemo is one reader's clock-independent request memory. Its owner
// carries it beside the retained generation and shares it across projections
// of that generation. It never belongs to the snapshot value.
type RequestMemo struct {
	mu         sync.Mutex
	generation uint64
	envelopes  map[string]Message
	digests    map[string]string
	index      *requestIndex
	requests   map[string]Request
}

// NewRequestMemo creates a reader-owned empty cache. A changed generation
// clears all of its entries before the next projection.
func NewRequestMemo() *RequestMemo { return &RequestMemo{digests: map[string]string{}} }

// requestIndexFor builds the clock-independent index once per generation.
// The caller's copy owns its projection-time helper memos.
func (s Snapshot) requestIndexFor(m *RequestMemo) requestIndex {
	if m == nil || s.Generation == 0 {
		return newRequestIndex(s)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reset(s.Generation)
	if m.index == nil {
		x := newRequestIndex(s)
		if err := s.EvidenceError(); err != nil {
			return x
		}
		x.s = Snapshot{} // The caller supplies the current read context on each projection.
		m.index = &x
	}
	out := *m.index
	out.s = s
	// Only the immutable request graphs are shared. The helper memos are
	// mutable during a projection and stay private to this caller.
	out.senders = map[string]senderMemo{}
	out.times = map[string]timeMemo{}
	return out
}

func (m *RequestMemo) reset(generation uint64) {
	if m == nil {
		return
	}
	if m.generation != generation {
		m.generation = generation
		m.digests = map[string]string{}
		m.index = nil
		m.envelopes = nil
		m.requests = map[string]Request{}
	}
}

// messageEnvelope retains verified evidence for the floor's notice joins.
// Full projections never use this path: the floor notice index owns it.
func (m *RequestMemo) messageEnvelope(s Snapshot, key string) Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reset(s.Generation)
	if message, ok := m.envelopes[key]; ok {
		return message
	}
	message, err := s.messageEnvelopeResult(key)
	if err != nil {
		return message
	}
	if m.envelopes == nil {
		m.envelopes = map[string]Message{}
	}
	m.envelopes[key] = message
	return message
}

func (m *RequestMemo) request(x requestIndex, key string, now time.Time) Request {
	if m == nil || x.s.Generation == 0 {
		return x.request(key, now)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reset(x.s.Generation)
	if m.requests == nil {
		m.requests = map[string]Request{}
	}
	r, ok := m.requests[key]
	if !ok {
		r = x.request(key, now)
		if err := x.s.EvidenceError(); err != nil {
			return r
		}
		m.requests[key] = r
	}
	r.Age = requestAge(r.Message, now)
	return r
}

func requestAge(m Message, now time.Time) string {
	created, dated := messageTime(m)
	if dated && !created.After(now) {
		if !created.Before(now.Add(-RequestWindow)) {
			return RequestRecent
		}
		return RequestOlder
	}
	return RequestUndated
}

func (m *RequestMemo) digest(s Snapshot, key string, compute func() string) string {
	if m == nil || s.Generation == 0 {
		return compute()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reset(s.Generation)
	if got, ok := m.digests[key]; ok {
		return got
	}
	got := compute()
	if err := s.EvidenceError(); err != nil {
		return got
	}
	m.digests[key] = got
	return got
}
