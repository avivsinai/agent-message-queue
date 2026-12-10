package board

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"
)

// ServeEvery is the clock bucket of a live view: requests inside one bucket
// serve the retained page, and the first request of a later bucket rebuilds
// clock-bound values from the published facts. A view reads no source;
// `amq-board sync --watch` acquires them.
const ServeEvery = 60 * time.Second

// ManualEvery is the least time between two forced refreshes: a press of
// refresh within it of the last forced one is coalesced into that one.
const ManualEvery = 60 * time.Second

// buildKey identifies what the retained bytes depend on: the published
// facts, the configuration, and the minute bucket that ages clock-bound
// values. An unchanged key means a request reuses the bytes as they are.
// Force is not part of it: a press of refresh always re-encodes, because
// only a forced run re-reads the configuration into a forced model. The
// clock bucket moves within a minute of facts, as ServeEvery names it.
type buildKey struct {
	generation uint64
	bucket     int64
	config     Config
}

// Live is the state of `amq-board serve`: the last built model, its JSON and
// page bytes, and the configuration it was built from. At most one refresh
// runs at a time; a tick or a press that finds one running joins it instead of
// starting another.
//
// Each refresh re-reads the configuration. A valid change applies to that
// refresh. A refused edit (a warning that the last accepted load did not
// have) keeps the last good configuration and is reported once.
type Live struct {
	WriteToken   string
	AnswerNotice string
	Submit       SubmitAnswer
	// Load reads the configuration, as LoadConfig does.
	Load func() (FileConfig, []string)
	// Build builds the model under the configuration. serve reloads the
	// published snapshot here and reads no source. force is true for a
	// press of refresh.
	Build func(ctx context.Context, cfg FileConfig, force bool) Model
	// ReadyBytes probes whether retained page/model/pane bytes still match
	// the current publication, configuration and clock bucket. Nil preserves
	// explicit Refresh behavior.
	ReadyBytes func(ctx context.Context, cfg Config, generation uint64, bucket int64) bool
	// RequestAcquire asks only a watch-owned source pass. serve itself never
	// forks acquisition. The model used to decide is this reader's projection.
	RequestAcquire func(Model) error
	Now            func() time.Time
	Logf           func(format string, args ...any)
	// Ctx is the life of the view. A refresh that a press starts runs under
	// it, so its reads end when the view ends.
	Ctx context.Context

	active    sync.WaitGroup // refreshes running
	mu        sync.Mutex
	running   bool
	lastForce time.Time
	model     Model
	modelJSON []byte
	modelSeq  uint64
	paneJSON  []byte
	page      []byte
	key       buildKey
	haveKey   bool
	onRequest bool

	// Touched only by the one running refresh.
	started              bool
	cfg                  FileConfig
	accepted             map[string]bool
	reported             string
	deprecationsReported map[string]bool
}

// Refresh runs one refresh now and returns true, or returns false at once
// when one is already running.
func (l *Live) Refresh(ctx context.Context, force bool) bool {
	if !l.begin(force) {
		return false
	}
	l.run(ctx, force)
	return true
}

// Request is a press of refresh: it requests any needed source pass, joins
// a running refresh, coalesces into
// a forced refresh less than ManualEvery old, or starts a forced refresh in
// the background. It never waits for the sources.
func (l *Live) Request() string {
	l.mu.Lock()
	m := l.model
	switch {
	case l.running:
		l.mu.Unlock()
		if l.RequestAcquire != nil {
			if err := l.RequestAcquire(m); err != nil {
				l.Logf("source refresh not requested: %v", err)
			}
		}
		return "joined"
	case !l.lastForce.IsZero() && l.Now().Sub(l.lastForce) < ManualEvery:
		l.mu.Unlock()
		return "coalesced"
	}
	l.running, l.lastForce = true, l.Now()
	l.active.Add(1)
	l.mu.Unlock()
	if l.RequestAcquire != nil {
		if err := l.RequestAcquire(m); err != nil {
			l.Logf("source refresh not requested: %v", err)
		}
	}
	go l.run(l.Ctx, true)
	return "started"
}

// Wait returns when no refresh runs. After Ctx ends, a serve that waits here
// has reaped every command its refreshes started.
func (l *Live) Wait() {
	l.active.Wait()
}

