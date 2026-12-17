package board

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// liveFixture is a Live whose one source is an AMQ roster with alpha last
// seen 45 minutes ago, so a 30m liveness window shows alpha quiet and a 1h
// window shows it recent.
func liveFixture(t *testing.T, userPath string, logs *[]string, builds *int) *Live {
	t.Helper()
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	amq := Result{
		Status: StatusOK, ObservedAt: now,
		AMQ:    &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: "/q/s1"}}},
		Roster: []RosterEntry{{Session: "s1", Handle: "alpha", ValidHandle: true, Counted: true, PresenceStatus: "active", PresenceAgeSeconds: 45 * 60}},
	}
	return &Live{
		Load: func() (FileConfig, []string) { return LoadConfig(userPath, "") },
		Build: func(_ context.Context, cfg FileConfig, _ bool) Model {
			*builds++
			model := Build(Input{Results: []NamedResult{{Name: "amq", Result: amq}}, Config: cfg.Board, Now: now, Dir: "/work/proj"})
			model.Generation = 1
			model.PublishedAt = now.Add(-time.Minute)
			return model
		},
		Now:  func() time.Time { return now },
		Logf: func(format string, args ...any) { *logs = append(*logs, fmt.Sprintf(format, args...)) },
		Ctx:  context.Background(),
	}
}

func liveness(m Model) string {
	for _, rs := range m.Roster {
		for _, a := range append(rs.Agents, rs.Quiet...) {
			if a.Handle == "alpha" {
				return a.Liveness
			}
		}
	}
	return "absent"
}

