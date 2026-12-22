package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func retroServeStore(t *testing.T) (board.Store, board.Snapshot) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	base := t.TempDir()
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	store.ProjectID = initial.ProjectID
	return store, initial
}

func publishRetroServeRequest(t *testing.T, store board.Store, now time.Time) {
	t.Helper()
	entry := thread.Entry{ID: "retro-request", Thread: "retro", Kind: "question", From: "user", To: []string{"lead"}, Body: "Question?", Created: now.Format(time.RFC3339Nano)}
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	message := board.MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, hex.EncodeToString(sum[:]))
	if err := store.Commit(context.Background(), board.Acquisition{ProjectID: store.ProjectID, Messages: []board.Message{message}, Evidence: [][]byte{raw}}); err != nil {
		t.Fatal(err)
	}
}

func TestProductionRetroUsesCurrentStateAndProjectConfig(t *testing.T) {
	store, _ := retroServeStore(t)
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(project, ".amq", "board.json")
	if err := os.WriteFile(configPath, []byte(`{"pages":["home","decisions","inbox"],"landing_view":"home"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mail := &retroScheduleFakeMail{labels: map[string]bool{}}
	scheduler := newProductionRetroScheduler(store, project, nil)
	scheduler.mail = mail
	first := time.Date(2026, 11, 9, 6, 30, 0, 0, time.UTC)
	result, attempted, err := scheduler.Sync(context.Background(), first, time.UTC)
	if err != nil || !attempted || result.Result == nil || result.Result.View == nil || result.Result.View.Requests != 0 {
		t.Fatalf("first Retro = %+v, attempted %t, %v", result.Result, attempted, err)
	}
	if len(mail.sent()) != 0 {
		t.Fatalf("default Retro mail = %v, want opt-in", mail.sent())
	}
	second := first.AddDate(0, 0, 14)
	publishRetroServeRequest(t, store, second.Add(-time.Hour))
	result, attempted, err = scheduler.Sync(context.Background(), second, time.UTC)
	if err != nil || !attempted || result.Result == nil || result.Result.View == nil || result.Result.View.Requests != 1 {
		t.Fatalf("second Retro = %+v, attempted %t, %v", result.Result, attempted, err)
	}
	open := 0
	for _, seat := range result.Result.View.Seats {
		open += seat.Open
	}
	if open != 1 {
		t.Fatalf("default open requests = %d, want 1", open)
	}
	if err := os.WriteFile(configPath, []byte(`{"obligation_max_age":"0","retro_mail":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	third := second.AddDate(0, 0, 14)
	result, attempted, err = scheduler.Sync(context.Background(), third, time.UTC)
	if err != nil || !attempted || result.Result == nil || result.Result.View == nil {
		t.Fatalf("project-config Retro = %+v, attempted %t, %v", result.Result, attempted, err)
	}
	open = 0
	for _, seat := range result.Result.View.Seats {
		open += seat.Open
	}
	if open != 0 {
		t.Fatalf("project obligation_max_age was ignored: %d open", open)
	}
	if len(mail.sent()) != 1 {
		t.Fatalf("opt-in Retro mail = %v, want one slot", mail.sent())
	}
	// Review finding: PR #2767 review found that serve Run now started with empty config state.
	t.Run("manual serve run keeps cached config", func(t *testing.T) {
		if err := os.WriteFile(configPath, []byte(`{"obligation_max_age":"later","liveness_window":"720h"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		manual := newProductionRetroScheduler(store, project, nil)
		serveCache := &serveSnapshot{retro: scheduler}
		serveCache.copyRetroConfig(manual)
		manualResult, attempted, err := manual.RunNow(context.Background(), third.Add(time.Hour), time.UTC)
		open := 0
		if manualResult.Result != nil && manualResult.Result.View != nil {
			for _, seat := range manualResult.Result.View.Seats {
				open += seat.Open
			}
		}
		if !attempted || err != nil || open != 0 || manual.config.cfg.Board.ObligationMaxAge != "0" || manual.config.warning != retroConfigWarning {
			t.Fatalf("manual cached config = %+v, attempted %t, err %v, open %d, config %+v, warning %q", manualResult.Result, attempted, err, open, manual.config.cfg.Board, manual.config.warning)
		}
	})
	// Review finding: PR #2767 review found that a refused retro_mail edit blocked every run instead of keeping the last good value.
	if err := os.WriteFile(configPath, []byte(`{"retro_mail":"yes","obligation_max_age":"0","liveness_window":"720h"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fourth := third.AddDate(0, 0, 14)
	if err := store.Commit(context.Background(), board.Acquisition{ProjectID: store.ProjectID}); err != nil {
		t.Fatal(err)
	}
	result, attempted, err = scheduler.Sync(context.Background(), fourth, time.UTC)
	if err != nil || !attempted || result.Result == nil || result.Result.View == nil || len(mail.sent()) != 2 || scheduler.config.warning != retroMailConfigWarning {
		t.Fatalf("refused retro_mail edit = %+v, attempted %t, err %v, mail %v, warning %q", result.Result, attempted, err, mail.sent(), scheduler.config.warning)
	}
	page := retroSchedulePage(result)
	scheduler.applyConfigWarning(page)
	var pageHTML strings.Builder
	if err := board.WriteHTML(&pageHTML, board.Model{Config: board.DefaultConfig(), Retro: page}, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pageHTML.String(), retroMailConfigWarning) {
		t.Fatal("refused retro_mail edit has no visible Retro warning")
	}
	firstRead := &retroScheduleConfigState{projectDir: project, home: project}
	firstRead.load()
	if firstRead.warning != retroMailInitialConfigWarning {
		t.Fatalf("initial refused retro_mail warning = %q", firstRead.warning)
	}
	_, attempted, err = scheduler.RunNow(context.Background(), fourth.Add(time.Hour), time.UTC)
	if !attempted || err != nil || len(mail.sent()) != 2 {
		t.Fatalf("manual run with refused retro_mail edit = attempted %t, err %v, mail %v", attempted, err, mail.sent())
	}
	runner := &retroMailRunner{}
	production := newProductionRetroScheduler(store, project, runner)
	if err := store.Commit(context.Background(), board.Acquisition{ProjectID: store.ProjectID, NotifierHandle: "fresh-notifier"}); err != nil {
		t.Fatal(err)
	}
	if err := production.mail.SendRetro(context.Background(), "retro-slot-notifier"); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 1 || !strings.Contains(strings.Join(runner.calls[0], " "), "--me fresh-notifier") {
		t.Fatalf("runtime notifier argv = %v", runner.calls)
	}
	for _, test := range []struct {
		name     string
		contents string
	}{
		{name: "unreadable config", contents: "{"},
		{name: "invalid obligation", contents: `{"obligation_max_age":"later","liveness_window":"720h"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(configPath, []byte(test.contents), 0o600); err != nil {
				t.Fatal(err)
			}
			result, attempted, err = scheduler.RunNow(context.Background(), fourth.Add(time.Hour), time.UTC)
			if !attempted || err != nil || result.Result == nil || result.Result.View == nil ||
				scheduler.config.cfg.Board.ObligationMaxAge != "0" || scheduler.config.warning != retroConfigWarning {
				t.Fatalf("refused config run = %+v, attempted %t, err %v, config %+v, warning %q", result.Result, attempted, err, scheduler.config.cfg.Board, scheduler.config.warning)
			}
			_, attempted, err = scheduler.Sync(context.Background(), fourth.Add(time.Hour), time.UTC)
			if attempted || err != nil || scheduler.config.warning != retroConfigWarning {
				t.Fatalf("not-due Sync with refused config = attempted %t, err %v, warning %q", attempted, err, scheduler.config.warning)
			}
		})
	}
	// Review finding: PR #2767 review found that a refused first value was called last good on the next read.
	firstObligation := &retroScheduleConfigState{projectDir: project, home: project}
	firstObligation.load()
	firstObligation.load()
	if firstObligation.hasObligationMaxAge || firstObligation.warning != retroConfigInitialWarning {
		t.Fatalf("repeated initial refusal = has value %t, warning %q", firstObligation.hasObligationMaxAge, firstObligation.warning)
	}
}

// Review finding: a seat-pinned board accepted retro/run with HTTP 200 instead of refusing it with 403.
func TestRetroRunUsesFullOwnerWriteGuard(t *testing.T) {
	store, _ := retroServeStore(t)
	for _, test := range []struct {
		name       string
		agentEnv   bool
		seatPinned bool
		badRoot    bool
		wantStatus int
		wantCalls  int
	}{
		{name: "owner allowed", wantStatus: http.StatusOK, wantCalls: 1},
		{name: "runner agent marker", agentEnv: true, wantStatus: http.StatusForbidden},
		{name: "seat pinned", seatPinned: true, wantStatus: http.StatusForbidden},
		{name: "owner guard root mismatch", badRoot: true, wantStatus: http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			clearBoardOwnerIdentity(t)
			runner := execRunner{}
			if test.agentEnv {
				runner.amqEnv = []string{"CLAUDECODE=1"}
			}
			if test.seatPinned {
				runner.initialActor = "coder"
			}
			env := board.Env{Run: runner}
			root := store.BaseRoot
			if test.badRoot {
				root = t.TempDir()
			}
			t.Setenv("AM_ROOT", root)
			calls := 0
			live := board.Live{
				Ctx: t.Context(), Now: time.Now, WriteToken: "write-token",
				AnswerNotice: ownerAnswerNotice(env), OwnerWriteRefusal: liveOwnerWriteRefusal(store, env),
				RetroRun: func(context.Context) (bool, error) { calls++; return true, nil },
				Load:     func() (board.FileConfig, []string) { return board.FileConfig{Board: board.DefaultConfig()}, nil },
				Build: func(context.Context, board.FileConfig) board.Model {
					return board.Model{Config: board.DefaultConfig(), RetroRunEnabled: true, Retro: &board.RetroScheduleData{View: &board.RetroView{}}}
				},
				Logf: func(string, ...any) {},
			}
			live.Refresh(t.Context())
			handler := live.Handler("read", "localhost:8080")
			page := httptest.NewRecorder()
			handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "http://localhost:8080/read/", nil))
			if button := strings.Contains(page.Body.String(), "data-retro-run>"); button != (test.wantStatus == http.StatusOK) {
				t.Fatalf("Run now button = %t, want %t", button, test.wantStatus == http.StatusOK)
			}
			req := httptest.NewRequest(http.MethodPost, "http://localhost:8080/read/retro/run", strings.NewReader(`{}`))
			req.Header.Set("Origin", "http://localhost:8080")
			req.Header.Set("X-AMQ-Write-Token", "write-token")
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != test.wantStatus || calls != test.wantCalls {
				t.Fatalf("POST status = %d, calls = %d; want %d, %d: %s", response.Code, calls, test.wantStatus, test.wantCalls, response.Body.String())
			}
		})
	}
}

func TestServeWriteStoreRejectsProjectReplacement(t *testing.T) {
	store, initial := retroServeStore(t)
	store.ProjectID = ""
	project, err := store.ReadProjectID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	store.ProjectID = project
	scheduler := newProductionRetroScheduler(store, t.TempDir(), nil)

	moved := store.Dir + ".moved"
	if err := os.Rename(store.Dir, moved); err != nil {
		t.Fatal(err)
	}
	replacementStore := store
	replacementStore.ProjectID = ""
	if err := replacementStore.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	replacement, err := replacementStore.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if replacement.ProjectID == initial.ProjectID {
		t.Fatal("replacement retained the original project identity")
	}
	if _, attempted, err := scheduler.RunNow(t.Context(), initial.PublishedAt.Add(time.Minute), time.UTC); !attempted || !errors.Is(err, board.ErrProjectChanged) {
		t.Fatalf("replacement write = attempted %t, err %v; want ErrProjectChanged", attempted, err)
	}
}

func TestServeLoadSyncsAndRendersStoredRetro(t *testing.T) {
	store, initial := retroServeStore(t)
	mail := &retroScheduleFakeMail{labels: map[string]bool{}}
	cache := &serveSnapshot{store: &store, now: time.Now, generation: initial.Generation,
		retro: retroScheduleTestScheduler(newRetroScheduleStore(store.Dir), mail, nil)}
	model := cache.load(context.Background(), board.DefaultFileConfig(), t.Logf, func() {})
	if model.Retro == nil || model.Retro.View == nil || model.Retro.View.Requests != 1 || !model.RetroRunEnabled {
		t.Fatalf("served Retro = %+v", model.Retro)
	}
	stored, err := newRetroScheduleStore(store.Dir).Load()
	if err != nil || stored.Result == nil || stored.Result.View == nil {
		t.Fatalf("stored Retro = %+v, %v", stored, err)
	}
	if len(mail.sent()) != 1 {
		t.Fatalf("scheduled mail = %v, want one slot", mail.sent())
	}
	// Review finding: a corrupt claim was only logged and disappeared from Work > Retro.
	claim := retroScheduleClaim{Schema: "unsupported", Token: "bad", ClaimedAt: time.Now()}
	if err := writeRetroScheduleJSON(newRetroScheduleStore(store.Dir).claimPath(), claim); err != nil {
		t.Fatal(err)
	}
	cache = &serveSnapshot{store: &store, now: func() time.Time { return time.Now().AddDate(0, 0, 14) }, generation: initial.Generation,
		retro: retroScheduleTestScheduler(newRetroScheduleStore(store.Dir), mail, nil)}
	model = cache.load(context.Background(), board.DefaultFileConfig(), t.Logf, func() {})
	if model.Retro == nil || model.Retro.View == nil || model.Retro.View.Requests != 1 || !strings.Contains(model.Retro.Error, "Retro schedule did not run") {
		t.Fatalf("Retro with corrupt claim = %+v", model.Retro)
	}
}
