package main

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

const collectorStoppedDetail = "No collector is running, so this board is not updated. Ask the coordinator to restart the board."

const (
	collectorStarting int32 = iota
	collectorRunning
	collectorStopped
)

type serveCollector struct {
	dir     string
	env     board.Env
	store   board.Store
	logf    func(string, ...any)
	acquire func(context.Context) (board.Snapshot, error)
	mu      sync.Mutex
	state   atomic.Int32
	failure string
	cancel  context.CancelFunc
	done    chan struct{}
}

func newServeCollector(ctx context.Context, dir string, env board.Env, store board.Store, logf func(string, ...any)) *serveCollector {
	c := &serveCollector{dir: dir, env: env, store: store, logf: logf}
	c.Start(ctx)
	return c
}

// Start restarts a stopped manager without changing its page-facing pointer.
func (c *serveCollector) Start(ctx context.Context) {
	c.mu.Lock()
	ctx, c.cancel = context.WithCancel(ctx)
	c.done = make(chan struct{})
	done := c.done
	c.state.Store(collectorStarting)
	c.mu.Unlock()
	go func() {
		defer close(done)
		for {
			c.collect(ctx)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Minute):
			}
		}
	}()
}

func (c *serveCollector) Stop() {
	c.mu.Lock()
	cancel, done := c.cancel, c.done
	c.mu.Unlock()
	cancel()
	<-done
}

func (c *serveCollector) mark(stopped bool, err error) {
	detail := ""
	if err != nil && !errors.Is(err, context.Canceled) {
		detail = board.PublicCommandDetail("board collector unavailable", err)
	}
	if stopped {
		c.state.Store(collectorStopped)
	} else {
		c.state.Store(collectorRunning)
	}
	c.mu.Lock()
	changed := detail != "" && detail != c.failure
	c.failure = detail
	c.mu.Unlock()
	if changed {
		c.logf("amq-board: %s\n", detail)
	}
}

func (c *serveCollector) isStopped() bool { return c.state.Load() == collectorStopped }

// collect holds the lock until its scheduler ends or a watch requests it.
func (c *serveCollector) collect(ctx context.Context) {
	if wanted, err := boardWatchWanted(c.store.Dir); wanted {
		c.mark(false, nil)
		return
	} else if err != nil {
		c.mark(true, err)
		return
	}
	release, err := startBoardWatchLock(c.store.Dir, io.Discard)
	if errors.Is(err, errBoardWatcherRunning) {
		c.mark(false, nil)
		return
	}
	if err != nil {
		c.mark(true, err)
		return
	}
	defer release()
	initial, err := c.store.ReadWatchState(ctx, board.Snapshot{})
	if err != nil {
		c.mark(true, err)
		return
	}
	bc, err := readBoardContext(ctx, c.env)
	if err != nil {
		c.mark(true, err)
		return
	}
	loader := &board.Live{Load: func() (board.FileConfig, []string) { return loadConfig(c.dir) }, Now: time.Now, Logf: func(f string, a ...any) { c.logf(f+"\n", a...) }}
	run := newWatchRun(c.dir, c.env, c.store, bc, initial, loader, c.logf)
	c.mark(false, nil)
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stopPriority := make(chan struct{})
	priorityDone := make(chan struct{})
	go func() {
		defer close(priorityDone)
		for {
			select {
			case <-time.After(100 * time.Millisecond):
				wanted, err := boardWatchWanted(c.store.Dir)
				if wanted {
					cancel(errBoardWatcherRunning)
					return
				}
				if err != nil {
					c.mark(true, err)
					cancel(err)
					return
				}
			case <-stopPriority:
				return
			case <-runCtx.Done():
				return
			}
		}
	}()
	scheduler := &eventScheduler{run: run, acquire: c.acquire, log: c.logf, now: time.Now}
	scheduler.await(runCtx)
	close(stopPriority)
	<-priorityDone
	c.mark(!errors.Is(context.Cause(runCtx), errBoardWatcherRunning), nil)
}
