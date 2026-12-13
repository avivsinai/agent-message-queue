package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestRetroAskRoutesCountsPerSeat(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("AMQ_GLOBAL_ROOT", t.TempDir())
	t.Setenv("AM_ROOT", t.TempDir())
	bindingPath := filepath.Join(home, "remote", "binding.json")
	t.Setenv(binding.EnvPath, bindingPath)
	if err := os.MkdirAll(filepath.Dir(bindingPath), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	base := filepath.Join(home, "queue")
	sessionRoot := filepath.Join(base, "collab")
	if err := os.MkdirAll(sessionRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, record := range []binding.Binding{
		{Name: "coder-dialog", Carrier: binding.CarrierNative, Root: sessionRoot, Target: "claude:target-1", NativeSession: "native-1", Harness: "claude", BoundAt: now.Format(time.RFC3339)},
		{Name: "lead-dialog", Carrier: binding.CarrierMailbox, Root: sessionRoot, Handle: "lead", BoundAt: now.Format(time.RFC3339)},
		{Name: "ambiguous-dialog", Carrier: binding.CarrierNative, Root: sessionRoot, Target: "claude:target-2", NativeSession: "native-ambiguous", Harness: "claude", BoundAt: now.Format(time.RFC3339)},
		{Name: "base-dialog", Carrier: binding.CarrierMailbox, Root: base, Handle: "base-lead", BoundAt: now.Format(time.RFC3339)},
	} {
		if err := binding.WriteNamed(record); err != nil {
			t.Fatal(err)
		}
	}
	for i, bindingName := range []string{"lead-dialog", "coder-dialog", "ambiguous-dialog", "retired-dialog", "coder-dialog", "base-dialog"} {
		at := now.Add(-time.Duration(i+1) * time.Hour)
		if i == 4 {
			at = since.Add(-time.Hour)
		}
		if err := dialog.AppendHistory(dialog.HistoryEntry{ID: fmt.Sprintf("d-%032x", i+1), Binding: bindingName, Harness: "claude", Tool: "AskUserQuestion",
			OpenedAt: at.Add(-time.Minute), At: at, Outcome: "allowed", By: "terminal", Label: "private dialog prompt"}); err != nil {
			t.Fatal(err)
		}
	}
	state := board.Snapshot{Generation: 1, PublishedAt: now, Input: board.Input{Config: board.DefaultConfig(), Results: []board.NamedResult{{Name: "amq", Result: board.Result{AMQ: &board.AMQContext{
		BaseRoot: base,
		Sessions: []board.SessionInfo{{Name: "collab", Path: sessionRoot}},
		Conversations: []board.Conversation{
			{Session: "collab", Handle: "coder", Provider: "claude", ID: "native-1", State: "ready"},
			{Session: "collab", Handle: "coder", Provider: "claude", ID: "native-ambiguous", State: "ready"},
			{Session: "collab", Handle: "lead", Provider: "claude", ID: "native-ambiguous", State: "ready"},
		},
	}}}}}, Messages: map[string]board.Message{}}
	for _, message := range []board.Message{
		{ID: "q-lead", Session: "collab", From: "lead", To: []string{thread.HumanHandle}, Kind: format.KindQuestion, Created: now.Add(-2 * time.Hour).Format(time.RFC3339), Body: "private lead question"},
		{ID: "q-coder", Session: "collab", From: "coder", To: []string{thread.HumanHandle}, Kind: format.KindQuestion, Created: now.Add(-3 * time.Hour).Format(time.RFC3339), Body: "private coder question"},
		{ID: "q-peer", Session: "collab", From: "coder", To: []string{"lead"}, Kind: format.KindQuestion, Created: now.Add(-time.Hour).Format(time.RFC3339)},
		{ID: "q-owner", Session: "collab", From: thread.HumanHandle, To: []string{"coder"}, Kind: format.KindQuestion, Created: now.Add(-time.Hour).Format(time.RFC3339)},
		{ID: "q-old", Session: "collab", From: "lead", To: []string{thread.HumanHandle}, Kind: format.KindQuestion, Created: since.Add(-time.Hour).Format(time.RFC3339)},
		{ID: "q-base", From: "base-lead", To: []string{thread.HumanHandle}, Kind: format.KindQuestion, Created: now.Add(-2 * time.Hour).Format(time.RFC3339)},
	} {
		message.Namespace = base
		message.Root = sessionRoot
		message.Key = fmt.Sprintf("%s#%s", base, message.ID)
		state.Messages[message.Key] = message
	}
	want := []retroAskRouteSeat{
		{Handle: "base-lead", AMQQuestions: 1, DialogQuestions: 1},
		{Session: "collab", Handle: "coder", AMQQuestions: 1, DialogQuestions: 1},
		{Session: "collab", Handle: "lead", AMQQuestions: 1, DialogQuestions: 1},
		{Binding: "ambiguous-dialog", SeatUnresolved: true, DialogQuestions: 1},
		{Binding: "retired-dialog", SeatUnresolved: true, DialogQuestions: 1},
	}
	got, err := retroAskRoutes(state, since, now)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ask routes = %+v, %v; want %+v", got, err, want)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"private dialog prompt", "private lead question", "private coder question"} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("count report copied prompt text: %s", encoded)
		}
	}

	markers, err := os.ReadFile(filepath.Join("..", "..", "internal", "board", "testdata", "usage_privacy_markers.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		"Retro.AskRoutes[0].Session", "Retro.AskRoutes[0].Handle", "Retro.AskRoutes[0].Binding",
		"Retro.Comparison.CurrentAskRoutes[0].Session", "Retro.Comparison.CurrentAskRoutes[0].Handle", "Retro.Comparison.CurrentAskRoutes[0].Binding",
		"Retro.Comparison.PreviousAskRoutes[0].Session", "Retro.Comparison.PreviousAskRoutes[0].Handle", "Retro.Comparison.PreviousAskRoutes[0].Binding",
	} {
		if !strings.Contains(string(markers), `"`+field+`"`) {
			t.Errorf("privacy marker golden omits %s", field)
		}
	}

	cfg := board.FileConfig{Board: state.Input.Config}
	code := 0
	output := captureTestStdout(t, func() {
		code = retroPublishedAtReviews(state, cfg, "1d", true, false, false, board.Freshness{}, now)
	})
	if code != 0 {
		t.Fatalf("retro JSON exit = %d", code)
	}
	var document struct {
		AskRoutes []retroAskRouteSeat `json:"ask_routes"`
	}
	if err := json.Unmarshal([]byte(output), &document); err != nil || !reflect.DeepEqual(document.AskRoutes, want) {
		t.Fatalf("retro ask routes = %+v, %v; want %+v", document.AskRoutes, err, want)
	}
	text := captureTestStdout(t, func() {
		code = retroPublishedAtReviews(state, cfg, "1d", false, false, false, board.Freshness{}, now)
	})
	if code != 0 || !strings.Contains(text, "Ask routes:") || !strings.Contains(text, "collab/coder") || !strings.Contains(text, "ambiguous-dialog (seat unresolved)") || strings.Contains(text, "/base-lead") {
		t.Fatalf("retro text exit=%d output=%s", code, text)
	}
	if strings.Contains(text, "private dialog prompt") || strings.Contains(text, "private lead question") {
		t.Fatalf("retro text copied prompt text: %s", text)
	}
	comparison := captureTestStdout(t, func() {
		code = retroPublishedAtReviews(state, cfg, "1d", true, true, false, board.Freshness{}, now)
	})
	var compared struct {
		Current  []retroAskRouteSeat `json:"current_ask_routes"`
		Previous []retroAskRouteSeat `json:"previous_ask_routes"`
	}
	wantPrevious := []retroAskRouteSeat{{Session: "collab", Handle: "coder", DialogQuestions: 1}, {Session: "collab", Handle: "lead", AMQQuestions: 1}}
	if err := json.Unmarshal([]byte(comparison), &compared); err != nil || code != 0 || !reflect.DeepEqual(compared.Current, want) || !reflect.DeepEqual(compared.Previous, wantPrevious) {
		t.Fatalf("comparison exit=%d current=%+v previous=%+v err=%v", code, compared.Current, compared.Previous, err)
	}
}
