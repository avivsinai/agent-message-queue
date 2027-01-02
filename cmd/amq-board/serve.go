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
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
	"golang.org/x/term"
)

const serveUsage = `Usage: amq-board serve [--session <name>] [--port <n>] [--proxy-origin <https origin>] [--no-self-upgrade]

Serve the board on localhost. The token URL protects the page.
Serve collects updates when no other collector holds the board watch lock.
Configuration reloads on refresh; a refused edit keeps the last good value.
The project identity is fixed at start. Ctrl-C or SIGTERM stops the view.
--port keeps one localhost port across restarts. --proxy-origin also accepts
the page on one https://host[:port] served by a local HTTPS proxy, such as
tailscale serve; amq-board passkey add --address adds a passkey for it.
`

// wireOwnerActions gives the page server every owner write it accepts:
// answers, permission learning, gates and dialogs. The board has no retro
// run action: the scheduler runs the retro.
func wireOwnerActions(ctx context.Context, live *board.Live, store board.Store, pinned board.Env) {
	live.Submit = ownerAnswer(ctx, store, pinned)
	live.PermlearnDigest = func(ctx context.Context, q board.AnswerRequest) (string, error) {
		state, err := store.ReadContext(ctx)
		if err != nil {
			return "", errors.New("published board state is unavailable")
		}
		return boardPermlearnWriteDigest(state, q)
	}
	live.TeamCreateDigest = func(ctx context.Context, q board.AnswerRequest) (string, error) {
		if q.Action == board.ActionTeamLaunch {
			return store.TeamLaunchSignoffDigest(q, store.BaseRootID, pinned.Now())
		}
		return store.TeamRequestSignoffDigest(q, store.BaseRootID, pinned.Now())
	}
	live.Gate = ownerGate(ctx, store, pinned, gateApprovals)
	live.GateApprovals = gateApprovals
	live.DialogSignoff = func(model board.Model, q board.AnswerRequest) (board.DialogSignoffBinding, error) {
		return bindDialogSignoff(model, q, openGateApproval)
	}
	live.Dialog = ownerDialog(ctx, store, pinned, openGateApproval, func(ctx context.Context, model *board.Model, now time.Time) error {
		if err := gateApprovals(ctx, model, now); err != nil {
			return err
		}
		return dialogCards(ctx, model, now)
	})
	live.Dialogs = dialogCards
}

