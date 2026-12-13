package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/desktopnotice"
)

const (
	popupOpenBoard = "Open board"
	popupGiveUp    = 10 * time.Minute
)

type popupAsk func(context.Context, string, string, []string, time.Duration) (int, bool, error)

type questionPopup struct {
	run      *syncRun
	platform string
	log      func(string, ...any)
	ask      popupAsk
	answer   board.SubmitAnswer
	open     func(context.Context) error

	start sync.Once
	wake  chan struct{}
	mu    sync.Mutex

	enabled bool
	seen    map[string]bool
	pending []board.OwnerItem
	cancel  context.CancelFunc
	view    board.Snapshot
}

func newQuestionPopup(run *syncRun, log func(string, ...any)) *questionPopup {
	return &questionPopup{run: run, platform: runtime.GOOS, log: log, wake: make(chan struct{}, 1), seen: map[string]bool{}}
}

func (p *questionPopup) pass(ctx context.Context, state board.Snapshot, passErr error, cfg board.Config) {
	if p.platform != "darwin" {
		return
	}
	if cfg.Notifications.Popup != board.NotificationPopupBlocking {
		p.view = board.Snapshot{}
		p.offer(ctx, nil, false)
		return
	}
	// A bad pass adds nothing and leaves active and queued dialogs unchanged.
	if passErr != nil || !popupSourcesHealthy(state) {
		return
	}
	held := state
	if p.view.Generation == state.Generation {
		held = p.view
	}
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	view, err := p.run.store.ReadHeldView(readCtx, held)
	if err != nil {
		p.report("amq-board: popup question view: %v\n", err)
		return
	}
	if !popupSameHealthyPublication(state, view) {
		return
	}
	p.view = view
	model := view.ProjectFresh(cfg, p.run.loader.Now(), version, p.run.store.Freshness())
	items := append([]board.OwnerItem(nil), model.Inbox.Items...)
	if model.Inbox.Older != nil {
		items = append(items, model.Inbox.Older.Owner...)
	}
	p.offer(ctx, items, true)
}

func popupSameHealthyPublication(state, view board.Snapshot) bool {
	return view.Generation == state.Generation && popupSourcesHealthy(view)
}

func popupSourcesHealthy(state board.Snapshot) bool {
	healthy := map[string]bool{}
	for _, result := range state.Input.Results {
		healthy[result.Name] = result.Result.Status == board.StatusOK && !result.Result.ReadFailed
	}
	return healthy["amq"] && healthy["amq-history"]
}

// popupCandidates admits only blocking owner questions not seen by this watch.
// The seen set gives at-most-once presentation even when a launch fails.
func popupCandidates(items []board.OwnerItem, seen map[string]bool) []board.OwnerItem {
	var out []board.OwnerItem
	for _, item := range items {
		if item.Kind != "question" || !item.Blocking || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		out = append(out, item)
	}
	return out
}

func popupButtons(item board.OwnerItem) []string {
	buttons := []string{popupOpenBoard}
	if item.Door == "" && len(item.Options) > 0 && len(item.Options) <= 2 {
		for _, option := range item.Options {
			if strings.EqualFold(normalizePopupLabel(option.Label), popupOpenBoard) {
				return buttons
			}
		}
		for _, option := range item.Options {
			buttons = append(buttons, option.Label)
		}
	}
	return buttons
}

// Format-run removal and space folding catch common default-button
// lookalikes. Letter lookalikes such as Cyrillic are an accepted risk; the
// positional default still keeps Return on Open board.
func normalizePopupLabel(s string) string {
	withoutFormat := strings.Map(func(r rune) rune {
		if r == '\u200b' {
			return ' '
		}
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(withoutFormat), " ")
}

func (p *questionPopup) offer(ctx context.Context, items []board.OwnerItem, enabled bool) {
	p.mu.Lock()
	p.enabled = enabled
	if !enabled {
		p.pending = nil
		if p.cancel != nil {
			p.cancel()
		}
		p.mu.Unlock()
		return
	}
	candidates := popupCandidates(items, p.seen)
	p.pending = append(p.pending, candidates...)
	queued := len(p.pending) > 0
	p.mu.Unlock()
	for _, item := range candidates {
		p.report("amq-board: queued popup question %s\n", item.ID)
	}
	if !queued {
		return
	}
	p.start.Do(func() {
		if p.ask == nil {
			p.ask = desktopnotice.Ask
		}
		if p.answer == nil && p.run != nil {
			p.answer = ownerAnswer(ctx, p.run.store, p.run.env)
		}
		if p.open == nil && p.run != nil {
			p.open = func(ctx context.Context) error { return openPopupBoard(ctx, p.run.store.Dir) }
		}
		go p.loop(ctx)
	})
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *questionPopup) loop(ctx context.Context) {
	for {
		p.mu.Lock()
		if !p.enabled || len(p.pending) == 0 {
			p.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
			}
			continue
		}
		item := p.pending[0]
		p.pending = p.pending[1:]
		p.mu.Unlock()
		p.show(ctx, item)
	}
}

func (p *questionPopup) show(ctx context.Context, item board.OwnerItem) {
	p.mu.Lock()
	if !p.enabled {
		p.mu.Unlock()
		return
	}
	askCtx, cancel := context.WithCancel(ctx)
	p.cancel = cancel
	p.mu.Unlock()
	defer func() {
		cancel()
		p.mu.Lock()
		p.cancel = nil
		p.mu.Unlock()
	}()
	buttons := popupButtons(item)
	title := "AMQ: " + item.From + " asks (blocks work)"
	picked, answered, err := p.ask(askCtx, title, item.Title, buttons, popupGiveUp)
	if err != nil {
		p.report("amq-board: popup for question %s: %v\n", item.ID, err)
		return
	}
	if !answered || askCtx.Err() != nil {
		return
	}
	if picked == 0 {
		if p.open == nil {
			return
		}
		if err := p.open(ctx); err != nil {
			p.report("amq-board: open board for popup question %s: %v\n", item.ID, err)
		}
		return
	}
	if picked >= len(buttons) || p.answer == nil {
		return
	}
	result := p.answer(ctx, board.AnswerRequest{Action: "answer", Item: item.ID, Option: buttons[picked]})
	switch {
	case result.Reason != "":
		p.report("amq-board: popup answer for question %s refused: %s\n", item.ID, result.Reason)
	case result.CheckThread != "":
		p.report("amq-board: popup answer for question %s needs a thread check\n", item.ID)
	case result.ID != "":
		p.report("amq-board: popup answered question %s with message %s\n", item.ID, result.ID)
	}
}

func (p *questionPopup) report(format string, args ...any) {
	if p.log != nil {
		p.log(format, args...)
	}
}

func openPopupBoard(ctx context.Context, storeDir string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	record, ok := readServeRecord(serveRecordPath())
	if !ok || record.StoreDigest != storeDigest(storeDir) || !pidAlive(record.PID) {
		return errors.New("no live board serves this project")
	}
	target := boardServeStatusURL(record)
	if target == "" {
		return errors.New("the board serve record has an invalid local URL")
	}
	if out, err := exec.CommandContext(ctx, "/usr/bin/open", target).CombinedOutput(); err != nil {
		return fmt.Errorf("open board: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
