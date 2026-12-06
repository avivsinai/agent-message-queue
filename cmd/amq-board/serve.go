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
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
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
	initial, err := store.ReadView(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	store.ProjectID = initial.ProjectID
	cache := &serveSnapshot{store: &store, now: time.Now, generation: initial.Generation, state: initial, memo: board.NewRequestMemo()}
	live := &board.Live{
		Load: func() (board.FileConfig, []string) { return loadConfig(dir) }, Now: time.Now, Logf: logf, Ctx: ctx,
		Build:      serveBuilder(cache, time.Now, logf, stop),
		ReadyBytes: cache.ready, RequestAcquire: requestFromServe(cache),
	}
	live.WriteToken, err = randomToken()
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board: could not initialize action authority")
		return exitGeneral
	}
	live.Submit = ownerAnswer(ctx, store, pinned)
	live.ReadRequests()
	live.Refresh(ctx, false)
	if ctx.Err() != nil {
		return 0
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	// Self-refresh adoption (R6): when the previous image left a descriptor
	// and a sealed hand-over record, take those instead of allocating new
	// ones, so the open browser page keeps its URL.
	pid := os.Getpid()
	adopted := false
	var adoptedAddr, adoptReason, adoptedSecret string
	pidDir, err := amqhome.EnsureDir()
	if err == nil {
		dir := filepath.Join(pidDir, "board")
		if holder, herr := launch.HolderOf(pid); herr == nil {
			inheritedLn, herr := inheritServeListener(os.Environ())
			if herr != nil {
				adoptReason = "self-refresh descriptor unreadable: " + herr.Error()
			} else if inheritedLn != nil {
				// Conversion materialised the kernel-bound listener; use
				// its Addr() — the env-declared address was wrong in the
				// earlier draft and the contract comparison here is
				// against this bound address.
				adoptedAddr = inheritedLn.Addr().String()
				r, reason := readServeRecordForAdoption(dir, pid, holder, adoptedAddr)
				if reason == "" {
					_ = ln.Close()
					ln = inheritedLn
					adoptedSecret = r.Token
					live.WriteToken = r.WriteToken
					adopted = true
				} else {
					adoptReason = "self-refresh fell back to a fresh listener: " + reason
					_ = inheritedLn.Close()
				}
			}
		} else if os.Getenv(serveRefreshEnvName) != "" {
			adoptReason = "self-refresh process-start unavailable: " + herr.Error()
		}
		if adopted && adoptReason == "" {
			// the registry record below publishes via writeServeFile
		} else if adoptReason != "" {
			logf("amq-board: %s", adoptReason)
		}
	}
	secret := ""
	if adopted {
		secret = adoptedSecret
	} else {
		var err error
		secret, err = randomToken()
		if err != nil {
			_ = ln.Close()
			fmt.Fprintln(os.Stderr, "amq-board:", err)
			return exitGeneral
		}
	}
	host := ln.Addr().String()
	admitted := newServeAdmissions()
	srv := &http.Server{
		Handler:           admitted.wrap(live.Handler(secret, host)),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadTimeout:       20 * time.Second,
		ReadHeaderTimeout: 10 * time.Second,
	}
	fmt.Printf("amq-board: serving http://%s/%s/\n", host, secret)
	record := serveRecord{URL: "http://" + host, Token: secret, PID: pid, StartedAt: time.Now().UTC()}
	if err := writeServeFile(record); err != nil {
		logf("serve.json not written; local clients will not find this server: %v", err)
	}
	if holder, herr := launch.HolderOf(pid); herr == nil {
		record.ProcessStart = holder.ProcessStart
		record.WriteToken = live.WriteToken
		if err := writeServeFile(record); err != nil {
			logf("serve.%d.json not written: %v", pid, err)
		}
	}

	go func() { live.Loop(ctx, board.ServeEvery) }()
	// The each-Serve call gets its own result channel. A planned stop
	// closes (and therefore triggers the return of) the currently-bound
	// Serve; I drain that channel immediately before starting the next
	// Serve so a stale closed-listener error can never be misread as a
	// post-resume failure (lead #4).
	var served chan error
	startServe := func(ln net.Listener) {
		served = make(chan error, 1)
		go func() { served <- srv.Serve(ln) }()
	}
	startServe(ln)

	// R6 refresh driver (one per running pid). State lives beside
	// serve.<pid>.json so a service sharing the same home does not race on
	// the record. Replace hand-off captures the listener descriptor BEFORE
	// the http server stops (so an unready candidate leaves the listener
	// usable); the driver passes the new descriptor through env only.
	stateDir := filepath.Join(pidDir, "board")
	ctrl := newBoardServeController(stateDir, pid, logf)
	refresh := newServeRefreshDriver(ctrl, logf)
	// R2 settle on the new image: after one clean serving pass (Serve
	// still running, no exit yet and no error waiting in `served`), the
	// new image reports its own success. On the first session we have no
	// fresh arm to settle — only the recut state's armed attempt of THIS
	// pid+controller matters. We settle conflict-free once and the
	// controller's Settle is idempotent for a missing arm.
	// Settle after the first clean serving pass on the new image.
	// Controller.Settle is keyed to the running image's own digest/version
	// captured at start; a hold exists only when the prior image armed
	// this exact running image. No loop is introduced: on a fresh start
	// the controller returns ErrNoArmedAttempt and we never retry.
	refresh.settle(time.Now())

	code := 0
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case err := <-served:
			fmt.Fprintln(os.Stderr, "amq-board:", err)
			code = exitGeneral
			break loop
		case <-ticker.C:
			if admitted.admitted.Load() != 0 {
				continue
			}
			dec, _ := refresh.tick(time.Now())
			if dec.State != selfupgrade.StateReady {
				continue
			}
			listenerFile, err := listenerDup(ln)
			if err != nil {
				logf("self-refresh listener hand-over failed: %v", err)
				continue
			}
			if err := clearCloseOnExec(listenerFile); err != nil {
				_ = listenerFile.Close()
				logf("self-refresh listener hand-over failed: %v", err)
				continue
			}
			// Stop admission on the listening socket AND cancel any
			// future request carried by an already-open keep-alive
			// connection. srv.SetKeepAlivesEnabled(false) closes each
			// keep-alive connection after its current handler
			// completes, so no further requests arrive there. Closing
			// ln blocks new connections.
			srv.SetKeepAlivesEnabled(false)
			_ = stopAdmission(ln)
			drained := admitted.waitAdmittedBounded(answerTimeout + 5*time.Second)
			// Drain results: drain the *old* Serve goroutine's buffered
			// value — it always finishes once we close ln — before any
			// resume binds the next Serve call.
			<-served
			if !drained {
				// R6: when handlers outlast the action timeout +margin,
				// abandon the refresh and resume. The stale Serve's
				// buffered result is dropped from the variable; the
				// next startServe uses a fresh channel.
				_ = setCloseOnExec(listenerFile)
				ln = mustListenerFromFile(listenerFile, logf)
				_ = listenerFile.Close()
				if ln == nil {
					code = exitGeneral
					break loop
				}
				srv.SetKeepAlivesEnabled(true)
				startServe(ln)
				continue
			}
			newEnv := withListenerFDInEnv(os.Environ(), listenerFile, ln.Addr())
			replaceErr := refresh.replaceWithArmedAttempt(dec, os.Args, newEnv)
			// Replace on success never returns. On return, restore the
			// close-on-exec bit and continue serving on the saved
			// listener descriptor.
			_ = setCloseOnExec(listenerFile)
			if replaceErr != nil {
				logf("self-refresh deferred: %v", replaceErr)
				ln = mustListenerFromFile(listenerFile, logf)
				_ = listenerFile.Close()
				if ln == nil {
					code = exitGeneral
					break loop
				}
				srv.SetKeepAlivesEnabled(true)
				startServe(ln)
				continue
			}
			_ = listenerFile.Close()
			break loop
		}
	}
	// End the view: no new request, then wait for the running refresh,
	// whose commands the cancelled context kills.
	stop()
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shut)
	live.Wait()
	removeServeFile(record.PID)
	return code
}