func runServe(args []string) int {
	flags := flag.NewFlagSet("amq-board serve", flag.ContinueOnError)
	log := boardServeLog(os.Stderr)
	flags.SetOutput(log)
	session := sessionFlag(flags, "resolve the board in this AMQ session")
	noSelfUpgrade := flags.Bool("no-self-upgrade", false, "keep the running release until restart")
	var network serveNetwork
	network.register(flags)
	flags.Usage = func() { _, _ = fmt.Fprint(log, serveUsage) }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if flags.NArg() != 0 {
		_, _ = fmt.Fprintf(log, "amq-board serve: unexpected arguments: %s\n", strings.Join(flags.Args(), " "))
		return exitUsage
	}
	if err := network.validate(); err != nil {
		_, _ = fmt.Fprintln(log, "amq-board serve:", err)
		return exitUsage
	}
	if err := boardRunFromStore(version); err != nil {
		_, _ = fmt.Fprintln(log, "amq-board: keeps running from the installed image:", err)
	}
	// Inherited descriptors are consumed here regardless of later routing,
	// ownership or adoption failures. They must never leak to answer actions.
	inheritedLn, inheritErr := inheritServeListener(os.Environ())
	inheritedV6, inheritV6Err := inheritServeIPv6Listener(os.Environ())
	refreshHandoff := inheritedLn != nil || inheritErr != nil || inheritedV6 != nil || inheritV6Err != nil
	adopted := false
	_ = os.Unsetenv(serveRefreshEnvName)
	_ = os.Unsetenv(serveRefreshIPv6EnvName)
	defer func() {
		// Before adoption we own the inbound listeners. Once adopted, their
		// serving loops own them; do not close them from this defer.
		if !adopted && inheritedLn != nil {
			_ = inheritedLn.Close()
		}
		if inheritedV6 != nil {
			_ = inheritedV6.Close()
		}
	}()
	dir, err := os.Getwd()
	if err != nil {
		_, _ = fmt.Fprintln(log, "amq-board:", err)
		return exitGeneral
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logf := func(format string, a ...any) {
		_, _ = fmt.Fprintf(log, "amq-board: "+format+"\n", a...)
	}

	env := newEnv(dir, execRunner{})
	amq, err := env.LookPath("amq")
	if err != nil {
		_, _ = fmt.Fprintln(log, "amq-board: installed amq unavailable")
		return exitGeneral
	}
	env.Run = execRunner{amqExe: amq}
	store, pinned, err := resolveBoardSession(ctx, env, *session)
	if err != nil {
		_, _ = fmt.Fprintln(log, "amq-board:", err)
		return exitcode.GetExitCode(err)
	}
	project, err := store.ReadProjectID(ctx)
	if err != nil {
		_, _ = fmt.Fprintln(log, "amq-board:", err)
		return exitcode.GetExitCode(err)
	}
	store.ProjectID = project
	collector := newServeCollector(ctx, dir, pinned, store, func(format string, args ...any) { _, _ = fmt.Fprintf(log, format, args...) })
	defer collector.Stop()
	cache := newServeSnapshot(&store, dir, amq, collector)
	passkeys, err := passkey.OwnerFile()
	if err != nil {
		_, _ = fmt.Fprintln(log, "amq-board:", err)
		return exitGeneral
	}
	host := ""
	build := serveBuilder(cache, time.Now, logf, stop)
	decorate := func(model board.Model) board.Model {
		status := passkey.StatusOf(passkeys.HostKeys(localhostName))
		if network.proxyOrigin != "" {
			status.Proxy = passkey.StatusOf(passkeys.HostKeys(addressHost(network.proxyOrigin))).State
		}
		model.Passkey = &status
		return model
	}
	openLinkKey := make([]byte, 32)
	if _, err := rand.Read(openLinkKey); err != nil {
		_, _ = fmt.Fprintln(log, "amq-board: could not initialize open-link challenges")
		return exitGeneral
	}
	live := &board.Live{
		Load: func() (board.FileConfig, []string) { return loadConfig(dir) }, Now: time.Now, Logf: logf, Ctx: ctx,
		Build: func(ctx context.Context, cfg board.FileConfig) board.Model {
			return decorate(build(ctx, cfg))
		},
		ReadyBytes:  cache.ready,
		ProxyOrigin: network.proxyOrigin,
		OpenLinkKey: openLinkKey,
		RootID:      store.BaseRootID,
	}
	live.AnswerNotice = ownerAnswerNotice(pinned)
	if live.AnswerNotice != "" {
		logf("warning: %s", live.AnswerNotice)
	}
	live.SetSignoffKeys(passkeys.HostKeys)
	if network.proxyOrigin != "" {
		live.PasskeyCeremony = forwardPasskeyCeremony(network.proxyOrigin, time.Now)
	}
	live.WriteToken, err = randomToken()
	if err != nil {
		_, _ = fmt.Fprintln(log, "amq-board: could not initialize action authority")
		return exitGeneral
	}
	wireOwnerActions(ctx, live, store, pinned)

	// An inherited listener may still hold the fixed port, so that port is
	// bound only when no listener was handed over or adoption failed.
	listenPort := network.port
	if inheritedLn != nil {
		listenPort = 0
	}
	ln, err := listenServe(listenPort)
	if err != nil {
		_, _ = fmt.Fprintln(log, "amq-board:", err)
		return exitGeneral
	}
	// Self-refresh adoption (R6): when the previous image left a descriptor
	// and a sealed hand-over record, take those instead of allocating new
	// ones, so the open browser page keeps its URL.
	pid := os.Getpid()
	var adoptedAddr, adoptReason, adoptedSecret string
	pidDir, err := amqhome.EnsureDir()
	if err == nil {
		if holder, herr := launch.HolderOf(pid); herr == nil {
			if inheritErr != nil {
				adoptReason = board.PublicCommandDetail("self-refresh descriptor unreadable", inheritErr)
			} else if inheritedLn != nil {
				// Adoption compares the kernel's bound address, not the env string.
				adoptedAddr = inheritedLn.Addr().String()
				r, reason := readServeRecordForAdoption(filepath.Join(pidDir, "board"), pid, holder, adoptedAddr)
				if reason == "" {
					_ = ln.Close()
					ln = inheritedLn
					adoptedSecret = r.Token
					live.WriteToken = r.WriteToken
					adopted = true
				} else {
					adoptReason = "self-refresh fell back to a fresh listener: " + reason
				}
			}
		} else if inheritedLn != nil || inheritErr != nil {
			adoptReason = board.PublicCommandDetail("self-refresh process-start unavailable", herr)
		}
	} else if inheritedLn != nil || inheritErr != nil {
		adoptReason = board.PublicCommandDetail("self-refresh home unavailable", err)
	}
	if !adopted && inheritedLn != nil {
		_ = inheritedLn.Close()
		if network.port != 0 {
			_ = ln.Close()
			ln, err = listenServe(network.port)
			if err != nil {
				_, _ = fmt.Fprintln(log, "amq-board:", err)
				return exitGeneral
			}
		}
	}
	if adopted && adoptReason == "" {
		// The registry record below publishes through writeServeFile.
	} else if adoptReason != "" {
		logf("amq-board: %s", adoptReason)
	}
	secret := ""
	if adopted {
		secret = adoptedSecret
	} else {
		var err error
		secret, err = randomToken()
		if err != nil {
			_ = ln.Close()
			_, _ = fmt.Fprintln(log, "amq-board:", err)
			return exitGeneral
		}
	}
	if inheritV6Err != nil {
		logf("self-refresh has no IPv6 listener: %s", board.PublicCommandDetail("IPv6 descriptor unreadable", inheritV6Err))
	}
	var v6 net.Listener
	switch chooseServeIPv6(adopted, refreshHandoff, inheritedV6, ln) {
	case serveIPv6Inherited:
		v6, inheritedV6 = inheritedV6, nil
	case serveIPv6Fresh:
		v6, err = listenLocalhostIPv6(ln.Addr().String())
		if err != nil {
			_ = ln.Close()
			_, _ = fmt.Fprintln(log, "amq-board: localhost IPv6 port unavailable; serve refused:", err)
			return exitGeneral
		}
	default:
		if adopted && inheritedV6 != nil {
			logf("self-refresh has no IPv6 listener: inherited address does not match the IPv4 port")
		}
	}
	if inheritedV6 != nil {
		_ = inheritedV6.Close()
		inheritedV6 = nil
	}
	host = ln.Addr().String()
	localhostHeld := v6 != nil || !localhostIPv6Exists()
	if localhostHeld {
		host, err = servePublicHost(ln.Addr().String())
		if err != nil {
			_ = ln.Close()
			if v6 != nil {
				_ = v6.Close()
			}
			fmt.Fprintln(os.Stderr, "amq-board serve:", err)
			return exitGeneral
		}
	}
	if !localhostHeld {
		live.SignoffReason = board.SignoffIPv4OnlyReason
	}
	live.ReadRequests()
	stored, storedOK, storedErr := store.ReadStoredProjection(ctx, live.ReloadConfig())
	if storedErr != nil {
		logf("stored projection not used: %v", storedErr)
	}
	if storedOK {
		stored = decorate(stored)
		cache.prime(stored)
		live.SeedStored(ctx, stored)
		go live.Refresh(ctx)
	} else {
		// With no usable background copy, preserve the existing synchronous start.
		live.Refresh(ctx)
	}
	if ctx.Err() != nil {
		return 0
	}
	record := serveRecord{URL: serveStoredURL(ln.Addr().String()), Token: secret, PID: pid, StartedAt: time.Now().UTC(), WriteToken: live.WriteToken, StoreDigest: storeDigest(store.Dir), ProxyOrigin: network.proxyOrigin}
	if holder, herr := launch.HolderOf(pid); herr == nil {
		record.ProcessStart = holder.ProcessStart
	}
	admitted := newServeAdmissions()
	srv := &http.Server{
		Handler:           admitted.wrap(live.Handler(secret, host)),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadTimeout:       20 * time.Second,
		ReadHeaderTimeout: 10 * time.Second,
	}
	output := log
	if log == os.Stderr {
		// Direct runs print the discovery URL on stdout; the login unit sends
		// it through the same bounded log as every other serve message.
		output = os.Stdout
	}
	_, _ = fmt.Fprint(output, serveAnnouncement(host, secret, serveRecordPath(), term.IsTerminal(int(os.Stdout.Fd()))))
	if err := writeServeFile(record); err != nil {
		logf("serve.json not written; local clients will not find this server: %s", board.PublicCommandDetail("serve record write failed", err))
	}

	go func() { live.Loop(ctx, board.ServeEvery) }()
	// Each Serve call gets its own result channel. A planned stop
	// closes (and therefore triggers the return of) the currently-bound
	// Serve; I drain that channel immediately before starting the next
	// Serve so a stale closed-listener error can never be misread as a
	// post-resume failure in the intended current Serve call.
	var served, servedV6 chan error
	startServe := func(ln net.Listener) {
		served = make(chan error, 1)
		server := srv
		go func() { served <- server.Serve(ln) }()
	}
	startServe(ln)
	serveIPv6 := func(v6 net.Listener) {
		servedV6 = nil
		if v6 != nil {
			servedV6 = make(chan error, 1)
			server := srv
			go func() { servedV6 <- server.Serve(v6) }()
		}
	}
	serveIPv6(v6)

	// The refresh driver has one controller per running pid. State lives beside
	// serve.<pid>.json so a service sharing the same home does not race on
	// the record. Replace hand-off captures both listener descriptors BEFORE
	// the http server stops (so an unready candidate leaves the listeners
	// usable); the driver passes the new descriptors through env only.
	stateDir := filepath.Join(pidDir, "board")
	ctrl := newBoardServeController(stateDir, pid, *noSelfUpgrade, logf)
	refresh := newServeRefreshDriver(ctrl, logf)

	code := 0
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()
	// Settle only after an idle serving observation with no queued error.
	firstCleanTick := time.NewTimer(500 * time.Millisecond)
	defer firstCleanTick.Stop()
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case err := <-served:
			_, _ = fmt.Fprintln(log, "amq-board:", err)
			code = exitGeneral
			break loop
		case err := <-servedV6:
			_, _ = fmt.Fprintln(log, "amq-board:", err)
			code = exitGeneral
			break loop
		case <-firstCleanTick.C:
			idle, stopServing, err := cleanServeObservation(ctx, served, admitted)
			if stopServing {
				_, _ = fmt.Fprintln(log, "amq-board:", err)
				code = exitGeneral
				break loop
			}
			if !refresh.settled {
				if idle {
					refresh.settle(time.Now())
				} else {
					firstCleanTick.Reset(100 * time.Millisecond)
				}
			}
		case <-ticker.C:
			idle, stopServing, err := cleanServeObservation(ctx, served, admitted)
			if stopServing {
				_, _ = fmt.Fprintln(log, "amq-board:", err)
				code = exitGeneral
				break loop
			}
			if !idle {
				continue
			}
			refresh.settle(time.Now())

			dec, ready := refresh.ready(time.Now())
			if !ready {
				continue
			}
			collector.Stop()
			nextLn, nextV6, outcome := stepBoardServeRefresh(serveRefreshInput{
				srv: &srv, ln: ln, v6: v6, admitted: admitted, dec: dec, refresh: refresh,
				env: os.Environ(), argv: os.Args, logf: logf,
				drainTimeout:   answerTimeout + 5*time.Second,
				receiveStopped: func() { <-served },
				receiveIPv6Stopped: func() {
					if servedV6 != nil {
						<-servedV6
					}
				},
				waitPageWork: live.WaitTimeout,
			})
			restartServeCollector(ctx, collector, outcome)
			switch outcome {
			case serveRefreshedNext:
				break loop
			case serveResumedOld:
				ln, v6 = nextLn, nextV6
				startServe(ln)
				serveIPv6(v6)
				continue
			case serveAborted:
				code = exitGeneral
				break loop
			case serveHoldCandidate:
				continue
			}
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

func restartServeCollector(ctx context.Context, collector *serveCollector, outcome serveRefreshOutcome) {
	if outcome == serveResumedOld || outcome == serveHoldCandidate {
		collector.Start(ctx)
	}
}

// cleanServeObservation gives a failed Serve or cancellation priority when
// its channel is already ready at the clean-tick observation.
func cleanServeObservation(ctx context.Context, served <-chan error, admitted *serveAdmissions) (idle bool, stop bool, serveErr error) {
	select {
	case <-ctx.Done():
		return false, true, context.Cause(ctx)
	case err := <-served:
		return false, true, err
	default:
		return admitted.count() == 0, false, nil
	}
}

// serveFile is the discovery record of a running serve, below ~/.amq.
const serveFile = "serve.json"

func serveRecordPath() string {
	home, err := amqhome.Dir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "board", serveFile)
}

// serveRecord is what a local client needs to read a running serve:
// URL/<token>/model.json. The record is stale when PID is not alive.
//
// ProcessStart and WriteToken are present ONLY in serve.<pid>.json — they
// are the adoption secrets for self-refresh (R6). writeServeFile omits
// them from serve.json. StoreDigest scopes a status URL to one resolved store;
// older records without it remain readable but never supply a status URL.
// ProxyOrigin, also only in serve.<pid>.json, tells `passkey add --address`
// which running board has that private HTTPS address.
type serveRecord struct {
	URL          string    `json:"url"`
	Token        string    `json:"token"`
	PID          int       `json:"pid"`
	StartedAt    time.Time `json:"started_at"`
	ProcessStart string    `json:"process_start,omitempty"`
	WriteToken   string    `json:"write_token,omitempty"`
	StoreDigest  string    `json:"store_digest,omitempty"`
	ProxyOrigin  string    `json:"proxy_origin,omitempty"`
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
// carries URL, Token (the URL secret), PID, StartedAt and StoreDigest, but never the
// sealed adoption secrets (R6 — ProcessStart and WriteToken) or ProxyOrigin. Both
// writers of serve.json — writeServeFile on initial publication and
// removeServeFile when the pointer has to move to a younger live serve
// once this one stops — MUST go through this helper before they marshal,
// so neither leaks the hand-over material to the discovery path local
// clients read.
func publicServeRecord(r serveRecord) serveRecord {
	r.ProcessStart, r.WriteToken, r.ProxyOrigin = "", "", ""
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

// serveRecordForStore reads only the manager PID's sealed record for one
// resolved store. Another live serve cannot hide or replace the service URL.
func serveRecordForStore(digest string, pid int) (serveRecord, string, bool) {
	if digest == "" {
		return serveRecord{}, "", false
	}
	home, err := amqhome.Dir()
	if err != nil {
		return serveRecord{}, "", false
	}
	dir := filepath.Join(home, "board")
	r, ok := readServeRecord(filepath.Join(dir, ownServeFile(pid)))
	if !ok || r.StoreDigest != digest || r.PID != pid || !pidAlive(pid) {
		return serveRecord{}, "", false
	}
	return r, filepath.Join(dir, serveFile), true
}

// removeServeFile removes this serve's own record. serve.json is removed only
// while it still names pid, and then it is replaced by the newest record of
// another serve that is still alive, so stopping one serve does not hide
// another. Records of dead serves are removed.
func removeServeFile(pid int) {
	_ = withServeLock(func(dir string) error {
		removeServeUpgradeFiles(dir, pid)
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
				removeServeUpgradeFiles(dir, r.PID)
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

func removeServeUpgradeFiles(dir string, pid int) {
	_ = os.Remove(filepath.Join(dir, passkeyCeremonyFile(pid)))
	state, lock := boardServeStatePaths(dir, pid)
	_ = os.Remove(state)
	_ = os.Remove(lock)
}

// serveStoredURL keeps the released discovery record compatible with older readers.
func serveStoredURL(listenAddr string) string { return "http://" + listenAddr }

// servePublicHost is the owner-facing WebAuthn origin for a proven dual-
// loopback serve. The discovery record keeps its literal listener URL, and
// status preserves that host instead of assuming an old serve has IPv6.
func servePublicHost(listenAddr string) (string, error) {
	_, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return "", err
	}
	return net.JoinHostPort(localhostName, port), nil
}

// listenLocalhostIPv6 holds [::1] on the board's port. A browser can resolve
// localhost to IPv6 first, so another program on that port would receive the
// token URL. A host without IPv6 continues with IPv4 only; any other error
// (the port is held) refuses.
func listenLocalhostIPv6(listenAddr string) (net.Listener, error) {
	_, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return nil, err
	}
	v6, err := net.Listen("tcp6", net.JoinHostPort("::1", port))
	if noIPv6(err) {
		return nil, nil
	}
	return v6, err
}

// localhostIPv6Exists reports whether [::1] can name a program on this
// computer. Only the errors that prove its absence (containers, WSL) return
// false: then nothing but 127.0.0.1 can answer for localhost.
func localhostIPv6Exists() bool {
	probe, err := net.Listen("tcp6", net.JoinHostPort("::1", "0"))
	if err == nil {
		_ = probe.Close()
	}
	return !noIPv6(err)
}

func noIPv6(err error) bool {
	return errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EAFNOSUPPORT) ||
		// Winsock reports its own numbers, which no other system uses.
		errors.Is(err, syscall.Errno(10047)) || errors.Is(err, syscall.Errno(10049))
}

type serveIPv6Source int

const (
	serveIPv6Fresh serveIPv6Source = iota
	serveIPv6Inherited
	serveIPv6Absent
)

func chooseServeIPv6(adopted, refreshHandoff bool, inheritedV6, v4 net.Listener) serveIPv6Source {
	if adopted && inheritedV6 != nil && sameServeLoopbackPort(v4, inheritedV6) {
		return serveIPv6Inherited
	}
	if !refreshHandoff {
		return serveIPv6Fresh
	}
	return serveIPv6Absent
}

func sameServeLoopbackPort(v4, v6 net.Listener) bool {
	v4Addr, v4OK := v4.Addr().(*net.TCPAddr)
	v6Addr, v6OK := v6.Addr().(*net.TCPAddr)
	return v4OK && v6OK && v4Addr.IP.Equal(net.IPv4(127, 0, 0, 1)) &&
		v6Addr.IP.Equal(net.IPv6loopback) && v4Addr.Port == v6Addr.Port
}

func serveAnnouncement(host, secret, recordPath string, terminal bool) string {
	if terminal {
		return fmt.Sprintf("amq-board: serving http://%s/%s/\n", host, secret)
	}
	return fmt.Sprintf("amq-board: serving http://%s; token URL in %s\n", host, recordPath)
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
			logf("GitHub token not read; each gh call reads it: %s", board.PublicCommandDetail("token read failed", err))
			return
		}
		viewer, err := execRunner{ghToken: token}.Run(ctx, env.Dir, []string{"gh", "api", "user", "--hostname", "github.com", "--jq", ".login"})
		login := strings.ToLower(strings.TrimSpace(string(viewer)))
		if err != nil || login == "" {
			logf("GitHub token not used: %s; each gh call reads the token", board.PublicCommandDetail("account query failed", err))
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
