package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

// followedInterval is the shortest time between two reads, also after a
// failed one or a restart. A longer forges.github.ttl replaces it.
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
	// unsaved is the state after a message whose save failed. Nothing is
	// read or sent until it is stored, so that message is not repeated.
	unsaved *board.FollowedState
}

// errFollowedWait says that no read is due, which is no new outcome.
var errFollowedWait = errors.New("followed items: no read is due")

// pass logs an outcome only when it changes. No log line names an item.
func (f *followedStep) pass(ctx context.Context, cfg board.FileConfig) {
	text, err := "", f.follow(ctx, cfg)
	if errors.Is(err, errFollowedWait) {
		return
	}
	if err != nil {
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
	if cfg.ReadFailed || slices.Contains(cfg.RejectedKeys, "forges") || slices.Contains(cfg.RejectedKeys, "follow_own_items_in") {
		// The board's repositories are not known, nor whether this is off.
		return nil
	}
	store, env := f.run.store, f.run.env
	if !cfg.SourceGitHub || !sameDirectory(cfg.FollowOwnItemsIn, f.run.dir) {
		f.unsaved = nil
		return store.RemoveFollowed()
	}
	if len(f.recipients) == 0 {
		return errors.New("off: the watch needs --notify and --as")
	}
	if f.unsaved != nil {
		if err := f.save(*f.unsaved); err != nil {
			return err
		}
		f.unsaved = nil
	}
	state, err := store.ReadFollowed()
	if err != nil {
		return err
	}
	now := env.Now()
	if age := now.Sub(state.AttemptedAt); age >= 0 && age < max(followedInterval, cfg.GitHubTTL) {
		return errFollowedWait
	}
	// Stored first: without a place for the outcome, nothing is read or sent.
	state.AttemptedAt = now
	if err := f.save(state); err != nil {
		return err
	}
	reader := env
	if runner, ok := env.Run.(execRunner); ok && cfg.TokenOnce {
		runner.ghToken, _ = f.run.token.get(ctx, newEnv(f.run.dir, runner), f.run.loader.Logf)
		reader.Run = runner
	}
	since := state.ClosedSince()
	if since.IsZero() {
		since = now
	}
	read := source.GitHub{Repos: cfg.GitHubRepos, FollowPrivate: cfg.FollowOwnItemsPrivate}.ReadFollowed(ctx, reader, since)
	if ctx.Err() != nil {
		return nil
	}
	next, notice := state.Advance(read, now)
	if notice.Body != "" {
		if err := f.send(ctx, notice); err != nil {
			return err
		}
	}
	if err := f.save(next); err != nil {
		f.unsaved = &next
		return err
	}
	if read.Err != "" {
		return errors.New("read failed: " + read.Err)
	}
	return nil
}

// save returns a fixed reason: the full error names a new temporary file each
// time, and would be a new log line on each pass.
func (f *followedStep) save(state board.FollowedState) error {
	err := f.run.store.WriteFollowed(state)
	if err == nil {
		return nil
	}
	if cause := syscall.Errno(0); errors.As(err, &cause) {
		return fmt.Errorf("state not saved: %w", cause)
	}
	return errors.New("state not saved")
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
		return errors.New(board.PublicCommandDetail("message not sent", err))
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

// attachFollowed populates the quiet "Opened elsewhere" board group from
// followed.json when follow_own_items_in enables this project. A corrupt or
// unreadable state file reports "not read", never "no news".
func attachFollowed(model *board.Model, store board.Store, cfg board.FileConfig, dir string) {
	model.Followed = nil
	if cfg.ReadFailed || slices.Contains(cfg.RejectedKeys, "forges") || slices.Contains(cfg.RejectedKeys, "follow_own_items_in") {
		return
	}
	if !cfg.SourceGitHub || !sameDirectory(cfg.FollowOwnItemsIn, dir) {
		return
	}
	state, err := store.ReadFollowed()
	if err != nil {
		model.Followed = &board.FollowedView{
			ReadError: "Followed items were not read: state file could not be read.",
		}
		return
	}
	model.Followed = state.View(cfg.FollowOwnItemsPrivate)
}

func followedConfigKey(cfg board.FileConfig) string {
	rejected := cfg.ReadFailed || slices.Contains(cfg.RejectedKeys, "forges") || slices.Contains(cfg.RejectedKeys, "follow_own_items_in")
	return fmt.Sprintf("%t|%t|%t|%s", rejected, cfg.SourceGitHub, cfg.FollowOwnItemsPrivate, cfg.FollowOwnItemsIn)
}
