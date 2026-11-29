package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const serveUsage = `Usage: amq-board serve

Serve the published board on 127.0.0.1. The token URL protects the page.
Refresh reloads the snapshot; it never reads sources or starts inference.
Run amq-board sync --watch separately for source updates.
Configuration reloads on refresh; a refused edit keeps the last good value.
The project identity is fixed at start. Ctrl-C or SIGTERM stops the view.
`

func runServe(args []string) int {
	flags := flag.NewFlagSet("amq-board serve", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.Usage = func() { fmt.Fprint(os.Stderr, serveUsage) }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "amq-board serve: unexpected arguments: %s\n", strings.Join(flags.Args(), " "))
		return exitUsage
	}
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logf := func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, "amq-board: "+format+"\n", a...)
	}

	env := newEnv(dir, execRunner{})
	amq, err := env.LookPath("amq")
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board: installed amq unavailable")
		return exitGeneral
	}
	env.Run = execRunner{amqExe: amq}
	store, pinned, err := resolveBoardContext(ctx, env)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	initial, err := store.ReadContext(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	store.ProjectID = initial.ProjectID
	last := initial
	// The published bytes change only when the watch commits, so the parsed
	// snapshot is keyed on the effective generation: an unchanged board
	// skips the full read, journal replay, message parse and evidence walk
	// on every refresh. The probe is one base read and a tiny unmarshal.
	cachedGeneration := initial.Generation
	var cachedModel board.Model
	var cachedModelConfig board.Config
	live := &board.Live{
		Load: func() (board.FileConfig, []string) { return loadConfig(dir) }, Now: time.Now, Logf: logf, Ctx: ctx,
		Build: func(ctx context.Context, cfg board.FileConfig, _ bool) board.Model {
			generation, probeErr := store.PublishedGeneration(ctx)
			if probeErr == nil && generation == cachedGeneration && cfg.Board == cachedModelConfig {
				// The published bytes and the configuration are what the
				// cached model was built from; the page serves it as is.
				// GeneratedAt moves so the stale flag ages with the real
				// clock; the view ages too when MarkStale runs on it.
				cachedModel.GeneratedAt = time.Now()
				return cachedModel
			}
			if probeErr != nil {
				logf("snapshot generation not probed: %v", probeErr)
				if errors.Is(probeErr, board.ErrProjectChanged) {
					stop()
				}
			}
			var (
				state board.Snapshot
				err   error
			)
			state, err = store.ReadContext(ctx)
			if err != nil {
				logf("snapshot not reloaded: %v", err)
				if errors.Is(err, board.ErrProjectChanged) {
					stop()
				}
			} else {
				cachedGeneration = state.Generation
				last = state
			}
			model := last.Project(cfg.Board, time.Now(), version)
			if err != nil {
				model.Sources = append(model.Sources, board.SourceView{Name: "board-state", Status: board.StatusDegraded, Partial: true, Detail: "Published snapshot could not be reloaded: " + err.Error()})
			} else {
				cachedModel, cachedModelConfig = model, cfg.Board
			}
			return model
		},
	}

	live.WriteToken, err = randomToken()
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board: could not initialize action authority")
		return exitGeneral
	}
	live.Submit = ownerAnswer(ctx, store, pinned)
	live.Refresh(ctx, false)
	if ctx.Err() != nil {
		return 0
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	secret, err := randomToken()
	if err != nil {
		_ = ln.Close()
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	host := ln.Addr().String()
	srv := &http.Server{Handler: live.Handler(secret, host), BaseContext: func(net.Listener) context.Context { return ctx }, ReadTimeout: 20 * time.Second, ReadHeaderTimeout: 10 * time.Second}
	fmt.Printf("amq-board: serving http://%s/%s/\n", host, secret)
	record := serveRecord{URL: "http://" + host, Token: secret, PID: os.Getpid(), StartedAt: time.Now().UTC()}
	if err := writeServeFile(record); err != nil {
		logf("serve.json not written; local clients will not find this server: %v", err)
	}

	looped := make(chan struct{})
	go func() {
		defer close(looped)
		live.Loop(ctx, board.ServeEvery)
	}()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	code := 0
	select {
	case <-ctx.Done():
	case err := <-served:
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		code = exitGeneral
	}
	// End the view: no new request and no new tick, then wait for the
	// running refresh, whose commands the cancelled context kills.
	stop()
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shut)
	<-looped
	live.Wait()
	removeServeFile(record.PID)
	return code
}

// serveFile is the discovery record of a running serve, below ~/.amq.
const serveFile = "serve.json"

// serveRecord is what a local client needs to read a running serve:
// URL/<token>/model.json. The record is stale when PID is not alive.
type serveRecord struct {
	URL       string    `json:"url"`
	Token     string    `json:"token"`
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
}

// withServeLock runs fn with ~/.amq/board, holding serve.json.lock beside
// the record, so a publish and a conditional removal never interleave.
func withServeLock(fn func(dir string) error) error {
	home, err := amqhome.EnsureDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(home, "board")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if !lock.AdvisoryLockAvailable() {
		return fn(dir)
	}
	return lock.WithExclusiveFileLock(filepath.Join(dir, serveFile+".lock"), func() error { return fn(dir) })
}

