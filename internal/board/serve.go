package board

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
)

// ServeEvery is the clock bucket of a live view: requests inside one bucket
// serve the retained page, and the first request of a later bucket rebuilds
// clock-bound values from the published facts. A view reads no source;
// `amq-board sync --watch` acquires them.
const ServeEvery = 60 * time.Second

// buildKey identifies what the retained bytes depend on: the published
// facts, the configuration, the history window, and the minute bucket that
// ages clock-bound values. An unchanged key means a request reuses the bytes as they are.
// The clock bucket moves within a minute of facts, as ServeEvery names it.
type buildKey struct {
	generation   uint64
	bucket       int64
	gateRevision uint64
	config       Config
	window       string
}

// Live is the state of `amq-board serve`: the last built model, its JSON and
// page bytes, and the configuration it was built from. At most one read
// runs at a time; a read that finds one running joins it instead of
// starting another.
//
// Each refresh re-reads the configuration. A valid change applies to that
// refresh. A refused edit (a warning that the last accepted load did not
// have) keeps the last good configuration and is reported once.
// liveView is one completed window's immutable render. Each request receives
// a copy of its bytes, so another reader's window cannot replace its response.
type liveView struct {
	model     Model
	modelJSON []byte
	paneJSON  []byte
	page      []byte
	seq       uint64
}

func (v liveView) copy() liveView {
	v.modelJSON = bytes.Clone(v.modelJSON)
	v.paneJSON = bytes.Clone(v.paneJSON)
	v.page = bytes.Clone(v.page)
	return v
}

type Live struct {
	WriteToken string
	// StoreDir is the server-owned board state directory used for trusted recents.
	StoreDir     string
	AnswerNotice string
	// OwnerWriteRefusal applies the server's current owner-write authority.
	OwnerWriteRefusal func() (string, bool)
	Submit            SubmitAnswer
	// Gate handles only strict tool-approval decisions through the server's
	// authenticated action-gate root and fleet-membership records.
	Gate SubmitGateDecision
	// GateApprovals attaches verified, fleet-filtered owner work to every
	// fresh read face. The same callback is used before an owner decision.
	GateApprovals func(context.Context, *Model, time.Time) error
	// Dialogs attaches fleet-filtered ordinary agent dialogs to every fresh
	// read face. Dialog resolves writes through the same fresh projection.
	Dialogs func(context.Context, *Model, time.Time) error
	// SignoffReason withholds signed page answers after every read overlay.
	SignoffReason string
	Dialog        SubmitDialogAnswer
	DialogSignoff DialogSignoffBinder
	// RetroRun runs the scheduler's manual path under the same claim.
	RetroRun func(context.Context) (bool, error)
	// PermlearnDigest binds a permission write to typed, fresh learning state.
	PermlearnDigest func(context.Context, AnswerRequest, string) (string, error)
	// TeamCreateDigest verifies the confirmed preview and binds this credential
	// to its action and confirmation digest without reserving the action.
	TeamCreateDigest func(context.Context, AnswerRequest, string) (string, error)
	// Load reads the configuration, as LoadConfig does.
	Load func() (FileConfig, []string)
	// Build builds the model under the configuration. serve reloads the
	// published snapshot here and reads no source.
	Build func(ctx context.Context, cfg FileConfig) Model
	// ReadyBytes probes whether retained page/model/pane bytes still match
	// the current publication, configuration and clock bucket. Nil preserves
	// explicit Refresh behavior.
	ReadyBytes func(ctx context.Context, cfg Config, generation uint64, bucket int64) bool
	Now        func() time.Time
	Logf       func(format string, args ...any)
	// Ctx is the life of the view. Reads end when the view ends.
	Ctx context.Context

	mu sync.Mutex
	// Gate/dialog writes and card drawing share this lock. A successful write
	// increments the private cache revision before returning to the browser.
	gateMu       sync.RWMutex
	gateRevision uint64
	signoffMu    sync.Mutex
	signoff      signoffState
	running      bool
	refreshDone  chan struct{} // closed by the refresh that owns running
	model        Model
	modelJSON    []byte
	modelSeq     uint64
	paneJSON     []byte
	page         []byte
	windowViews  map[string]liveView
	key          buildKey
	haveKey      bool
	onRequest    bool

	// Touched only by the one running refresh.
	started              bool
	cfg                  FileConfig
	accepted             map[string]bool
	reported             string
	deprecationsReported map[string]bool
}