// Design 13 row 7 and 8: serve re-reads board.json on every refresh; a
// valid edit applies without a restart, and a refused edit keeps the last
// good value (not the defaults) and is reported once.
func TestLiveReloadsConfigAndKeepsLastGoodOnRefusedEdit(t *testing.T) {
	userPath := filepath.Join(t.TempDir(), ConfigFile)
	write := func(s string) {
		if err := os.WriteFile(userPath, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var logs []string
	var builds int
	l := liveFixture(t, userPath, &logs, &builds)
	ctx := context.Background()

	write(`{"liveness_window": "30m"}`)
	l.Refresh(ctx, false)
	if got := liveness(l.model); got != "quiet" {
		t.Fatalf("30m window: alpha is %s, want quiet", got)
	}

	write(`{"liveness_window": "1h"}`)
	l.Refresh(ctx, false)
	if got := liveness(l.model); got != "recent" {
		t.Fatalf("after the edit to 1h: alpha is %s, want recent", got)
	}

	write(`{"liveness_window": "1h",`)
	l.Refresh(ctx, false)
	l.Refresh(ctx, false)
	if got := liveness(l.model); got != "recent" {
		t.Fatalf("after a refused edit: alpha is %s, want recent (the last good 1h, not the 30m default)", got)
	}
	refused := 0
	for _, line := range logs {
		if strings.Contains(line, "refused") {
			refused++
		}
	}
	if refused != 1 {
		t.Fatalf("refused edit reported %d times, want once: %q", refused, logs)
	}
	// Removed suggestion pins: an old board.json that still names its
	// provider keys yields a single one-shot warning through the loader.
	write(`{"suggestions":{"endpoint":"http://127.0.0.1:11434","model":"qwen3.5:4b","digest":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}}`)
	_ = l.ReloadConfig()
	warned := 0
	for _, line := range logs {
		if strings.Contains(line, "suggestions were removed") {
			warned++
		}
	}
	if warned < 1 {
		t.Fatalf("retired pin warning absent; logs: %q", logs)
	}
}

// Review of PR #2034: all three page-selection keys hot-reload together,
// and a later refused edit keeps the last accepted selection.
func TestLiveReloadsPageSelectionAndKeepsLastGood(t *testing.T) {
	userPath := filepath.Join(t.TempDir(), ConfigFile)
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(userPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var logs []string
	live := &Live{
		Load: func() (FileConfig, []string) { return LoadConfig(userPath, "") },
		Logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
	}
	write(`{"pages":["home"],"landing_view":"home","nav_layout":"top"}`)
	if got := live.ReloadConfig().Board; got.LandingView != "home" || got.NavLayout != "top" || strings.Join(got.Pages, ",") != "home" {
		t.Fatalf("initial page selection = %+v", got)
	}
	write(`{"pages":["decisions","inbox"],"landing_view":"inbox","nav_layout":"sidebar"}`)
	if got := live.ReloadConfig().Board; got.LandingView != "inbox" || got.NavLayout != "sidebar" || strings.Join(got.Pages, ",") != "decisions,inbox" {
		t.Fatalf("valid live page selection = %+v", got)
	}
	write(`{"pages":["home"],"landing_view":"mystery","nav_layout":"top"}`)
	if got := live.ReloadConfig().Board; got.LandingView != "inbox" || got.NavLayout != "sidebar" || strings.Join(got.Pages, ",") != "decisions,inbox" {
		t.Fatalf("refused live page selection = %+v, want last good", got)
	}
}

func TestBareRootExplainsHowToOpenBoard(t *testing.T) {
	const token, host = "read-only-test-token", "example.test"
	h := (&Live{page: []byte("private board page"), paneJSON: []byte("{}")}).Handler(token, host)
	response := httptest.NewRecorder()
	h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://"+host+"/", nil))
	body := response.Body.String()
	if response.Code != http.StatusOK {
		t.Fatalf("GET / = %d, want 200: %q", response.Code, body)
	}
	for _, want := range []string{"~/.amq/board/serve.json", "amq-board serve", "&lt;url&gt;/&lt;token&gt;/", "private"} {
		if !strings.Contains(body, want) {
			t.Errorf("GET / help does not contain %q: %q", want, body)
		}
	}
	if strings.Contains(body, token) || strings.Contains(body, "private board page") {
		t.Fatalf("GET / exposed private content: %q", body)
	}
	if strings.Contains(fmt.Sprint(response.Header()), token) || response.Header().Get("Location") != "" {
		t.Fatalf("GET / exposed a token or redirect in headers: %v", response.Header())
	}
	if got := response.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	const wantCSP = "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
	if got := response.Header().Get("Content-Security-Policy"); got != wantCSP {
		t.Errorf("Content-Security-Policy = %q, want %q", got, wantCSP)
	}
}

func TestTokenlessRequestsNeverReceiveBoardToken(t *testing.T) {
	const token, host = "read-only-test-token", "example.test"
	h := (&Live{page: []byte("page body"), paneJSON: []byte("{}")}).Handler(token, host)
	paths := []string{
		"/", "/pane.json", "/model.json", "/refresh", "/actions", "/not-a-route", "/wrong-token/team",
		"/team", "/team/", "/Team", "/TEAM", "//team", "/team?x",
		"/%2Fteam", "/team%2F", "/%2fteam", "/team%2f", "/x/../team", "/teams",
	}
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut} {
		for _, path := range paths {
			if method == http.MethodGet && path == "/" {
				continue
			}
			t.Run(method+path, func(t *testing.T) {
				response := httptest.NewRecorder()
				h.ServeHTTP(response, httptest.NewRequest(method, "http://"+host+path, nil))
				if response.Code != http.StatusNotFound || response.Header().Get("Location") != "" || strings.Contains(response.Body.String(), token) {
					t.Fatalf("anonymous response exposed %q: status=%d location=%q body=%q", token, response.Code, response.Header().Get("Location"), response.Body.String())
				}
			})
		}
	}
}

// Design 8 route contract (finding 15): board data routes need the token;
// without it model.json and refresh are 404 and a refresh is never started.
func TestDialogOnlyResolverKeepsActionsRouteOpen(t *testing.T) {
	const host = "127.0.0.1:4100"
	calls := 0
	live := &Live{WriteToken: "write-token", Dialog: func(context.Context, AnswerRequest) AnswerResult {
		calls++
		return AnswerResult{ID: "receipt", OK: true}
	}}
	body := `{"action":"dialog.answer","item":"request","expect":"sha256:` + strings.Repeat("0", 64) + `","option":"Deny"}`
	req := httptest.NewRequest(http.MethodPost, "http://"+host+"/read/actions", strings.NewReader(body))
	req.Host = host
	req.Header.Set("Origin", "http://"+host)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AMQ-Write-Token", "write-token")
	response := httptest.NewRecorder()
	live.Handler("read", host).ServeHTTP(response, req)
	if response.Code != http.StatusOK || calls != 1 {
		t.Fatalf("dialog-only action HTTP %d calls=%d body=%q", response.Code, calls, response.Body.String())
	}
}

func TestLiveRoutesNeedTheToken(t *testing.T) {
	const token, host = "0123456789abcdef0123456789abcdef", "127.0.0.1:4100"
	var logs []string
	var builds int
	l := liveFixture(t, filepath.Join(t.TempDir(), ConfigFile), &logs, &builds)
	l.Refresh(context.Background(), false)
	h := l.Handler(token, host)

	for _, tc := range []struct {
		path string
		want int
	}{
		{"/model.json", http.StatusNotFound},
		{"/pane.json", http.StatusNotFound},
		{"/0123456789abcdef0123456789abcdee/pane.json", http.StatusNotFound},
		{"/refresh", http.StatusNotFound},
		{"/0123456789abcdef0123456789abcdee/model.json", http.StatusNotFound},
		{"/0123456789abcdef0123456789abcdee/refresh", http.StatusNotFound},
		{"/" + token + "/team", http.StatusNotFound},
		{"/" + token + "/model.json", http.StatusOK},
		{"/" + token + "/pane.json", http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://"+host+tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("GET %s = %d, want %d", tc.path, rec.Code, tc.want)
		}
	}
	if builds != 1 {
		t.Fatalf("a request without the token started a refresh: %d builds, want 1", builds)
	}
	// Native-pane acceptance found the full export above 4 MiB. The cached
	// route and CLI encoder share a thin DTO and never include retained evidence.
	want, err := PaneJSON(l.model)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+host+"/"+token+"/pane.json", nil))
	if !bytes.Equal(rec.Body.Bytes(), want) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("pane route did not serve the shared cached projection")
	}
	model := Model{Generation: 7, GeneratedAt: time.Now(), PublishedAt: time.Now().Add(-time.Hour), Dir: "/work/" + strings.Repeat("long-project/", 30), Project: "project", Columns: []ColumnView{{ID: ColumnWaiting}, {ID: ColumnInFlight, Cards: make([]Card, 2)}, {ID: ColumnRequests, Cards: make([]Card, 3)}}, Requests: RequestView{Recent: []Request{{Message: Message{Body: strings.Repeat("retained evidence ", 300000)}}}}, Historical: []Card{{ID: "historical"}}}
	const exact = "amq thread --id 'a b'"
	for i := 0; i < 101; i++ {
		model.Columns[0].Cards = append(model.Columns[0].Cards, Card{ID: "task-a", Title: strings.Repeat("title", 50), Reason: Reason{Text: strings.Repeat("reason", 50)}, Actions: []Action{{Purpose: ActionOwnerMutation, Command: "amq-board cancel --task task-a"}, {Purpose: ActionContext, Command: exact}}})
	}
	// The projection lists the Inbox up to its cap: one pane row per item,
	// with the Inbox's read command and, when that fails, the first usable
	// Answer action. The first card's Inbox item carries a command that
	// fails validation, and that command must never reach the panel; the
	// second carries a valid one.
	model.Inbox.Items = make([]OwnerItem, len(model.Columns[0].Cards))
	model.Inbox.Items[0].Read = &Action{Purpose: ActionContext, Command: exact}
	model.Inbox.Items[0].Answer = []Action{{Purpose: ActionContext, Command: "read\nmutate"}}
	model.Inbox.Items[1].Read = &Action{Purpose: ActionContext, Command: "read\nmutate"}
	model.Inbox.Items[2].Read = &Action{Purpose: ActionContext, Command: strings.Repeat("a", 4097)}
	for i := 0; i < 34; i++ {
		model.Sources = append(model.Sources, SourceView{Name: strings.Repeat("source", 20), Status: StatusOK})
	}
	full, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if len(full) <= PaneJSONLimit {
		t.Fatal("fixture did not reproduce the oversized full export")
	}
	data, err := PaneJSON(model)
	if err != nil {
		t.Fatal(err)
	}
	var pane PaneModel
	if err = json.Unmarshal(data, &pane); err != nil {
		t.Fatal(err)
	}
	if len(data) >= PaneJSONLimit || bytes.Contains(data, []byte("retained evidence")) || pane.CurrentTotal != 106 || pane.WaitingTotal != 101 || len(pane.Waiting) != 100 || pane.WaitingOmitted != 1 || len(pane.Sources) != 32 || pane.SourcesOmitted != 2 || pane.Dir != projectLabel(model.Project, model.Dir) || pane.Project != projectLabel(model.Project, model.Dir) || !pane.PublishedAt.Equal(model.PublishedAt) {
		t.Fatal("pane lost accurate counts, identity, freshness or display bounds")
	}
	if pane.Waiting[0].Command != exact || pane.Waiting[1].Command != "" || pane.Waiting[2].Command != "" || utf8.RuneCountInString(pane.Waiting[0].Title) > 160 || utf8.RuneCountInString(pane.Waiting[0].Reason) > 160 {
		t.Fatal("pane offered an owner mutation, changed a command or exceeded display bounds")
	}
}

