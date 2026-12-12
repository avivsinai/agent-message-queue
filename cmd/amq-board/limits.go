package main

import (
	"context"
	"log"
	"os/exec"
	"runtime/debug"
	"sync"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/internal/usagetransport/command"
	usagefacts "github.com/avivsinai/agent-message-queue/usage"
	"github.com/avivsinai/agent-message-queue/usage/collect"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// Plan fact pacing. One provider home is queried per bounded pass, and
// successful queries on any home are spaced by Interval across board runs
// and panels. Each deadline bounds the whole pass:
// `codex --version`, the app-server run, and the app-server's exit after
// its reply, or Claude's one-shot auth status command. Reaping a child
// killed at the deadline adds at most 0.2 s.
// A one-shot sync uses the short deadline, sync --watch the longer one.
const (
	limitsInterval        = 5 * time.Minute
	oneShotLimitsDeadline = 3 * time.Second
	serveLimitsDeadline   = 15 * time.Second
)

// limitsFunc returns the plan facts of the given harness homes.
type limitsFunc func(ctx context.Context, cfg boardusage.Config) usagefacts.Result

// limitsEffects binds the real clock, command runner and ~/.amq/usage.
func limitsEffects() (edge.Effects, error) {
	store, err := usagecache.Open()
	if err != nil {
		return edge.Effects{}, err
	}
	return edge.Effects{Clock: time.Now, Command: command.Run, Store: store, History: boardusage.NewHistoryDecoder()}, nil
}

// limitsRequest reads the given harness homes through their installed CLIs;
// with none on PATH it collects nothing.
func limitsRequest(cfg boardusage.Config, deadline time.Duration) collect.Request {
	homes := cfg.Homes
	req := collect.Request{Interval: limitsInterval, Deadline: deadline, ClientName: "amq-board", ClientVersion: version,
		History: collect.History{Homes: homes, Deadline: deadline}}
	if bin, err := exec.LookPath("codex"); err == nil {
		req.Codex = collect.Codex{Bin: bin, Homes: homes["codex"]}
	}
	if bin, err := exec.LookPath("claude"); err == nil {
		req.Claude = collect.Claude{Bin: bin, Homes: homes["claude"]}
	}
	return req
}

// oneShotLimits reads the fact snapshot, and starts a harness command only
// when a home's reading or identity is due.
func oneShotLimits(ctx context.Context, cfg boardusage.Config) usagefacts.Result {
	fx, err := limitsEffects()
	if err != nil {
		return storeFailure(err)
	}
	r := collect.Read(ctx, fx.Store)
	req := limitsRequest(cfg, oneShotLimitsDeadline)
	req.History = collect.History{}
	if !collect.Due(r, req, fx.Clock()) {
		return r
	}
	return collect.Run(ctx, req, fx)
}

// serveLimits runs one collection pass per sync --watch acquisition; the
// mutex serializes passes.
type serveLimits struct {
	mu        sync.Mutex
	historyMu sync.Mutex
	history   *historyPublisher
}

func (s *serveLimits) run(ctx context.Context, cfg boardusage.Config) usagefacts.Result {
	fx, err := limitsEffects()
	if err != nil {
		return storeFailure(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	req := limitsRequest(cfg, serveLimitsDeadline)
	req.History = collect.History{}
	return collect.Run(ctx, req, fx)
}

// collectHistory is called by the event scheduler after its enabled check
// and facts publication, in one sequential turn before the wait. A history
// failure never blocks facts.
func (s *serveLimits) collectHistory(ctx context.Context, cfg boardusage.Config) error {
	if len(cfg.Homes) == 0 {
		return nil
	}
	fx, err := limitsEffects()
	if err != nil {
		return err
	}
	store, err := historyViewStore(fx)
	if err != nil {
		return err
	}
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	if s.history == nil {
		s.history = &historyPublisher{}
	}
	err = s.history.publishHistoryView(ctx, cfg, fx, store)
	// Periodic history passes transiently decode multi-MB index and view
	// documents; release dead heap and unscavenged spans once the pass stack
	// frame has returned so watch idle footprint does not sit near NextGC.
	debug.FreeOSMemory()
	return err
}

func storeFailure(err error) usagefacts.Result {
	log.Printf("amq-board: usage cache: %q", err.Error())
	return usagefacts.Result{Failures: []usagefacts.Fact[usagefacts.Failure]{{
		Value: usagefacts.Failure{Code: usagefacts.FailCacheRead, Detail: "usage cache unreadable"},
	}}}
}