// mustListenerFromFile wraps the original *os.File in a net.Listener
// via net.FileListener (which duplicates the descriptor). Returns nil on
// wrap failure; the caller closes *os.File regardless and aborts the
// refresh branch. Used on every post-return / post-timeout resume.
func mustListenerFromFile(f *os.File, logf func(string, ...any)) net.Listener {
	nl, err := net.FileListener(f)
	if err != nil {
		logf("self-refresh resume: %v", err)
		return nil
	}
	return nl
}

// serveFile is the discovery record of a running serve, below ~/.amq.
const serveFile = "serve.json"

// serveRecord is what a local client needs to read a running serve:
// URL/<token>/model.json. The record is stale when PID is not alive.
//
// ProcessStart and WriteToken are present ONLY in serve.<pid>.json — they
// are the adoption secrets for self-refresh (R6). writeServeFile omits
// them from serve.json, which keeps its current discovery shape.
type serveRecord struct {
	URL          string    `json:"url"`
	Token        string    `json:"token"`
	PID          int       `json:"pid"`
	StartedAt    time.Time `json:"started_at"`
	ProcessStart string    `json:"process_start,omitempty"`
	WriteToken   string    `json:"write_token,omitempty"`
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

// publicServeRecord is the discovery-only view of a serveRecord: it
// carries URL, Token (the URL secret), PID and StartedAt, but never the
// sealed adoption secrets (R6 — ProcessStart and WriteToken). Both
// writers of serve.json — writeServeFile on initial publication and
// removeServeFile when the pointer has to move to a younger live serve
// once this one stops — MUST go through this helper before they marshal,
// so neither leaks the hand-over material to the discovery path local
// clients read.
func publicServeRecord(r serveRecord) serveRecord {
	r.ProcessStart, r.WriteToken = "", ""
	return r
}

// writeServeFile publishes r as this serve's own record and as
// ~/.amq/board/serve.json, atomically, mode 0600: the token in it opens every
// route of the server.
//
// serve.<pid>.json is the sealed hand-over record (R6): it carries the
// process-start token and the action write token in addition to the
// discovery fields. serve.json (the discovery pointer reachable by other
// clients) only carries the discovery fields, so its JSON shape today does
// not change.
func writeServeFile(r serveRecord) error {
	selfData, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	selfData = append(selfData, '\n')
	public := publicServeRecord(r)
	publicData, err := json.MarshalIndent(public, "", "  ")
	if err != nil {
		return err
	}
	publicData = append(publicData, '\n')
	return withServeLock(func(dir string) error {
		if _, err := fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(filepath.Base(dir), ownServeFile(r.PID)), selfData, 0o600); err != nil {
			return err
		}
		if _, err := fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(filepath.Base(dir), serveFile), publicData, 0o600); err != nil {
			return err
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
		next = publicServeRecord(next)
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