// ownServeFile is the record of one serve, kept beside serve.json so that
// serve.json can name another running serve when the one it names stops.
func ownServeFile(pid int) string { return fmt.Sprintf("serve.%d.json", pid) }

// writeServeFile publishes r as this serve's own record and as
// ~/.amq/board/serve.json, atomically, mode 0600: the token in it opens every
// route of the server.
func writeServeFile(r serveRecord) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return withServeLock(func(dir string) error {
		for _, name := range []string{ownServeFile(r.PID), serveFile} {
			if _, err := fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(filepath.Base(dir), name), data, 0o600); err != nil {
				return err
			}
		}
		return nil
	})
}

// readServeRecord reads one record file; ok is false for a missing or
// unreadable record.
func readServeRecord(path string) (serveRecord, bool) {
	data, err := os.ReadFile(path)
	var r serveRecord
	return r, err == nil && json.Unmarshal(data, &r) == nil
}

// removeServeFile removes this serve's own record. serve.json is removed only
// while it still names pid, and then it is replaced by the newest record of
// another serve that is still alive, so stopping one serve does not hide
// another. Records of dead serves are removed.
func removeServeFile(pid int) {
	_ = withServeLock(func(dir string) error {
		_ = os.Remove(filepath.Join(dir, ownServeFile(pid)))
		path := filepath.Join(dir, serveFile)
		current, ok := readServeRecord(path)
		if !ok || current.PID != pid {
			return nil
		}
		var next serveRecord
		found := false
		others, _ := filepath.Glob(filepath.Join(dir, "serve.*.json"))
		for _, other := range others {
			r, ok := readServeRecord(other)
			if !ok || r.PID == pid || other != filepath.Join(dir, ownServeFile(r.PID)) {
				continue
			}
			if !pidAlive(r.PID) {
				_ = os.Remove(other)
				continue
			}
			if !found || r.StartedAt.After(next.StartedAt) {
				next, found = r, true
			}
		}
		if !found {
			return os.Remove(path)
		}
		data, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			return err
		}
		_, err = fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(filepath.Base(dir), serveFile), append(data, '\n'), 0o600)
		return err
	})
}

// randomToken is 128 random bits, hex encoded.
func randomToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// ghToken is forges.github.token_once: `gh auth token` is read once per
// process, the viewer login it belongs to is resolved once with it, and
// later gh calls get it as GH_TOKEN, so a sync --watch session reads the
// keychain once. The token stays in memory and reaches gh only. The GitHub
// cache is keyed by that viewer, not by the login gh is configured with,
// which an account switch changes while the token stays. When the viewer
// cannot be resolved the token is dropped and each gh call reads its own.
// When GH_TOKEN or GITHUB_TOKEN is already set, gh uses that and nothing is
// read.
type ghToken struct {
	once          sync.Once
	token, viewer string
}

func (t *ghToken) get(ctx context.Context, env board.Env, logf func(string, ...any)) (string, string) {
	t.once.Do(func() {
		if os.Getenv("GH_TOKEN") != "" || os.Getenv("GITHUB_TOKEN") != "" {
			return
		}
		if _, err := env.LookPath("gh"); err != nil {
			return
		}
		out, err := env.Run.Run(ctx, env.Dir, []string{"gh", "auth", "token", "--hostname", "github.com"})
		token := strings.TrimSpace(string(out))
		if err != nil || token == "" {
			logf("GitHub token not read; each gh call reads it: %v", err)
			return
		}
		viewer, err := execRunner{ghToken: token}.Run(ctx, env.Dir, []string{"gh", "api", "user", "--hostname", "github.com", "--jq", ".login"})
		login := strings.ToLower(strings.TrimSpace(string(viewer)))
		if err != nil || login == "" {
			logf("GitHub token not used: its account is unknown (%v); each gh call reads the token", err)
			return
		}
		t.token, t.viewer = token, login
	})
	return t.token, t.viewer
}

// providerMemo is one external provider's last successful output.
type providerMemo struct {
	key string
	at  time.Time
	out []byte
}

// memoProvider runs an external provider at most once per its TTL (minimum
// 60 s, set by the configuration) and rebuilds the result from the kept
// output in between, so no refresh shares items with another. An edited exec
// or args runs it again.
type memoProvider struct {
	source.External
	memo *providerMemo
}

func (p memoProvider) Read(ctx context.Context, env board.Env) board.Result {
	key := p.Provider.Exec + "\x00" + strings.Join(p.Provider.Args, "\x00")
	now := env.Now()
	if m := p.memo; m.key == key && now.Sub(m.at) < p.Provider.TTL {
		return p.Build(m.out, nil, m.at)
	}
	out, err := p.Fetch(ctx, env)
	if err == nil {
		*p.memo = providerMemo{key: key, at: now, out: out}
	}
	return p.Build(out, err, now)
}
