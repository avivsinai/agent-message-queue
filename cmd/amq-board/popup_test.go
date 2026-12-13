package main

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestPopupButtonsAlwaysDefaultToOpenBoard(t *testing.T) {
	for _, tc := range []struct {
		name string
		item board.OwnerItem
		want []string
	}{
		{name: "one option", item: board.OwnerItem{Options: []board.OwnerOption{{Label: "Keep"}}}, want: []string{"Open board", "Keep"}},
		{name: "two options", item: board.OwnerItem{Options: []board.OwnerOption{{Label: "Keep"}, {Label: "Not yet"}}}, want: []string{"Open board", "Keep", "Not yet"}},
		{name: "three options", item: board.OwnerItem{Options: []board.OwnerOption{{Label: "A"}, {Label: "B"}, {Label: "C"}}}, want: []string{"Open board"}},
		{name: "no options", item: board.OwnerItem{}, want: []string{"Open board"}},
		{name: "one-way door", item: board.OwnerItem{Door: "one-way", Options: []board.OwnerOption{{Label: "Ship"}}}, want: []string{"Open board"}},
		{name: "option duplicates default", item: board.OwnerItem{Options: []board.OwnerOption{{Label: "open board"}, {Label: "Ship"}}}, want: []string{"Open board"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := popupButtons(tc.item); !reflect.DeepEqual(got, tc.want) || got[0] != popupOpenBoard {
				t.Fatalf("popupButtons = %v, want %v with Open board first", got, tc.want)
			}
		})
	}
	t.Run("unicode lookalikes", func(t *testing.T) {
		for _, label := range []string{"Open\u00a0board", "Open\u200bboard", "Open\u2009board"} {
			item := board.OwnerItem{Options: []board.OwnerOption{{Label: label}, {Label: "Ship"}}}
			if got := popupButtons(item); !reflect.DeepEqual(got, []string{"Open board"}) {
				t.Errorf("popupButtons(%q) = %v, normalized %q, want Open board only", label, got, normalizePopupLabel(label))
			}
		}
	})
}

func TestPopupCandidatesFilterAndNeverRepeat(t *testing.T) {
	items := []board.OwnerItem{
		{ID: "q1", Kind: "question", Blocking: true},
		{ID: "q2", Kind: "question"},
		{ID: "r1", Kind: "review_request", Blocking: true},
	}
	seen := map[string]bool{}
	first := popupCandidates(items, seen)
	if len(first) != 1 || first[0].ID != "q1" {
		t.Fatalf("first candidates = %v, want q1 only", first)
	}
	if second := popupCandidates(items, seen); len(second) != 0 {
		t.Fatalf("repeated candidates = %v, want none", second)
	}
}

