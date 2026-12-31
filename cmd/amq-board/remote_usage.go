package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

const (
	remoteUsageTimeout  = 15 * time.Second
	remoteUsageParallel = 8
)

// remoteUsagePersistence holds the readings of the owner's other computers in
// the usage store of this computer, so one reading serves all its boards.
type remoteUsagePersistence interface {
	LoadRemoteUsage() ([]byte, error)
	SaveRemoteUsage([]byte) error
	StatRemoteUsage() (size, mtimeNS int64, err error)
	TryLockRemoteUsage() (func(), bool, error)
}

func loadRemoteUsage(store edge.HistoryViewPersistence) ([]board.RemoteUsage, error) {
	remote, ok := store.(remoteUsagePersistence)
	if !ok {
		return nil, nil
	}
	data, err := remote.LoadRemoteUsage()
	if err == nil && data == nil {
		return nil, nil
	}
	var out []board.RemoteUsage
	if err != nil || json.Unmarshal(data, &out) != nil || out == nil {
		return nil, errors.New("their stored readings cannot be read")
	}
	return out, nil
}

func remoteUsageStamp(store edge.HistoryViewPersistence) historyViewStamp {
	if remote, ok := store.(remoteUsagePersistence); ok {
		if size, mtime, err := remote.StatRemoteUsage(); err == nil {
			return historyViewStamp{present: true, size: size, mtime: mtime}
		}
	}
	return historyViewStamp{}
}

// remoteUsageStore opens the store for a write only when a computer is
// configured or a reading of a removed one is left. Nil means no work.
func remoteUsageStore(settings boardusage.Settings) (remoteUsagePersistence, error) {
	open := usagecache.Open
	if len(settings.Hosts) == 0 {
		open = usagecache.OpenReadOnly
	}
	cache, err := open()
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	view, err := historyViewStore(edge.Effects{Store: cache})
	if err != nil || len(settings.Hosts) == 0 && !remoteUsageStamp(view).present {
		return nil, err
	}
	remote, _ := view.(remoteUsagePersistence)
	return remote, nil
}

// refreshRemoteUsage runs the command of each configured computer that is due
// and stores the readings. A watch is unattended: it waits
// after a failure and leaves the work to another process that already does it.
func refreshRemoteUsage(ctx context.Context, settings boardusage.Settings, now time.Time, unattended bool, logf func(string, ...any)) error {
	if !settings.Enabled {
		return nil
	}
	store, err := remoteUsageStore(settings)
	if err != nil || store == nil {
		return err
	}
	release, locked, err := store.TryLockRemoteUsage()
	for err == nil && !locked && !unattended && ctx.Err() == nil {
		time.Sleep(historyLockRetry)
		release, locked, err = store.TryLockRemoteUsage()
	}
	if err != nil || !locked {
		return err
	}
	defer release()
	held, err := loadRemoteUsage(store.(edge.HistoryViewPersistence))
	if err != nil {
		logf("usage of other computers: %v; reading them again", err)
	}
	next := nextRemoteUsage(ctx, settings, held, now, unattended, runRemoteUsage, logf)
	if ctx.Err() != nil || err == nil && slices.Equal(held, next) {
		return ctx.Err()
	}
	if len(next) == 0 {
		return store.SaveRemoteUsage(nil)
	}
	return saveRemoteUsage(store, held, next, now, logf)
}

// saveRemoteUsage stores next. While it is too large, the largest new reading
// gives way to the stored one, and then the largest of all is dropped. The
// record says so and waits as after any failed attempt.
func saveRemoteUsage(store remoteUsagePersistence, held, next []board.RemoteUsage, now time.Time, logf func(string, ...any)) error {
	stored := map[string]*board.UsageSnapshot{}
	for _, r := range held {
		stored[r.Name] = r.Snapshot
	}
	for {
		data, err := json.Marshal(next)
		if err != nil {
			return err
		}
		err = store.SaveRemoteUsage(data)
		if !errors.Is(err, edge.ErrHistoryLimit) {
			return err
		}
		pick, pickNew := -1, false
		for i, r := range next {
			isNew := r.Snapshot != stored[r.Name]
			if r.Snapshot == nil || pick >= 0 && (pickNew && !isNew || pickNew == isNew && len(r.Snapshot.Rows) <= len(next[pick].Snapshot.Rows)) {
				continue
			}
			pick, pickNew = i, isNew
		}
		if pick < 0 {
			return err
		}
		r := next[pick]
		r.Snapshot = nil
		if pickNew {
			r.Snapshot = stored[r.Name]
		}
		next[pick] = r.Record(nil, errors.New("its reading does not fit in the store of this computer; give usage-snapshot a shorter --window"), now)
		logf("usage of %s not stored: %s", r.Name, next[pick].Error)
	}
}

// nextRemoteUsage returns one record for each configured computer, and keeps
// the ones whose entry can be among the refused entries.
func nextRemoteUsage(ctx context.Context, settings boardusage.Settings, held []board.RemoteUsage, now time.Time, unattended bool, run func(context.Context, []string) ([]byte, error), logf func(string, ...any)) []board.RemoteUsage {
	now = now.UTC()
	next := make([]board.RemoteUsage, len(settings.Hosts))
	slots := make(chan struct{}, remoteUsageParallel)
	var wg sync.WaitGroup
	for i, host := range settings.Hosts {
		next[i].Name = host.Name
		if at := slices.IndexFunc(held, func(r board.RemoteUsage) bool { return r.Name == host.Name }); at >= 0 {
			next[i] = held[at]
		}
		if !next[i].Due(now, unattended) {
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			var snapshot *board.UsageSnapshot
			data, err := run(ctx, host.Command)
			if err == nil {
				snapshot, err = board.DecodeUsageSnapshot(data, now)
			}
			next[i] = next[i].Record(snapshot, err, now)
			if err != nil && ctx.Err() == nil {
				logf("usage of %s not read: %v", host.Name, err)
			}
		})
	}
	wg.Wait()
	if settings.HostsRefused {
		for _, r := range held {
			if !slices.ContainsFunc(next, func(n board.RemoteUsage) bool { return n.Name == r.Name }) {
				r.Error, r.NextAttemptAt = "an entry of usage.hosts in ~/.amq/board.json is refused; amq-board sync names it", time.Time{}
				next = append(next, r)
			}
		}
	}
	return next
}

// runRemoteUsage runs the owner's command without a shell. Its error is a fixed
// text: what the other program wrote can be private and is not kept.
func runRemoteUsage(ctx context.Context, argv []string) ([]byte, error) {
	const byHand = "; run the command by hand to see its own error"
	ctx, cancel := context.WithTimeout(ctx, remoteUsageTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	stdout := &limitBuffer{max: board.UsageSnapshotLimit, overflow: cancel}
	cmd.Stdout = stdout
	killProcessGroupOnCancel(cmd)
	// A child that left the process group can hold the output open.
	cmd.WaitDelay = successOutputGrace
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case stdout.over:
		return nil, board.ErrUsageSnapshotSize
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return nil, fmt.Errorf("no answer in %d s%s", int(remoteUsageTimeout.Seconds()), byHand)
	case err == nil || errors.Is(err, exec.ErrWaitDelay):
		return stdout.buf, nil
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return nil, fmt.Errorf("the command ended with exit code %d%s", exit.ExitCode(), byHand)
	case errors.As(err, &exit):
		return nil, errors.New("the command was stopped" + byHand)
	default:
		return nil, errors.New("the command did not start" + byHand)
	}
}
