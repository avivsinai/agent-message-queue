package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

const answerTextMaxBytesForTest = 64 << 10

type dialogHTTPFixture struct {
	handler http.Handler
	dir     string
	id      string
	item    string
	digest  string
}

func newDialogHTTPFixture(t *testing.T, kind string) dialogHTTPFixture {
	t.Helper()
	clearAgentSessionForTest(t)
	base := t.TempDir()
	t.Setenv(binding.EnvPath, filepath.Join(t.TempDir(), "binding.json"))
	if err := binding.WriteNamed(binding.Binding{Name: "dialog-http", Carrier: binding.CarrierMailbox, Root: base, Handle: "agent", BoundAt: "2026-12-15T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	dir, err := dialog.DirFor("dialog-http")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: kind, Text: "Which database?", OpenedAt: now, FreeText: true,
		Options: []dialog.Option{{N: 1, Label: "Postgres"}, {N: 2, Label: "SQLite"}}}
	if kind == dialog.HistoryKindPermission {
		req.Text = "$ private-tool-input"
		req.FreeText = false
		req.Options = []dialog.Option{{N: 1, Label: "Allow once", Value: "allow", Scope: dialog.ScopeOnce}, {N: 2, Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}
	}
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	items, err := board.OpenDialogs(dir, now)
	if err != nil || len(items) != 1 {
		t.Fatalf("OpenDialogs = %+v, %v", items, err)
	}
	rootID, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, rootID, "fixture-host")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	env := board.Env{Dir: base, Now: func() time.Time { return now }, Run: execRunner{}}
	build := func(ctx context.Context) board.Model {
		state, err := store.ReadContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return state.Project(board.DefaultConfig(), now, "test")
	}
	live := &board.Live{WriteToken: "fixture-write-authority", Dialogs: dialogCards, Dialog: ownerDialog(t.Context(), store, env, dialogCards), Now: env.Now, Ctx: t.Context(),
		Load: func() (board.FileConfig, []string) { return board.FileConfig{Board: board.DefaultConfig()}, nil },
		Build: func(ctx context.Context, _ board.FileConfig, _ bool) board.Model {
			return build(ctx)
		}, Logf: func(string, ...any) {}}
	live.Refresh(t.Context(), false)
	return dialogHTTPFixture{handler: live.Handler("read", actionHost), dir: dir, id: req.ID, item: "agent-dialog/" + req.ID, digest: items[0].Digest}
}

func (f dialogHTTPFixture) post(t *testing.T, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "http://"+actionHost+"/read/actions", strings.NewReader(string(raw)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://"+actionHost)
	r.Header.Set("X-AMQ-Write-Token", "fixture-write-authority")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func (f dialogHTTPFixture) answerFields(option, text string) map[string]string {
	fields := map[string]string{"action": "dialog.answer", "item": f.item, "expect": f.digest}
	if option != "" {
		fields["option"] = option
	} else {
		fields["text"] = text
	}
	return fields
}

func requireDialogHTTPNoAnswer(t *testing.T, f dialogHTTPFixture) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(f.dir, "answers", f.id+".json")); !os.IsNotExist(err) {
		t.Fatalf("answer file exists: %v", err)
	}
}

func TestDialogHTTPOrdinaryAnswerUsesExistingAuthorityChecks(t *testing.T) {
	f := newDialogHTTPFixture(t, dialog.HistoryKindQuestion)
	r := httptest.NewRequest(http.MethodPost, "http://"+actionHost+"/read/actions", strings.NewReader(`{"action":"dialog.answer","item":"`+f.item+`","expect":"`+f.digest+`","option":"SQLite"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://"+actionHost)
	r.Header.Set("X-AMQ-Write-Token", "wrong")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("bad token status = %d, want 403", w.Code)
	}
	requireDialogHTTPNoAnswer(t, f)

	foreign := f.answerFields("SQLite", "")
	raw, _ := json.Marshal(foreign)
	r = httptest.NewRequest(http.MethodPost, "http://"+actionHost+"/read/actions", strings.NewReader(string(raw)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://evil.example")
	r.Header.Set("X-AMQ-Write-Token", "fixture-write-authority")
	w = httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("foreign Origin status = %d, want 403", w.Code)
	}
	requireDialogHTTPNoAnswer(t, f)

	response := f.post(t, f.answerFields("SQLite", ""))
	if response.Code != http.StatusOK {
		t.Fatalf("ordinary answer = %d %s", response.Code, response.Body.String())
	}
	_, _, answer, _, err := dialog.Lookup(f.dir, f.id)
	if err != nil || answer == nil || answer.Option != 2 || answer.By != dialog.ByBoard {
		t.Fatalf("answer = %+v, %v; want SQLite by board", answer, err)
	}
}

// Board security review: crafted Allow is 403 with no file.
func TestDialogHTTPPermissionAllowForbiddenAndDenyAllowed(t *testing.T) {
	f := newDialogHTTPFixture(t, dialog.HistoryKindPermission)
	response := f.post(t, f.answerFields("Allow once", ""))
	if response.Code != http.StatusForbidden {
		t.Fatalf("Allow = %d %s; want 403", response.Code, response.Body.String())
	}
	requireDialogHTTPNoAnswer(t, f)
	response = f.post(t, f.answerFields("Deny", ""))
	if response.Code != http.StatusOK {
		t.Fatalf("Deny = %d %s", response.Code, response.Body.String())
	}
	_, _, answer, _, err := dialog.Lookup(f.dir, f.id)
	if err != nil || answer == nil || answer.Option != 2 || answer.By != dialog.ByBoard {
		t.Fatalf("Deny answer = %+v, %v", answer, err)
	}
}

// Dialog answer review: the existing text cap applies at the same byte boundary.
func TestDialogHTTPFreeTextLimitAndControls(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want int
	}{
		{name: "at cap", text: strings.Repeat("x", answerTextMaxBytesForTest), want: http.StatusOK},
		{name: "over cap", text: strings.Repeat("x", answerTextMaxBytesForTest+1), want: http.StatusBadRequest},
		{name: "control", text: "bad\x00text", want: http.StatusConflict},
		{name: "bidi control", text: "bad\u202etext", want: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDialogHTTPFixture(t, dialog.HistoryKindQuestion)
			response := f.post(t, f.answerFields("", tc.text))
			if response.Code != tc.want {
				t.Fatalf("status = %d, want %d", response.Code, tc.want)
			}
			if tc.want != http.StatusOK {
				requireDialogHTTPNoAnswer(t, f)
			}
		})
	}
}

func TestDialogHTTPStaleDigestAndTerminalActionWriteNothing(t *testing.T) {
	f := newDialogHTTPFixture(t, dialog.HistoryKindQuestion)
	fields := f.answerFields("SQLite", "")
	fields["expect"] = "sha256:" + strings.Repeat("0", 64)
	if response := f.post(t, fields); response.Code != http.StatusConflict {
		t.Fatalf("stale digest = %d %s; want 409", response.Code, response.Body.String())
	}
	requireDialogHTTPNoAnswer(t, f)
	if response := f.post(t, map[string]string{"action": "dialog.terminal", "item": f.item, "expect": f.digest}); response.Code != http.StatusBadRequest {
		t.Fatalf("terminal action = %d %s; want 400", response.Code, response.Body.String())
	}
	requireDialogHTTPNoAnswer(t, f)
}
