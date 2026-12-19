package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

type retroScheduleRunner interface {
	RunLimited(context.Context, string, []string, int) ([]byte, error)
}

type retroScheduleCLIMailbox struct {
	root, sender, dir string
	run               retroScheduleRunner
	notifier          func(context.Context) (string, error)
}

func (m retroScheduleCLIMailbox) HasSlot(ctx context.Context, label string) (bool, error) {
	for _, mailbox := range []string{"--new", "--cur"} {
		out, err := m.run.RunLimited(ctx, m.dir, []string{"amq", "list", "--root", m.root, "--me", "user", mailbox, "--label", label, "--limit", "1", "--json"}, 1<<20)
		if err != nil {
			return false, err
		}
		var rows []json.RawMessage
		if err := json.Unmarshal(out, &rows); err != nil {
			return false, fmt.Errorf("decode retro mailbox result: %w", err)
		}
		if len(rows) > 0 {
			return true, nil
		}
	}
	return false, nil
}

func (m retroScheduleCLIMailbox) SendRetro(ctx context.Context, label string) error {
	sender := m.sender
	if m.notifier != nil {
		current, err := m.notifier(ctx)
		if err != nil {
			return err
		}
		sender = current
	}
	if sender == "" {
		sender = "amq-board"
	}
	_, err := m.run.RunLimited(ctx, m.dir, []string{
		"amq", "send", "--root", m.root, "--me", sender, "--to", "user",
		"--kind", "status", "--priority", "low", "--notify", "wake",
		"--subject", "Your 2-week retro is ready", "--labels", label,
		"--body", "Your 2-week retro is ready. Open Work > Retro on the board.", "--json",
	}, 1<<20)
	return err
}

func loadRetroScheduleConfig(projectDir string) (board.FileConfig, error) {
	cfg, _ := loadConfig(projectDir)
	if cfg.ReadFailed {
		return cfg, errors.New("board configuration could not be read")
	}
	var refused []string
	for _, key := range cfg.RejectedKeys {
		if key == "obligation_max_age" || key == "retro_mail" {
			refused = append(refused, key)
		}
	}
	if len(refused) > 0 {
		return cfg, fmt.Errorf("retro configuration keys refused: %s", strings.Join(refused, ", "))
	}
	return cfg, nil
}

func newProductionRetroScheduler(store board.Store, projectDir string, runner retroScheduleRunner) *retroScheduler {
	return &retroScheduler{
		store: newRetroScheduleStore(store.Dir),
		compute: func(ctx context.Context, now time.Time) (retroDocument, error) {
			state, err := store.ReadContext(ctx)
			if err != nil {
				return retroDocument{}, err
			}
			cfg, err := loadRetroScheduleConfig(projectDir)
			if err != nil {
				return retroDocument{}, err
			}
			return retroScheduleView(state, cfg, now)
		},
		mail: retroScheduleCLIMailbox{root: store.BaseRoot, dir: store.Dir, run: runner, notifier: func(ctx context.Context) (string, error) {
			state, err := store.ReadContext(ctx)
			return state.NotifierHandle, err
		}},
		mailEnabled: func(context.Context) (bool, error) {
			cfg, err := loadRetroScheduleConfig(projectDir)
			return cfg.Board.RetroMail, err
		},
	}
}

func retroSchedulePage(state retroScheduleState) *board.RetroScheduleData {
	page := &board.RetroScheduleData{LastSlot: state.LastSlot}
	if state.Result == nil {
		return page
	}
	page.RanAt = state.Result.RanAt
	page.Manual = state.Result.Manual
	if state.Result.Error != "" {
		page.Error = board.PublicCommandDetail("Retro run failed", errors.New(state.Result.Error))
	}
	if state.Result.View != nil {
		view := state.Result.View.RetroView
		page.View = &view
		page.AskRoutes = append(page.AskRoutes, state.Result.View.AskRoutes...)
		facts := state.Result.View.AskRouteFacts
		var notes []string
		if facts.DialogUnavailable != "" {
			notes = append(notes, "Some retained dialog history could not be read")
		}
		if facts.LowerBound || facts.AMQLowerBound || facts.HistoryRotated {
			notes = append(notes, "question counts are lower bounds")
		}
		page.AskRouteNote = strings.Join(notes, "; ")
		if page.AskRouteNote != "" {
			page.AskRouteNote += "."
		}
	}
	return page
}

func loadRetroSchedulePage(store board.Store) (*board.RetroScheduleData, error) {
	state, err := newRetroScheduleStore(store.Dir).Load()
	if err != nil {
		return &board.RetroScheduleData{Error: board.PublicCommandDetail("Retro schedule state could not be read", err)}, err
	}
	return retroSchedulePage(state), nil
}