// Refresh runs one read now and returns true, or returns false at once
// when one is already running.
func (l *Live) Refresh(ctx context.Context) bool {
	return l.refresh(ctx, "")
}

func (l *Live) refresh(ctx context.Context, window string) bool {
	if !l.begin() {
		return false
	}
	_ = l.runWindow(ctx, window)
	return true
}

// Wait returns when no refresh runs. After Ctx ends, a serve that waits here
// has reaped every command its refreshes started.
func (l *Live) Wait() {
	if done := l.refreshSignal(); done != nil {
		<-done
	}
}

func (l *Live) refreshSignal() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.running {
		return nil
	}
	return l.refreshDone
}

// WaitTimeout returns false if page work outlives its stop budget. The
// caller then keeps this image alive rather than abandoning the refresh.
func (l *Live) WaitTimeout(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		l.Wait()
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

func (l *Live) begin() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.running {
		return false
	}
	l.running = true
	l.refreshDone = make(chan struct{})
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
func (l *Live) beforeRead(window string) liveView {
	window = historyWindowInput(window)
	l.mu.Lock()
	drive := l.onRequest
	l.mu.Unlock()
	if !drive {
		return l.currentView()
	}
	// The completed render belongs to this reader even if another window
	// replaces the retained view before the HTTP response is written.
	for {
		if l.Ctx.Err() != nil {
			return l.currentView()
		}
		if l.begin() {
			return l.runWindow(l.Ctx, window)
		}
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
	baseRoot, baseRootInput, project, roster, page := l.model.BaseRoot, l.model.baseRootInput, l.model.Project, l.model.Roster, l.model.TeamPage
	launches, conversations := l.model.LaunchSessions, l.model.Conversations
	l.mu.Unlock()
	if baseRoot == "" {
		return !page.RecordReadError && len(page.Sessions) == 0
	}
	records, err := readTeamRecords(baseRoot)
	if err != nil || page.RecordReadError {
		return false
	}
	launchBySession := make(map[string]SessionInfo, len(launches))
	for _, launch := range launches {
		launchBySession[launch.Name] = launch
	}
	listedClosed := make(map[string]bool)
	for _, session := range page.Sessions {
		if session.Closed {
			listedClosed[session.Session] = true
		}
	}
	admission := readTeamAdmission(baseRoot, baseRootInput, roster, records)
	if page.ExecStoreReadError != admission.execStoreUnreadable {
		return false
	}
	expected := admission.sessions
	for session := range expected {
		if record, recorded := records[session]; recorded && record.closed && !listedClosed[session] {
			delete(expected, session)
		}
	}
	if !maps.Equal(page.coopExecSeats, admission.coopExecSeats) {
		return false
	}
	if len(expected) != len(page.Sessions) {
		return false
	}
	for _, session := range page.Sessions {
		if !expected[session.Session] {
			return false
		}
		record, recorded := records[session.Session]
		repo, created := teamRepoLabel(project, baseRoot), ""
		if recorded {
			repo, created = record.repo, record.created
		}
		launchView := sessionLaunchView{LeadHandle: session.LeadHandle}
		if launch, ok := launchBySession[session.Session]; ok {
			applyLaunchState(&launchView, launch, conversations)
		}
		if session.Closed != teamSessionClosed(record, recorded, launchView) {
			return false
		}
		if session.rosterOnly != admission.rosterOnly(session.Session, recorded) || session.launchUnreadable != (admission.launchUnreadable[session.Session] && !recorded) || session.Repo != repo || session.Created != created || session.RecordReadError != record.unreadable {
			return false
		}
	}
	return true
}

func (l *Live) currentView() liveView {
	l.mu.Lock()
	defer l.mu.Unlock()
	return liveView{model: l.model, modelJSON: l.modelJSON, paneJSON: l.paneJSON, page: l.page, seq: l.modelSeq}.copy()
}

func (l *Live) viewForWindow(window string) (liveView, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	view, ok := l.windowViews[window]
	if !ok || view.seq != l.modelSeq {
		return liveView{}, false
	}
	return view.copy(), true
}

func historyWindowInput(window string) string {
	if window = NormalizeHistoryWindow(window); window != "" {
		return window
	}
	return defaultHistoryWindow
}

func (l *Live) runWindow(ctx context.Context, window string) liveView {
	l.gateMu.RLock()
	defer l.gateMu.RUnlock()
	defer func() {
		l.mu.Lock()
		l.running = false
		close(l.refreshDone)
		l.refreshDone = nil
		l.mu.Unlock()
	}()
	start := time.Now()
	window = historyWindowInput(window)
	cfg := l.ReloadConfig()
	if l.onRequest && l.ReadyBytes != nil {
		l.mu.Lock()
		key := l.key
		l.mu.Unlock()
		if l.ReadyBytes(ctx, cfg.Board, key.generation, key.bucket) && l.teamRecordsReady() {
			l.mu.Lock()
			gateCurrent := key.gateRevision == l.gateRevision
			l.mu.Unlock()
			if gateCurrent && key.window == window {
				if view, ok := l.viewForWindow(window); ok {
					return view
				}
			}
		}
	}
	m := l.Build(ctx, cfg)
	if ctx.Err() != nil {
		// The view is ending; a model of cancelled reads is not kept.
		return l.currentView()
	}
	m = WithMachineHistoryWindow(m, window)
	// Stale reflects it on the live view's own clock. A page asks only for
	// this bounded model and pane; the full JSON is encoded by its own route.
	MarkStale(&m)
	// Live overlays own their item array; cached base models are reused.
	m.Inbox.Items = slices.Clone(m.Inbox.Items)
	if l.GateApprovals != nil {
		if err := l.GateApprovals(ctx, &m, l.Now()); err != nil {
			l.Logf("tool approval read failed: %v", err)
		}
	}
	if l.Dialogs != nil {
		if err := l.Dialogs(ctx, &m, l.Now()); err != nil {
			l.Logf("dialog read failed: %v", err)
		}
	}
	if l.SignoffReason != "" {
		SetSignoffUnavailable(&m, l.SignoffReason)
	}
	paneData, err := PaneJSON(m)
	if err != nil {
		l.Logf("refresh: pane not encoded: %v", err)
		return l.currentView()
	}
	m.RetroRunEnabled = m.RetroRunEnabled && l.retroRunEnabled()
	var page bytes.Buffer
	if err := writeLiveHTML(&page, m, l.WriteToken, l.AnswerNotice); err != nil {
		l.Logf("refresh: page not rendered: %v", err)
		return l.currentView()
	}
	l.mu.Lock()
	l.modelSeq++
	view := liveView{model: m, paneJSON: paneData, page: page.Bytes(), seq: l.modelSeq}
	if l.windowViews == nil {
		l.windowViews = make(map[string]liveView, 4)
	}
	l.windowViews[window] = view
	l.model, l.modelJSON, l.paneJSON, l.page = m, nil, paneData, page.Bytes()
	l.key = buildKey{generation: m.Generation, bucket: l.Now().Unix() / int64(ServeEvery/time.Second), gateRevision: l.gateRevision, config: cfg.Board, window: window}
	l.haveKey = true
	l.mu.Unlock()
	result := view.copy()
	l.Logf("refresh took %s", time.Since(start).Round(time.Millisecond))
	return result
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

func loopbackHostAlias(published, requested string) bool {
	publishedHost, publishedPort, publishedErr := net.SplitHostPort(published)
	requestedHost, requestedPort, requestedErr := net.SplitHostPort(requested)
	return publishedErr == nil && requestedErr == nil && publishedPort == requestedPort &&
		((publishedHost == "localhost" && requestedHost == "127.0.0.1") || (publishedHost == "127.0.0.1" && requestedHost == "localhost"))
}

const bareRootHelp = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="color-scheme" content="light dark"><meta name="referrer" content="no-referrer"><title>AMQ Board</title>
</head><body><main><p>AMQ Board</p><h1>Open your board with its private link.</h1>
<p>The board URL contains a secret token. This bare address shows no board data.</p>
<section><h2>Find your link</h2><p>On this machine, open <code>~/.amq/board/serve.json</code>. It holds <code>url</code> and <code>token</code>. Open <code>&lt;url&gt;/&lt;token&gt;/</code>.</p>
<p>If the board runs as a login service, <code>amq-board service status</code> prints its link in the project.</p>
<p>Or start a new board:</p><pre><code>amq-board serve</code></pre><p>In a terminal, the command prints the full private link.</p></section></main></body></html>`

// With ReadRequests each of the three read routes rebuilds first.

// Handler serves the live view. Tokenless GET / returns only static help.
// The tokenless /loopback-proof?<64 hex nonce> challenge is the only other
// exception; every board-data route lives under the token:
// /<token>/ (the page), /<token>/model.json (the last built model, the same
// JSON as `amq-board --json`), /<token>/pane.json (the bounded pane DTO),
// /<token>/review?event=<id> (the
// retained source of a current owner-audit question), and POST /<token>/actions. A
// path without the exact token is 404. A Host other than host or the same-port
// localhost/127.0.0.1 alias is refused against DNS rebinding. An authenticated
// action rechecks its published authority. Owner messages use literal stdin
// to checked base or team handles. Model changes also require an exact declared
// team and append their model history through the team package.
func (l *Live) Handler(token, host string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		if r.Host != host && !loopbackHostAlias(host, r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.URL.Path == LoopbackProofPath {
			ServeLoopbackProof(w, r, token)
			return
		}
		if r.URL.Path == "/" && r.Method == http.MethodGet {
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
			h.Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(bareRootHelp))
			return
		}
		seg, rest, slash := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if subtle.ConstantTimeCompare([]byte(seg), []byte(token)) != 1 {
			http.NotFound(w, r)
			return
		}
		if rest == "signoff/challenge" && r.URL.EscapedPath() == "/"+token+"/signoff/challenge" && r.URL.RawQuery == "" && !r.URL.ForceQuery && l.WriteToken != "" && (l.Submit != nil || l.DialogSignoff != nil) {
			l.handleSignoffChallenge(w, r, host)
			return
		}
		if rest == "signoff/verify" && r.URL.EscapedPath() == "/"+token+"/signoff/verify" && r.URL.RawQuery == "" && !r.URL.ForceQuery && l.WriteToken != "" && (l.Submit != nil || l.DialogSignoff != nil) {
			l.handleSignoffVerify(w, r, host)
			return
		}
		if rest == "signoff/cancel" && r.URL.EscapedPath() == "/"+token+"/signoff/cancel" && r.URL.RawQuery == "" && !r.URL.ForceQuery && l.WriteToken != "" && (l.Submit != nil || l.DialogSignoff != nil) {
			l.handleSignoffCancel(w, r, host)
			return
		}
		if rest == "signoff/answer" && r.URL.EscapedPath() == "/"+token+"/signoff/answer" && r.URL.RawQuery == "" && !r.URL.ForceQuery && l.WriteToken != "" && (l.Submit != nil || l.DialogSignoff != nil) {
			l.handleSignoffAnswer(w, r, host)
			return
		}
		if rest == "retro/run" && r.URL.EscapedPath() == "/"+token+"/retro/run" && r.URL.RawQuery == "" && !r.URL.ForceQuery && l.WriteToken != "" && l.RetroRun != nil {
			l.handleRetroRun(w, r, r.Host)
			return
		}
		if rest == "actions" && r.URL.EscapedPath() == "/"+token+"/actions" && r.URL.RawQuery == "" && !r.URL.ForceQuery && l.WriteToken != "" && (l.Submit != nil || l.Gate != nil || l.Dialog != nil) {
			l.handleAnswer(w, r, r.Host)
			return
		}
		if rest == "folders" && r.URL.EscapedPath() == "/"+token+"/folders" && l.WriteToken != "" {
			l.handleFolderBrowser(w, r, r.Host)
			return
		}
		if r.Method != http.MethodGet {
			h.Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		window := historyWindowInput(r.URL.Query().Get("history_window"))
		view := l.beforeRead(window)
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
			h.Set("Content-Security-Policy", liveCSP+"; frame-ancestors 'none'")
			h.Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(view.page)
		case "pane.json":
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
			h.Set("Content-Type", "application/json")
			_, _ = w.Write(view.paneJSON)
		case "model.json":
			data, seq := view.modelJSON, view.seq
			if data == nil {
				encoded, err := json.MarshalIndent(view.model, "", "  ")
				if err != nil {
					http.Error(w, "model not encoded", http.StatusInternalServerError)
					return
				}
				data = append(encoded, '\n')
				// Encoding does not block pages or panes. Retain only bytes of
				// the current generation; concurrent encodes are harmless.
				l.mu.Lock()
				if l.modelSeq == seq {
					l.modelJSON = bytes.Clone(data)
					if retained := l.windowViews[window]; retained.seq == seq {
						retained.modelJSON = bytes.Clone(data)
						l.windowViews[window] = retained
					}
				}
				l.mu.Unlock()
			}
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
			h.Set("Content-Type", "application/json")
			_, _ = w.Write(data)
		case "review":
			l.writeOwnerAuditReview(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}
