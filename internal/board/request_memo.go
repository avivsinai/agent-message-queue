package board

import (
	"sync"
	"time"
)

// requestMemo stores what does not vary with the projection clock: the
// canonical evidence digests for one published generation. RequestView may
// run once per minute while the generation stays the same, so digests are
// computed once per generation, not once per clock tick.
type requestMemo struct {
	mu         sync.Mutex
	generation uint64
	digests    map[string]string
	index      *requestIndex
	requests   map[string]Request
}

// EnsureRequestMemo attaches shared request-index memory to this process's
// snapshot. Snapshots copied from it share the memo; a new generation resets
// its entries. Call this on the snapshot a long-running reader retains.
func (s *Snapshot) EnsureRequestMemo() {
	if s.requestMemo == nil {
		s.requestMemo = &requestMemo{digests: map[string]string{}}
	}
}

// requestIndexFor builds the clock-independent index once per generation.
// Every request project uses it; copy-on-write maps are read-only in views.
func (s Snapshot) requestIndexFor() requestIndex {
	m := s.requestMemo
	if m == nil {
		return newRequestIndex(s)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reset(s.Generation)
	if m.index == nil {
		x := newRequestIndex(s)
		m.index = &x
	}
	out := *m.index
	// Only the immutable request graphs are shared. The helper memos are
	// mutable during a projection and stay private to this caller.
	out.senders = map[string]senderMemo{}
	out.times = map[string]timeMemo{}
	return out
}

func (m *requestMemo) reset(generation uint64) {
	if m.generation != generation {
		m.generation = generation
		m.digests = map[string]string{}
		m.index = nil
		m.requests = map[string]Request{}
	}
}

func (m *requestMemo) request(x requestIndex, key string, now time.Time) Request {
	if m == nil {
		return x.requestUncached(key, now)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reset(x.s.Generation)
	if m.requests == nil {
		m.requests = map[string]Request{}
	}
	r, ok := m.requests[key]
	if !ok {
		// The outer request lock owns this cached computation. The inner
		// digest memo is shared too, and must not reacquire it.
		x.s.requestMemo = nil
		r = x.requestUncached(key, now)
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

func (m *requestMemo) digest(generation uint64, key string, compute func() string) string {
	if m == nil {
		return compute()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reset(generation)
	if got, ok := m.digests[key]; ok {
		return got
	}
	got := compute()
	m.digests[key] = got
	return got
}
