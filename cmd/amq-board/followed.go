package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

// followedInterval is the shortest time between two reads, also after a
// failed one or a restart.
const followedInterval = 10 * time.Minute

// followedStep tells the watch's recipients what happened on the account's
// own items in public repositories outside the board. It shares no state,
// label or wording with the floor.
type followedStep struct {
	run        *syncRun
	observer   string
	recipients []string
	logf       func(string, ...any)
	last       string
}

// pass logs an outcome only when it changes. No log line names an item.
func (f *followedStep) pass(ctx context.Context, cfg board.FileConfig) {
	text := ""
	if err := f.follow(ctx, cfg); err != nil {
		text = err.Error()
	}
	if text != f.last && ctx.Err() == nil {
		if text == "" {
			f.logf("amq-board: followed items work again\n")
		} else {
			f.logf("amq-board: followed items: %s\n", text)
		}
		f.last = text
	}
}

func (f *followedStep) follow(ctx context.Context, cfg board.FileConfig) error {
	if cfg.ReadFailed || slices.Contains(cfg.RejectedKeys, "forges") {
		// The board's repositories are not known, nor whether this is off.
		return nil
	}
	store, env := f.run.store, f.run.env
	if !cfg.SourceGitHub || !sameDirectory(cfg.FollowOwnItemsIn, f.run.dir) {
		return store.RemoveFollowed()
	}
	if len(f.recipients) == 0 {
		return errors.New("off: the watch needs --notify and --as")
	}
	state, err := store.ReadFollowed()
	if err != nil {
		return err
	}
	now := env.Now()
	if age := now.Sub(state.AttemptedAt); age >= 0 && age < max(followedInterval, cfg.GitHubTTL) {
		return nil
	}
	reader := env
	if runner, ok := env.Run.(execRunner); ok && cfg.TokenOnce {
		runner.ghToken, _ = f.run.token.get(ctx, newEnv(f.run.dir, runner), f.run.loader.Logf)
		reader.Run = runner
	}
	since := state.ReadAt
	if since.IsZero() {
		since = now
	}
	read := source.GitHub{Repos: cfg.GitHubRepos}.ReadFollowed(ctx, reader, since)
	if ctx.Err() != nil {
		return nil
	}
	next, notice := state.Advance(read, now)
	if notice.Body != "" {
		if err := f.send(ctx, notice); err != nil {
			state.AttemptedAt = now
			return errors.Join(err, store.WriteFollowed(state))
		}
	}
	if err := store.WriteFollowed(next); err != nil {
		return err
	}
	if read.Err != "" {
		return errors.New("read failed: " + read.Err)
	}
	return nil
}

func (f *followedStep) send(ctx context.Context, notice board.FollowedNotice) error {
	in, ok := f.run.env.Run.(board.InputRunner)
	if !ok {
		return errors.New("runner does not support stdin")
	}
	argv := []string{"amq", "send", "--me", f.observer, "--to", strings.Join(f.recipients, ","),
		"--kind", "status", "--labels", "followed", "--notify", "passive", "--subject", notice.Subject, "--body", "-"}
	if len(f.recipients) > 1 {
		argv = append(argv, "--thread", "followed/own-items")
	}
	if _, err := in.WithInput(strings.NewReader(notice.Body)).Run(ctx, f.run.env.Dir, argv); err != nil {
		return fmt.Errorf("message not sent: %w", err)
	}
	return nil
}

func sameDirectory(a, b string) bool {
	if a == "" {
		return false
	}
	left, err := os.Stat(a)
	if err != nil {
		return false
	}
	right, err := os.Stat(b)
	return err == nil && os.SameFile(left, right)
}
