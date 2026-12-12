package board

import (
	"sync"
	"time"
)

// RequestMemo is one reader's clock-independent request memory and exact-window
// model-report memory. Its owner carries it beside the retained generation and
// shares it across projections of that generation. It never belongs to the snapshot value.
type RequestMemo struct {
	mu           sync.Mutex
	generation   uint64
	digests      map[string]string
	index        *requestIndex
	requests     map[string]Request
	modelReports map[modelReportCacheKey]ModelsReport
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
		m.requests = map[string]Request{}
		m.modelReports = map[modelReportCacheKey]ModelsReport{}
	}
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

func (m *RequestMemo) modelHistoryReport(generation uint64, since, until time.Time, attributionKey string, compute func() (ModelsReport, error)) (ModelsReport, error) {
	if m == nil || generation == 0 {
		return compute()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reset(generation)
	key := modelReportCacheKey{since: since.UTC(), until: until.UTC(), attribution: attributionKey}
	if cached, ok := m.modelReports[key]; ok {
		return cloneModelsReport(cached), nil
	}
	report, err := compute()
	if err != nil {
		return ModelsReport{}, err
	}
	if m.modelReports == nil {
		m.modelReports = map[modelReportCacheKey]ModelsReport{}
	}
	m.modelReports[key] = cloneModelsReport(report)
	return cloneModelsReport(report), nil
}

func (m *RequestMemo) digest(generation uint64, key string, compute func() string) string {
	if m == nil || generation == 0 {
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