// WaitTimeout returns false if page work outlives its stop budget. The
// caller then keeps this image alive rather than abandoning the refresh.
func (l *Live) WaitTimeout(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		l.active.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// Loop waits for requests. ReadRequests enables a build on each read route;
// an idle server has no ticker and does no work.
func (l *Live) Loop(ctx context.Context, _ time.Duration) {
	<-ctx.Done()
}

func (l *Live) begin(force bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.running {
		return false
	}
	l.running = true
	l.active.Add(1)
	if force {
		l.lastForce = l.Now()
	}
	return true
}

// ReadRequests makes each read of the page, model or pane probe the build
// before it is served, through the same single-refresh gate as a press.
// ReadyBytes probes the published generation on every request and serves the
// retained bytes only while the generation, minute bucket and configuration
// match. A request after a new generation or in a new bucket rebuilds once,
// and concurrent readers join that one build. Hand-built Live values without
// it keep explicit Refresh behavior.
func (l *Live) ReadRequests() {
	l.mu.Lock()
	l.onRequest = true
	l.mu.Unlock()
}

// beforeRead rebuilds for a request when ReadRequests is on. It runs before
// any route's readiness checks, so no byte of a stale page can be served.
func (l *Live) beforeRead() {
	l.mu.Lock()
	drive := l.onRequest
	l.mu.Unlock()
	if !drive {
		return
	}
	if !l.Refresh(l.Ctx, false) {
		l.Wait()
	}
}

// teamRecordsReady checks records outside the immutable publication. A team
// writer can atomically rename a record after a queue commit without changing
// its generation, so the publication check alone is insufficient.
// Compare the shared record facts even when queue inputs are unchanged. A
// closed, replaced or unreadable record invalidates the matching page.
func (l *Live) teamRecordsReady() bool {
	l.mu.Lock()
	baseRoot, project, roster, page := l.model.BaseRoot, l.model.Project, l.model.Roster, l.model.TeamPage
	l.mu.Unlock()
	if baseRoot == "" {
		return !page.RecordReadError && len(page.Sessions) == 0
	}
	records, err := readTeamRecords(baseRoot)
	if err != nil || page.RecordReadError {
		return false
	}
	// Group eligibility depends only on declared roles, so station and usage
	// readings cannot change which session names this record check expects.
	expected := make(map[string]bool)
	for _, group := range readTeam(roster, nil, nil).Sessions {
		if record := records[group.Session]; record.closed {
			continue
		}
		expected[group.Session] = true
	}
	if len(expected) != len(page.Sessions) {
		return false
	}
	for _, session := range page.Sessions {
		if !expected[session.Session] {
			return false
		}
		repo, created := teamRepoLabel(project, baseRoot), ""
		if record, ok := records[session.Session]; ok {
			repo, created = record.repo, record.created
		}
		if session.Repo != repo || session.Created != created || session.RecordReadError != records[session.Session].unreadable {
			return false
		}
	}
	return true
}

func (l *Live) run(ctx context.Context, force bool) {
	defer func() {
		l.mu.Lock()
		l.running = false
		l.mu.Unlock()
		l.active.Done()
	}()
	start := time.Now()
	cfg := l.ReloadConfig()
	if !force && l.onRequest && l.ReadyBytes != nil {
		l.mu.Lock()
		key := l.key
		l.mu.Unlock()
		if l.ReadyBytes(ctx, cfg.Board, key.generation, key.bucket) && l.teamRecordsReady() {
			return
		}
	}
	m := l.Build(ctx, cfg, force)
	if ctx.Err() != nil {
		// The view is ending; a model of cancelled reads is not kept.
		return
	}
	// Stale reflects it on the live view's own clock. A page asks only for
	// this bounded model and pane; the full JSON is encoded by its own route.
	MarkStale(&m)
	paneData, err := PaneJSON(m)
	if err != nil {
		l.Logf("refresh: pane not encoded: %v", err)
		return
	}
	var page bytes.Buffer
	if err := writeLiveHTML(&page, m, l.WriteToken, l.AnswerNotice); err != nil {
		l.Logf("refresh: page not rendered: %v", err)
		return
	}
	l.mu.Lock()
	l.model, l.modelJSON, l.paneJSON, l.page = m, nil, paneData, page.Bytes()
	l.modelSeq++
	l.key = buildKey{generation: m.Generation, bucket: l.Now().Unix() / int64(ServeEvery/time.Second), config: cfg.Board}
	l.haveKey = true
	l.mu.Unlock()
	how := "refresh"
	if force {
		how = "forced refresh"
	}
	l.Logf("%s took %s", how, time.Since(start).Round(time.Millisecond))
}

// ReloadConfig applies valid live edits and keeps the last accepted configuration.
// Call it from the single refresh or acquisition loop.
func (l *Live) ReloadConfig() FileConfig {
	cfg, warnings := l.Load()
	l.logDeprecations(cfg.Deprecations)
	if !l.started {
		// A start has no last good value: it runs with what loaded.
		l.started, l.cfg, l.accepted = true, cfg, set(warnings)
		for _, w := range warnings {
			l.Logf("config: %s", w)
		}
		return cfg
	}
	var fresh []string
	for _, w := range warnings {
		if !l.accepted[w] {
			// A one-shot run falls back to the defaults; here the last
			// good configuration stays.
			fresh = append(fresh, strings.TrimSuffix(w, "; using defaults"))
		}
	}
	if len(fresh) > 0 {
		if msg := strings.Join(fresh, "; "); msg != l.reported {
			l.Logf("config: edit refused, keeping the last good configuration: %s", msg)
			l.reported = msg
		}
		return l.cfg
	}
	if !reflect.DeepEqual(cfg, l.cfg) {
		l.Logf("config: change applied")
	}
	l.cfg, l.accepted, l.reported = cfg, set(warnings), ""
	return cfg
}

// logDeprecations emits each retired-section notice once per load stream.
// The slice is carried on FileConfig so an old board.json that names a
// removed section reads with a warning but is not a refused edit.
func (l *Live) logDeprecations(deprecations []string) {
	for _, d := range deprecations {
		if !l.deprecationsReported[d] {
			if l.Logf != nil {
				l.Logf("config: deprecated: %s", d)
			}
			if l.deprecationsReported == nil {
				l.deprecationsReported = map[string]bool{}
			}
			l.deprecationsReported[d] = true
		}
	}
}

func set(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

// Handler serves the live view. Every route lives under the token:
// /<token>/ (the page), /<token>/model.json (the last built model, the same
// JSON as `amq-board --json`), /<token>/pane.json (the bounded pane DTO),
// /<token>/refresh (a press of refresh), and POST /<token>/actions. A
// path without the exact token is 404, a Host other than host (the address
// the view listens on) is refused against DNS rebinding. An authenticated
// action rechecks its published authority. The one direct-recipient exception
// is send.handle: only a base or published child-session roster handle, todo or question, with literal
// text on stdin from the verified owner. With
// ReadRequests each of the three read routes rebuilds first.
func (l *Live) Handler(token, host string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		if r.Host != host {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		seg, rest, slash := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if subtle.ConstantTimeCompare([]byte(seg), []byte(token)) != 1 {
			http.NotFound(w, r)
			return
		}
		if rest == "actions" && r.URL.EscapedPath() == "/"+token+"/actions" && r.URL.RawQuery == "" && !r.URL.ForceQuery && l.WriteToken != "" && l.Submit != nil {
			l.handleAnswer(w, r, host)
			return
		}
		if r.Method != http.MethodGet {
			h.Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		l.beforeRead()
		if r.Context().Err() != nil {
			return
		}
		if !slash {
			// The page asks for its data by relative URL, so it must sit
			// under the token's directory.
			http.Redirect(w, r, "/"+token+"/", http.StatusMovedPermanently)
			return
		}
		switch rest {
		case "":
			l.mu.Lock()
			page := l.page
			l.mu.Unlock()
			h.Set("Content-Security-Policy", liveCSP+"; frame-ancestors 'none'")
			h.Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(page)
		case "pane.json":
			l.mu.Lock()
			data := l.paneJSON
			l.mu.Unlock()
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
			h.Set("Content-Type", "application/json")
			_, _ = w.Write(data)
		case "model.json":
			l.mu.Lock()
			data, model, seq := l.modelJSON, l.model, l.modelSeq
			l.mu.Unlock()
			if data == nil {
				encoded, err := json.MarshalIndent(model, "", "  ")
				if err != nil {
					http.Error(w, "model not encoded", http.StatusInternalServerError)
					return
				}
				data = append(encoded, '\n')
				// Encoding does not block pages or panes. Retain only bytes of
				// the current generation; concurrent encodes are harmless.
				l.mu.Lock()
				if l.modelSeq == seq {
					l.modelJSON = data
				}
				l.mu.Unlock()
			}
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
			h.Set("Content-Type", "application/json")
			_, _ = w.Write(data)
		case "refresh":
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
			h.Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]string{"refresh": l.Request()})
		default:
			http.NotFound(w, r)
		}
	})
}
