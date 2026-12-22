package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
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
		"--subject", "Your weekly retro is ready", "--labels", label,
		"--body", "Your weekly retro is ready. Open Work > Retro on the board.", "--json",
	}, 1<<20)
	return err
}

const (
	retroMailConfigWarning        = "Retro mail configuration was refused; keeping the last good retro_mail value."
	retroMailInitialConfigWarning = "Retro mail configuration was refused; retro_mail is off until a valid value is read."
	retroConfigWarning            = "Retro configuration was refused; keeping the last good Retro values."
	retroConfigInitialWarning     = "Retro configuration was refused; using default Retro values until a valid configuration is read."
)

// retroScheduleConfigState calls are serialized by the owner: serve holds c.mu,
// sync uses one goroutine, and manual Run owns a separate instance.
type retroScheduleConfigState struct {
	projectDir          string
	home                string
	cfg                 board.FileConfig
	hasConfig           bool
	retroMail           bool
	hasRetroMail        bool
	obligationMaxAge    string
	hasObligationMaxAge bool
	warning             string
}

func (c *retroScheduleConfigState) load() board.FileConfig {
	cfg, _ := loadConfigFiles(c.projectDir, c.home)
	readFailed := cfg.ReadFailed
	mailRefused := slices.Contains(cfg.RejectedKeys, "retro_mail")
	obligationRefused := slices.Contains(cfg.RejectedKeys, "obligation_max_age")
	hadConfig := c.hasConfig
	switch {
	case readFailed && hadConfig:
		cfg = c.cfg
	case readFailed:
		cfg.Board.RetroMail = false
		c.retroMail = false
	default:
		if obligationRefused && c.hasObligationMaxAge {
			cfg.Board.ObligationMaxAge = c.obligationMaxAge
		}
		if mailRefused {
			cfg.Board.RetroMail = c.retroMail
		} else {
			c.retroMail = cfg.Board.RetroMail
			c.hasRetroMail = true
		}
	}
	if !readFailed && !obligationRefused {
		c.obligationMaxAge = cfg.Board.ObligationMaxAge
		c.hasObligationMaxAge = true
	}
	c.warning = ""
	switch {
	case readFailed:
		c.warning = retroConfigInitialWarning
		if hadConfig {
			c.warning = retroConfigWarning
		}
	case obligationRefused:
		c.warning = retroConfigInitialWarning
		if c.hasObligationMaxAge {
			c.warning = retroConfigWarning
		}
	case mailRefused:
		c.warning = retroMailInitialConfigWarning
		if c.hasRetroMail {
			c.warning = retroMailConfigWarning
		}
	}
	c.cfg = cfg
	if !readFailed {
		c.hasConfig = true
	}
	return c.cfg
}

func (s *retroScheduler) configWarning() string {
	return s.config.warning
}

func (s *retroScheduler) applyConfigWarning(page *board.RetroScheduleData) {
	page.Warning = s.configWarning()
}

func newProductionRetroScheduler(store board.Store, projectDir string, runner retroScheduleRunner) *retroScheduler {
	home, _ := os.UserHomeDir()
	config := &retroScheduleConfigState{projectDir: projectDir, home: home}
	return &retroScheduler{
		store:  newRetroScheduleStore(store.Dir),
		config: config,
		compute: func(ctx context.Context, now time.Time) (retroDocument, error) {
			state, err := store.ReadContext(ctx)
			if err != nil {
				return retroDocument{}, err
			}
			return retroScheduleView(state, config.cfg, now)
		},
		mail: retroScheduleCLIMailbox{root: store.BaseRoot, dir: store.Dir, run: runner, notifier: func(ctx context.Context) (string, error) {
			state, err := store.ReadContext(ctx)
			return state.NotifierHandle, err
		}},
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
