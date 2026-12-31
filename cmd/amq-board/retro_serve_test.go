package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	// The state keeps no retro document, so the row reads what each run computed.
	var computed *retroDocument
	compute := scheduler.compute
	scheduler.compute = func(ctx context.Context, now time.Time) (retroDocument, error) {
		view, err := compute(ctx, now)
		computed = &view
		return view, err
	}
	first := time.Date(2026, 11, 9, 6, 30, 0, 0, time.UTC)
	result, attempted, err := scheduler.Sync(context.Background(), first, time.UTC)
	if err != nil || !attempted || result.Result == nil || computed == nil || computed.Requests != 0 {
		t.Fatalf("first Retro = %+v, attempted %t, %v", result.Result, attempted, err)
	}
	if len(mail.sent()) != 0 {
		t.Fatalf("default Retro mail = %v, want opt-in", mail.sent())
	}
	second := first.AddDate(0, 0, 14)
	publishRetroServeRequest(t, store, second.Add(-time.Hour))
	computed = nil
	result, attempted, err = scheduler.Sync(context.Background(), second, time.UTC)
	if err != nil || !attempted || result.Result == nil || computed == nil || computed.Requests != 1 {
		t.Fatalf("second Retro = %+v, attempted %t, %v", result.Result, attempted, err)
	}
	open := 0
	for _, seat := range computed.Seats {
		open += seat.Open
	}
	if open != 1 {
		t.Fatalf("default open requests = %d, want 1", open)
	}
	if err := os.WriteFile(configPath, []byte(`{"obligation_max_age":"0","retro_mail":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	third := second.AddDate(0, 0, 14)
	computed = nil
	result, attempted, err = scheduler.Sync(context.Background(), third, time.UTC)
	if err != nil || !attempted || result.Result == nil || computed == nil {
		t.Fatalf("project-config Retro = %+v, attempted %t, %v", result.Result, attempted, err)
	}
	open = 0
	for _, seat := range computed.Seats {
		open += seat.Open
	}
	if open != 0 {
		t.Fatalf("project obligation_max_age was ignored: %d open", open)
	}
	if len(mail.sent()) != 1 {
		t.Fatalf("opt-in Retro mail = %v, want one slot", mail.sent())
	}
	// Review finding: PR #2767 review found that a refused retro_mail edit blocked every run instead of keeping the last good value.
	if err := os.WriteFile(configPath, []byte(`{"retro_mail":"yes","obligation_max_age":"0","liveness_window":"720h"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fourth := third.AddDate(0, 0, 14)
	if err := store.Commit(context.Background(), board.Acquisition{ProjectID: store.ProjectID}); err != nil {
		t.Fatal(err)
	}
	result, attempted, err = scheduler.Sync(context.Background(), fourth, time.UTC)
	if err != nil || !attempted || result.Result == nil || result.Result.Error != "" || len(mail.sent()) != 2 || scheduler.config.warning != retroMailConfigWarning {
		t.Fatalf("refused retro_mail edit = %+v, attempted %t, err %v, mail %v, warning %q", result.Result, attempted, err, mail.sent(), scheduler.config.warning)
	}
	firstRead := &retroScheduleConfigState{projectDir: project, home: project}
	firstRead.load()
	if firstRead.warning != retroMailInitialConfigWarning {
		t.Fatalf("initial refused retro_mail warning = %q", firstRead.warning)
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
	for i, test := range []struct {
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
			// Each row runs at its own due slot, a week after the last one.
			due := fourth.AddDate(0, 0, 7*(i+1))
			result, attempted, err = scheduler.Sync(context.Background(), due, time.UTC)
			if !attempted || err != nil || result.Result == nil || result.Result.Error != "" ||
				scheduler.config.cfg.Board.ObligationMaxAge != "0" || scheduler.config.warning != retroConfigWarning {
				t.Fatalf("refused config run = %+v, attempted %t, err %v, config %+v, warning %q", result.Result, attempted, err, scheduler.config.cfg.Board, scheduler.config.warning)
			}
			_, attempted, err = scheduler.Sync(context.Background(), due.Add(time.Hour), time.UTC)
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

// The board page has no Retro tab, so it has no Run now route: the scheduler
// runs the retro. The server gets its owner writes from the same wiring as
// amq-board serve, so a POST to retro/run is an unknown route.
func TestBoardHasNoRetroRunRoute(t *testing.T) {
	store, _ := retroServeStore(t)
	live := &board.Live{
		Ctx: t.Context(), Now: time.Now, WriteToken: "write-token",
		Load:  func() (board.FileConfig, []string) { return board.FileConfig{Board: board.DefaultConfig()}, nil },
		Build: func(context.Context, board.FileConfig) board.Model { return board.Model{Config: board.DefaultConfig()} },
		Logf:  func(string, ...any) {},
	}
	wireOwnerActions(t.Context(), live, store, newEnv(t.TempDir(), execRunner{}))
	if live.Submit == nil {
		t.Fatal("the serve wiring gave the page server no owner writes")
	}
	live.Refresh(t.Context())
	handler := live.Handler("read", "localhost:8080")
	post := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://localhost:8080/read/"+path, strings.NewReader(`{}`))
		req.Header.Set("Origin", "http://localhost:8080")
		req.Header.Set("X-AMQ-Write-Token", "write-token")
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	unknown, retro := post("no-such-route"), post("retro/run")
	if retro.Code == http.StatusOK || retro.Code != unknown.Code || retro.Body.String() != unknown.Body.String() {
		t.Fatalf("POST retro/run = %d %q, unknown route = %d %q", retro.Code, retro.Body.String(), unknown.Code, unknown.Body.String())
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
	if _, attempted, err := scheduler.Sync(t.Context(), initial.PublishedAt.Add(time.Minute), time.UTC); !attempted || !errors.Is(err, board.ErrProjectChanged) {
		t.Fatalf("replacement write = attempted %t, err %v; want ErrProjectChanged", attempted, err)
	}
}

func TestServeLoadSyncsStoredRetro(t *testing.T) {
	store, initial := retroServeStore(t)
	mail := &retroScheduleFakeMail{labels: map[string]bool{}}
	cache := &serveSnapshot{store: &store, now: time.Now, generation: initial.Generation,
		retro: retroScheduleTestScheduler(newRetroScheduleStore(store.Dir), mail, nil)}
	cache.load(context.Background(), board.DefaultFileConfig(), t.Logf, func() {})
	stored, err := newRetroScheduleStore(store.Dir).Load()
	if err != nil || stored.Result == nil || stored.LastSlot == nil || stored.Result.Error != "" {
		t.Fatalf("stored Retro = %+v, %v", stored, err)
	}
	if len(mail.sent()) != 1 {
		t.Fatalf("scheduled mail = %v, want one slot", mail.sent())
	}
	// No page shows the retro. A corrupt claim and a refused setting reach the board log.
	claim := retroScheduleClaim{Schema: "unsupported", Token: "bad", ClaimedAt: time.Now()}
	if err := writeRetroScheduleJSON(newRetroScheduleStore(store.Dir).claimPath(), claim); err != nil {
		t.Fatal(err)
	}
	cache = &serveSnapshot{store: &store, now: func() time.Time { return time.Now().AddDate(0, 0, 14) }, generation: initial.Generation,
		retro: retroScheduleTestScheduler(newRetroScheduleStore(store.Dir), mail, nil)}
	if err := os.WriteFile(filepath.Join(store.Dir, ".amq", "board.json"), []byte(`{"retro_mail":"yes"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var logged strings.Builder
	cache.load(context.Background(), board.DefaultFileConfig(), func(format string, args ...any) { fmt.Fprintf(&logged, format+"\n", args...) }, func() {})
	if !strings.Contains(logged.String(), "Retro schedule did not run") || strings.Count(logged.String(), retroMailInitialConfigWarning) != 1 {
		t.Fatalf("serve log = %q", logged.String())
	}
}