func TestPopupPassBadPassPreservesQueueAndOffCancels(t *testing.T) {
	cfg := board.DefaultConfig()
	cfg.Notifications.Popup = board.NotificationPopupBlocking
	for _, tc := range []struct {
		name    string
		passErr error
		state   board.Snapshot
	}{
		{name: "failed pass", passErr: errors.New("degraded")},
		{name: "degraded history", state: board.Snapshot{Input: board.Input{Results: []board.NamedResult{
			{Name: "amq", Result: board.Result{Status: board.StatusOK}},
			{Name: "amq-history", Result: board.Result{Status: board.StatusDegraded, ReadFailed: true}},
		}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newQuestionPopup(nil, nil)
			p.platform = "darwin"
			p.enabled = true
			p.pending = []board.OwnerItem{{ID: "q2"}}
			p.seen = map[string]bool{"q1": true, "q2": true}
			cancelled := 0
			p.cancel = func() { cancelled++ }
			p.pass(context.Background(), tc.state, tc.passErr, cfg)
			if len(p.pending) != 1 || cancelled != 0 || !p.enabled || !p.seen["q1"] || !p.seen["q2"] {
				t.Fatalf("bad pass changed popup state: pending=%v cancelled=%d enabled=%v seen=%v", p.pending, cancelled, p.enabled, p.seen)
			}
		})
	}
	p := newQuestionPopup(nil, nil)
	p.platform = "darwin"
	p.enabled = true
	p.pending = []board.OwnerItem{{ID: "q2"}}
	cancelled := 0
	p.cancel = func() { cancelled++ }
	p.view.Generation = 99
	cfg.Notifications.Popup = "off"
	p.pass(context.Background(), board.Snapshot{}, nil, cfg)
	if len(p.pending) != 0 || cancelled != 1 || p.enabled || p.view.Generation != 0 {
		t.Fatalf("off did not cancel: pending=%v cancelled=%d enabled=%v view=%d", p.pending, cancelled, p.enabled, p.view.Generation)
	}
	healthy := board.Snapshot{Generation: 1, Input: board.Input{Results: []board.NamedResult{
		{Name: "amq", Result: board.Result{Status: board.StatusOK}},
		{Name: "amq-history", Result: board.Result{Status: board.StatusOK}},
	}}}
	p = newQuestionPopup(nil, nil)
	p.platform = "linux"
	cfg.Notifications.Popup = board.NotificationPopupBlocking
	p.pass(context.Background(), healthy, nil, cfg) // nil run proves no projection or version read
}

func TestPopupRejectsMismatchedView(t *testing.T) {
	healthy := board.Snapshot{Generation: 7, Input: board.Input{Results: []board.NamedResult{
		{Name: "amq", Result: board.Result{Status: board.StatusOK}},
		{Name: "amq-history", Result: board.Result{Status: board.StatusOK}},
	}}}
	if !popupSameHealthyPublication(healthy, healthy) {
		t.Fatal("same healthy publication refused")
	}
	wrongGeneration := healthy
	wrongGeneration.Generation++
	if popupSameHealthyPublication(healthy, wrongGeneration) {
		t.Fatal("newer generation accepted")
	}
	degraded := healthy
	degraded.Input.Results = append([]board.NamedResult(nil), healthy.Input.Results...)
	degraded.Input.Results[1].Result.Status = board.StatusDegraded
	if popupSameHealthyPublication(healthy, degraded) {
		t.Fatal("degraded view accepted")
	}
}

func TestQuestionPopupRunsOneAtATimeAndOffCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan string, 2)
	release := make(chan struct{})
	cancelled := make(chan struct{}, 1)
	var mu sync.Mutex
	active, maximum := 0, 0
	p := newQuestionPopup(nil, nil)
	p.ask = func(ctx context.Context, _, _ string, _ []string, _ time.Duration) (int, bool, error) {
		mu.Lock()
		active++
		if active > maximum {
			maximum = active
		}
		mu.Unlock()
		started <- "started"
		select {
		case <-release:
		case <-ctx.Done():
			cancelled <- struct{}{}
		}
		mu.Lock()
		active--
		mu.Unlock()
		return 0, false, nil
	}
	items := []board.OwnerItem{{ID: "q1", Kind: "question", Blocking: true}, {ID: "q2", Kind: "question", Blocking: true}}
	p.offer(ctx, items, true)
	<-started
	select {
	case <-started:
		t.Fatal("a second dialog started while the first was open")
	default:
	}
	release <- struct{}{}
	<-started
	p.offer(ctx, nil, false)
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("off did not cancel the open dialog")
	}
	mu.Lock()
	if maximum != 1 {
		t.Fatalf("maximum active dialogs = %d, want 1", maximum)
	}
	mu.Unlock()
}

func TestPopupAnswerUsesOwnerAnswerPath(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "blocking")
	var item board.OwnerItem
	for _, candidate := range f.model.Inbox.Items {
		if strings.HasSuffix(candidate.ID, "#"+f.opener) {
			item = candidate
		}
	}
	if item.ID == "" || !item.Blocking {
		t.Fatalf("blocking question not projected: %+v", f.model.Inbox.Items)
	}
	loader := &board.Live{Now: time.Now, Load: func() (board.FileConfig, []string) { return board.FileConfig{}, nil }}
	p := newQuestionPopup(&syncRun{store: f.store, env: f.env, loader: loader}, nil)
	p.platform = "darwin"
	delivered := make(chan board.AnswerResult, 1)
	submit := ownerAnswer(t.Context(), f.store, f.env)
	p.answer = func(ctx context.Context, request board.AnswerRequest) board.AnswerResult {
		result := submit(ctx, request)
		delivered <- result
		return result
	}
	p.ask = func(_ context.Context, _, _ string, buttons []string, _ time.Duration) (int, bool, error) {
		if !reflect.DeepEqual(buttons, []string{"Open board", "Today", "Later"}) {
			t.Fatalf("buttons = %v", buttons)
		}
		return 2, true, nil
	}
	state, err := f.store.ReadWatchState(t.Context(), board.Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := board.DefaultConfig()
	cfg.Notifications.Popup = board.NotificationPopupBlocking
	p.pass(t.Context(), state, nil, cfg)
	select {
	case result := <-delivered:
		if result.ID == "" || result.Reason != "" {
			t.Fatalf("popup answer result = %+v", result)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("popup did not answer")
	}
	answers := f.answers(t)
	if len(answers) != 1 || strings.TrimSpace(answers[0].Body) != "Later" {
		t.Fatalf("answers = %+v, want one Later reply", answers)
	}
	// A dialog already on screen can be stale. The normal owner path must
	// reject its pick after the question was answered elsewhere.
	p.show(t.Context(), item)
	result := <-delivered
	if result.Reason != "this question was already answered" {
		t.Fatalf("late popup answer result = %+v, want already-answered refusal", result)
	}
	if answers := f.answers(t); len(answers) != 1 {
		t.Fatalf("late popup wrote another answer: %+v", answers)
	}
}
