package main

import (
	"context"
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := popupButtons(tc.item); !reflect.DeepEqual(got, tc.want) || got[0] != popupOpenBoard {
				t.Fatalf("popupButtons = %v, want %v with Open board first", got, tc.want)
			}
		})
	}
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

func TestQuestionPopupRunsOneAtATimeAndOffCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan string, 2)
	release := make(chan struct{})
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
	if result.Reason == "" {
		t.Fatalf("late popup answer result = %+v, want refusal", result)
	}
	if answers := f.answers(t); len(answers) != 1 {
		t.Fatalf("late popup wrote another answer: %+v", answers)
	}
}

func TestPopupOneWayDoorOnlyOpensBoard(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "blocking_door")
	var item board.OwnerItem
	for _, candidate := range f.model.Inbox.Items {
		if strings.HasSuffix(candidate.ID, "#"+f.opener) {
			item = candidate
		}
	}
	opened := 0
	p := newQuestionPopup(nil, nil)
	p.enabled = true
	p.open = func(context.Context) error { opened++; return nil }
	p.answer = func(context.Context, board.AnswerRequest) board.AnswerResult {
		t.Fatal("one-way door wrote an answer")
		return board.AnswerResult{}
	}
	p.ask = func(_ context.Context, _, _ string, buttons []string, _ time.Duration) (int, bool, error) {
		if !reflect.DeepEqual(buttons, []string{"Open board"}) {
			t.Fatalf("one-way buttons = %v", buttons)
		}
		return 0, true, nil
	}
	p.show(t.Context(), item)
	if opened != 1 || len(f.answers(t)) != 0 {
		t.Fatalf("opened = %d, answers = %v; want one open and no answer", opened, f.answers(t))
	}
}