// Codex review of PR #1215: a refresh a press started ran on
// context.Background, so Ctrl-C neither cancelled its source commands nor
// waited for them. It runs under the view's context, and Wait returns once
// it has ended.
func TestLivePressedRefreshEndsWithTheView(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	cancelled := false
	l := &Live{
		Load: func() (FileConfig, []string) { return DefaultFileConfig(), nil },
		Build: func(c context.Context, _ FileConfig, _ bool) Model {
			close(started)
			select {
			case <-c.Done():
				cancelled = true
			case <-time.After(2 * time.Second):
			}
			return Model{}
		},
		Now:  time.Now,
		Logf: func(string, ...any) {},
		Ctx:  ctx,
	}
	if got := l.Request(); got != "started" {
		t.Fatalf("Request = %q, want started", got)
	}
	<-started
	cancel()
	l.Wait()
	if !cancelled {
		t.Fatal("the pressed refresh did not see the view end")
	}
}

// The request-driven serve: a read rebuilds on a new generation or a later
// clock bucket, and an unchanged key serves the retained bytes (x36b.16).
func TestLiveRequestDrivenReadHonoursTheBuildKey(t *testing.T) {
	const token, host = "0123456789abcdef0123456789abcdef", "127.0.0.1:4100"
	var logs []string
	var builds int
	l := liveFixture(t, filepath.Join(t.TempDir(), ConfigFile), &logs, &builds)
	ctx := context.Background()
	var probes int
	l.ReadyBytes = func(_ context.Context, cfg Config, generation uint64, bucket int64) bool {
		probes++
		return generation == l.model.Generation && bucket == l.Now().Unix()/int64(ServeEvery/time.Second)
	}
	l.ReadRequests()
	l.Refresh(ctx, false)
	h := l.Handler(token, host)
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+host+"/"+token+"/"+path, nil))
		return rec
	}
	if rec := get("pane.json"); rec.Code != http.StatusOK || builds != 1 {
		t.Fatalf("first read: code=%d builds=%d, want one served build", rec.Code, builds)
	}
	for i := 0; i < 5; i++ {
		get("pane.json")
		get("model.json")
		get("")
	}
	if builds != 1 {
		t.Fatalf("unchanged reads rebuilt: %d builds, want 1", builds)
	}
	l.mu.Lock()
	l.model.Generation = 2
	l.modelJSON = []byte(`{"generation":2}`)
	l.mu.Unlock()
	if rec := get("model.json"); builds != 2 {
		t.Fatalf("new generation: builds=%d, want 2", builds)
	} else if !bytes.Contains(rec.Body.Bytes(), []byte(`"generation": 1`)) {
		t.Fatal("the rebuilt model did not replace the changed bytes")
	}
	// The first read of a later minute bucket re-projects the same facts.
	now := l.Now().Add(6 * time.Minute)
	l.Now = func() time.Time { return now }
	get("pane.json")
	if builds != 3 {
		t.Fatalf("later bucket: builds=%d, want 3", builds)
	}
}

// The live page reads the publication error from pane.json, so a degraded
// source carries its detail there (audit 2026-11-10).
func TestPaneCarriesDegradedSourceDetail(t *testing.T) {
	sources := []SourceView{}
	for i := 0; i < 40; i++ {
		sources = append(sources, SourceView{Name: "ok", Status: StatusOK, Detail: "fine"})
	}
	sources = append(sources, SourceView{Name: "board-state", Status: StatusDegraded, Detail: "publication failed"})
	pane := ProjectPane(Model{Sources: sources})
	if len(pane.Sources) != paneSourceLimit || pane.Sources[0].Name != "board-state" || pane.Sources[0].Detail != "publication failed" || pane.Sources[1].Detail != "" {
		t.Fatalf("sources %+v", pane.Sources)
	}
}
