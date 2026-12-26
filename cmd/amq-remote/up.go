package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/backoff"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/keepalive/registry"
	"github.com/avivsinai/agent-message-queue/internal/remote/manifest"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// spawner is the interface for launching a serve child process. The default
// implementation uses exec.Command; tests inject a fake to avoid real
// processes (Claude's correction: no child processes in tests).
type spawner interface {
	// Spawn starts serve with the given args and returns a handle that can be
	// waited on. The returned process exposes ExitCode() (nil if still running).
	Spawn(ctx context.Context, args []string) (process, error)
}

// process is a waited-on child.
type process interface {
	// Wait blocks until the process exits, returning its exit code.
	Wait() (int, error)
	// Signal sends a signal to the process.
	Signal(sig os.Signal) error
}

// execProcess wraps exec.Cmd.
type execProcess struct{ cmd *exec.Cmd }

func (p *execProcess) Wait() (int, error) {
	err := p.cmd.Wait()
	if p.cmd.ProcessState != nil {
		return p.cmd.ProcessState.ExitCode(), nil
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

func (p *execProcess) Signal(sig os.Signal) error {
	if p.cmd.Process == nil {
		return errors.New("no process")
	}
	return p.cmd.Process.Signal(sig)
}

// execSpawner launches the amq-remote binary as a serve child.
//
// waitDelay bounds how long os/exec waits after the context
// is cancelled (SIGTERM delivered) before killing the child with SIGKILL.
// Without it, a serve that ignores SIGTERM keeps the up process alive for
// an unbounded time - observed 10s+ and still counting. The delay is the
// shutdown bound the supervisor contract promises: SIGTERM, then a grace
// period, then the kernel takes the child and up exits.
type execSpawner struct {
	image     string
	argv0     string
	waitDelay time.Duration
	// env, when non-nil, replaces the child's environment. nil inherits.
	env []string
}

func (s *execSpawner) Spawn(ctx context.Context, args []string) (process, error) {
	cmd := exec.CommandContext(ctx, s.image, args...)
	cmd.Args[0] = s.argv0
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	if s.env != nil {
		cmd.Env = s.env
	}
	if s.waitDelay > 0 {
		cmd.WaitDelay = s.waitDelay
	}
	cmd.Cancel = func() error {
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execProcess{cmd: cmd}, nil
}

// mustDefaultRegistryPath returns the keepalive companion registry path.
func mustDefaultRegistryPath() string {
	path, err := registry.DefaultPath()
	if err != nil {
		return ""
	}
	return path
}

// up runs serve under supervision: spawn, respawn on non-zero exit with
// exponential backoff (reusing keepalive's failure-backoff constants), and
// stop on clean exit 0. newSpawner builds the spawner from the --self path;
// run passes newExecSpawner.
//
// Lifetime ownership: the registry's per-write flock protects one
// WRITE, not the process lifetime — two sequential Upserts from two ups would
// both succeed and the second exit's Forget would empty the registry under
// the live first endpoint. up therefore acquires a process-lifetime flock on
// <registry>.up-<entryid>.lock BEFORE spawning. The kernel releases it when
// the up process dies; a second up on the same root fails the non-blocking
// flock and refuses. Only the owner removes the registration (its deferred
// Forget runs under the lifetime lock it still holds).
func up(args []string, stdout, stderr io.Writer, newSpawner func(self string) spawner) (int, error) {
	// ONE FlagSet declares up's flags plus serve's forwardable set:
	// registering root/json/me again after newUpFlagSet added them would
	// panic "flag redefined: root" on every real invocation.
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c := addCommon(fs)
	sf := defineServeFlags(fs, "remote")
	me := sf.me
	registryPath := fs.String("registry", mustDefaultRegistryPath(), "keepalive companion registry file path")
	maxRestarts := fs.Int("max-restarts", 0, "maximum respawns before giving up (0 = unlimited)")
	self := fs.String("self", "", "amq-remote executable path to spawn serve (default this executable)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stdout)
			fs.PrintDefaults()
			return 0, nil
		}
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "%v", err)
	}
	if len(fs.Args()) > 0 {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "up takes no positional arguments (got %q)", fs.Args()[0])
	}
	if *sf.poll <= 0 {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "--poll must be positive (got %s)", *sf.poll)
	}
	if *sf.discover {
		// Discovery never supervises: it returns before the registry dir,
		// the lifetime lock and phantom reclaim, so it works while another
		// up owns this root.
		stateDir, err := c.stateDir()
		if err != nil {
			return protocol.ExitUsage, err
		}
		manifestFile := manifest.DefaultPath(stateDir)
		if *sf.manifestPath != "" {
			manifestFile = *sf.manifestPath
		}
		return discoverAndPrint(c.root, stateDir, manifestFile, *sf.codexSocket, stdout, stderr)
	}
	regPath := *registryPath
	var err error
	if regPath == "" {
		regPath, err = registry.DefaultPath()
		if err != nil {
			return 0, fmt.Errorf("registry path: %w", err)
		}
	}
	// Stable identity before any derivation or persistence:
	// deriving the registry/lifetime identity from a NOT-YET-EXISTING root
	// canonicalizes lexically (macOS: /tmp/...), but once serve creates the
	// root the same path resolves through its symlink (/private/tmp/...) and
	// the persisted entry ID no longer matches its identity — a second up
	// then hit "registry file is corrupt" instead of the ownership refusal.
	// Complete the root layout first and canonicalize ONCE; every identity
	// derivation, the registry row, and the serve child all use the same
	// resolved path afterwards.
	if c.root == "" {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "up: --root or AM_ROOT is required")
	}
	if !filepath.IsAbs(c.root) {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "up: AM_ROOT must be absolute")
	}
	// Before the first refusal: a login service repeats it every 10 s.
	stderr = logSink(filepath.Join(c.root, stateDirName), stderr)
	admission, err := zapgate.Admit(c.root)
	if err != nil {
		return protocol.ExitActionRequired, err
	}
	defer admission.Release()
	if err := requireQueue("up", c.root); err != nil {
		return protocol.ExitActionRequired, err
	}
	if err := fsq.EnsureRootDirs(c.root); err != nil {
		return 0, fmt.Errorf("prepare root %s: %w", c.root, err)
	}
	canonical, err := registry.CanonicalRoot(c.root)
	if err != nil {
		return 0, fmt.Errorf("canonicalize root %s: %w", c.root, err)
	}
	c.root = canonical
	entryID := registry.EntryID(c.root, *me, "remote", c.root)

	// Process-lifetime ownership before anything is spawned or written.
	// The secure parent directory is prepared first: otherwise creating the
	// lock would fail ENOENT when the keepalive home does not exist yet, and
	// that FS error would be mislabeled "another owner".
	if err := prepareSecureDir(filepath.Dir(regPath)); err != nil {
		return 0, fmt.Errorf("prepare registry directory: %w", err)
	}
	lifetime, err := acquireLifetimeLock(regPath, entryID)
	if err != nil {
		if errors.Is(err, errLifetimeHeld) {
			// Name the running owner so the operator has something to inspect
			// or kill — the lock holder's pid when the
			// kernel can discover it, 0 meaning unknown, plus the entry id.
			return protocol.ExitActionRequired, protocol.Refuse(protocol.CodeEndpointAlreadyRunning,
				"up: another up already supervises root %s (registry %s, owner pid %d, entry %s)",
				c.root, regPath, lifetimeOwnerPid(regPath, entryID), entryID)
		}
		return 0, fmt.Errorf("acquire lifetime lock: %w", err)
	}
	defer func() { _ = lifetime.Close() }()

	store := registry.New(regPath)
	// Reclaim phantom companion rows before registering. A
	// kill -9 on up skips its deferred Forget, leaving a row that supervise
	// skips, GC keeps as not-detached, and doctor reports active forever -
	// and whose target ownership BLOCKS the fresh up at Upsert. A row whose
	// lifetime lock is NOT held has no living supervisor; reclaim it under
	// the registration lock. Probe errors fail closed (the row stays and
	// the error surfaces; never a silent removal).
	reclaimed, rerr := reclaimPhantomCompanions(store, regPath, entryID)
	if rerr != nil {
		return 0, fmt.Errorf("reclaim phantom companion rows: %w", rerr)
	}
	for _, id := range reclaimed {
		say(stderr, "amq-remote up: reclaimed stale companion row %s (lifetime lock not held)", id)
	}
	entry := registry.Entry{
		ID:      entryID,
		Root:    c.root,
		Agent:   *me,
		Adapter: "remote",
		Target:  c.root,
		State:   registry.StateActive,
	}
	if _, err := store.Upsert(entry); err != nil {
		// A target owned by ANOTHER up refuses this up — the same "one up per
		// root" condition the lifetime flock enforces,
		// so it gets the same positive refusal shape (exit 6,
		// endpoint_already_running), not an untyped exit-1 error surface
		// that scripts reading exit 6 miss. The registry error text carries
		// the existing_owner/existing_id detail.
		if errors.Is(err, registry.ErrTargetOwned) {
			return protocol.ExitActionRequired, protocol.Refuse(protocol.CodeEndpointAlreadyRunning,
				"up: another up already owns root %s (registry %s): %v", c.root, regPath, err)
		}
		return 0, fmt.Errorf("register companion in keepalive registry: %w", err)
	}
	defer func() {
		// Only the lifetime owner reaches this Forget: the lock above is
		// released after the registration is removed, so a racing second up
		// can claim the slot only after it is actually empty. A cleanup
		// failure is never silent: a leftover row would present a
		// dead endpoint as active to every registry consumer.
		if _, ferr := store.Forget(entryID); ferr != nil {
			say(stderr, "amq-remote up: WARNING: could not remove registration %s from %s: %v", entryID, regPath, ferr)
		}
	}()
	say(stderr, "amq-remote up: supervising serve for root %s (registry %s)", c.root, regPath)

	// Serve args: forward --root and --me plus every serve flag the user
	// passed, preserving parsed values (--fake=false must not be forwarded
	// bare as --fake, which would flip an explicit opt-out back on).
	serveArgs := buildServeArgs(fs, c.root, *me)

	image, argv0 := *self, *self
	locator := ""
	var refresh *remoteRefresh
	explicitSelf := *self != ""
	if explicitSelf {
		serveArgs = append(serveArgs, "--no-self-upgrade")
		say(stderr, "amq-remote up: --self names the serve image; self-refresh is off for this run")
	} else {
		image = upServeImage()
		locator = selfupgrade.DefaultLocator()
		argv0 = locator
		if argv0 == "" {
			argv0 = image
		}
		refresh = newRemoteRefreshController(filepath.Join(c.root, stateDirName), replacementArgs(fs, c.root), *sf.noSelfUpgrade)
	}
	sp := newSpawner(image)
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	cfg := upConfig{
		maxRestarts: *maxRestarts,
		backoffBase: backoff.DefaultBase,
		backoffMax:  backoff.DefaultMax,
		serveArgs:   serveArgs,
		refresh:     refresh,
	}
	if configured, ok := sp.(*execSpawner); ok {
		configured.image, configured.argv0 = image, argv0
		if explicitSelf {
			configured.env = omitInstalledImageEnv(os.Environ())
		} else {
			configured.env = supervisedRemoteEnv(nil, locator)
		}
	}
	// Release admission before the supervision loop. The serve child
	// holds its own writer lease.
	admission.Release()
	return runUpLoop(ctx, cfg, sp, stderr)
}

// upServeImage is the incumbent; the separately derived locator is argv[0].
func upServeImage() string {
	return upIncumbentImage()
}

func omitInstalledImageEnv(env []string) []string {
	out := env[:0]
	for _, entry := range env {
		if !strings.HasPrefix(entry, selfupgrade.EnvInstalledImage+"=") {
			out = append(out, entry)
		}
	}
	return out
}

func newExecSpawner(self string) spawner {
	return &execSpawner{image: self, argv0: self, waitDelay: upWaitDelay, env: supervisedRemoteEnv(nil, self)}
}

// prepareSecureDir creates dir (and parents) with 0700 and tightens an
// EXISTING directory to 0700 as well: a creation-only chmod would leave a
// pre-existing 0755 keepalive home loose, and the later registry refusal
// would point at the registry instead of the directory the
// caller must fix. A home below ~/.amq (registry.DefaultHome on a fresh
// install) gets ~/.amq from amqhome first, so MkdirAll never creates it
// unchecked.
func prepareSecureDir(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := registry.EnsureAMQHomeFor(dir); err != nil {
			return err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		return os.Chmod(dir, 0o700)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	// Existing directory: enforce the same 0700 guarantee the name promises.
	return os.Chmod(dir, 0o700)
}

// lifetimeOwnerPid reports the pid recorded by the entry's lifetime lock
// holder (the exit-6 refusal must name the owner). This is
// a best-effort recorded pid, not verified process identity — never an
// authority to kill a process, and the flock stays the only ownership
// authority. 0 means unknown; never an error source.
func lifetimeOwnerPid(regPath, entryID string) int {
	return lifetimeOwnerPidOS(regPath, entryID)
}

// acquireLifetimeLock takes an exclusive non-blocking flock on a dedicated
// lock file beside the registry. The lock lives for the process lifetime (the
// returned *os.File is held until Close), which is what makes a second up on
// the same root/agent refused even though both would Upsert fine.
func acquireLifetimeLock(regPath, entryID string) (*os.File, error) {
	lockPath := lockFilePath(regPath, entryID)
	// Create the parent directory first: otherwise a first use with a
	// not-yet-existing registry directory would hit ENOENT on open and be
	// reported as "another up already supervises" — a filesystem error
	// mislabeled as lock contention.
	if dir := filepath.Dir(lockPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("prepare lifetime lock directory: %w", err)
		}
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lifetime lock: %w", err)
	}
	if err := flockLifetime(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	// BSD flock does not record a pid, and an F_GETLK probe cannot see a
	// flock(2) holder (different lock namespaces; it reports pid 0 on
	// darwin and by documented semantics on Linux). So the holder
	// self-registers: truncate the body (AFTER the flock — never on open,
	// that would erase a live holder's record) and write the complete pid.
	// Truncation matters: WriteString alone leaves a suffix when a shorter
	// pid replaces a longer one ("123456\n" then "123\n" reads back
	// "123\n56\n" → unknown), so the refusal would print 0 for a real holder.
	// The pid is best-effort recorded text, NOT verified process identity — a
	// failed truncate can leave old numeric text and a partial write can
	// parse as a number — so it must never be used as authority to kill a
	// process. The flock, not the content, stays the only ownership
	// authority: a stale pid from a hard kill is harmless advisory text.
	if werr := f.Truncate(0); werr == nil {
		if _, werr := f.WriteString(strconv.Itoa(os.Getpid()) + "\n"); werr != nil {
			_ = werr // advisory only; unknown is an honest refusal value
		}
	}
	return f, nil
}

// reclaimPhantomCompanions removes companion (adapter "remote") rows whose
// process-lifetime lock is no longer held: the owning up died
// hard - kill -9 - and its deferred Forget never ran. Rows are reclaimed
// under the registration lock; the caller's own row and any row whose lock
// IS held (a live companion) are untouched. A probe error fails closed: the
// row survives and the error surfaces to the caller.
func reclaimPhantomCompanions(store *registry.Store, regPath, ownEntryID string) ([]string, error) {
	var reclaimed []string
	err := store.WithRegistrationLock(func() error {
		file, err := store.Load()
		if err != nil {
			return err
		}
		var stale []string
		for _, e := range file.Entries {
			if e.Adapter != "remote" || e.ID == ownEntryID {
				continue
			}
			held, err := registry.ProbeLifetimeLock(regPath, e.ID)
			if err != nil {
				// Fail closed: an unprobeable row is not provably dead.
				return fmt.Errorf("probe lifetime lock for %s: %w", e.ID, err)
			}
			if !held {
				stale = append(stale, e.ID)
			}
		}
		if len(stale) == 0 {
			return nil
		}
		reclaimed = stale
		_, err = store.ForgetMany(stale)
		return err
	})
	return reclaimed, err
}

// lockFilePath derives the per-entry lifetime lock path from the registry
// path so tests and production share one derivation. Delegates to the
// registry package so doctor --ops probes the same file.
func lockFilePath(regPath, entryID string) string {
	return registry.LifetimeLockPath(regPath, entryID)
}

// upWaitDelay is the default SIGTERM grace before SIGKILL for a real serve
// child. Serve's own shutdown is fast when it cooperates;
// the delay only binds when it ignores SIGTERM.
const upWaitDelay = 10 * time.Second

// upStopExitCode is the exit class that terminates supervision: serve
// refused its configuration (action required), and a respawn would replay
// the same refusal. It is not 2: the Go runtime exits 2 on an unrecovered
// panic, and a crashed serve is respawned. up parses serve's flags itself,
// so a flag refusal never reaches the child.
const upStopExitCode = protocol.ExitActionRequired

// upHealthyUptime is the runtime after which a child counts as having run
// healthily: the failure counter resets so the next crash
// waits the base backoff again, not an escalated step. Two times the base
// keeps the bar low in tests (inject a tiny base) while staying meaningful
// in production (a healthy serve runs far longer than two base steps).
func upHealthyUptime(base time.Duration) time.Duration { return 2 * base }

// upConfig holds the parameters for the supervision loop, separated so tests
// can inject a fake spawner and short backoff without real processes.
type upConfig struct {
	maxRestarts int
	backoffBase time.Duration
	backoffMax  time.Duration
	serveArgs   []string
	// now returns the current time; nil means time.Now. Tests inject it for
	// deterministic uptime measurements.
	now     func() time.Time
	refresh *remoteRefresh
}

// runUpLoop is the supervision loop: spawn, respawn on non-zero exit with
// keepalive's failure backoff, stop on clean exit 0.
// The spawner interface lets tests inject a fake (no real process). The
// supervisor's log lines go to stderr.
func runUpLoop(ctx context.Context, cfg upConfig, sp spawner, stderr io.Writer) (int, error) {
	now := cfg.now
	if now == nil {
		now = time.Now
	}
	// restart is the BACKOFF index: it resets on healthy uptime so the next
	// crash waits the base step again. budget is the LIFETIME respawn count
	// that --max-restarts bounds. Two counters, because one counter serving
	// both would forget the cap after any healthy-lived child.
	restart := 0
	budget := 0
	for {
		start := now()
		proc, err := sp.Spawn(ctx, cfg.serveArgs)
		if err != nil {
			say(stderr, "amq-remote up: spawn failed: %v", err)
		} else {
			code, werr := proc.Wait()
			if ctx.Err() != nil {
				// Context cancelled (SIGINT/SIGTERM to up): exit.
				say(stderr, "amq-remote up: shutting down")
				return 0, nil
			}
			if werr != nil {
				say(stderr, "amq-remote up: serve wait error: %v", werr)
			}
			if cfg.refresh != nil && code == upRefreshExitCode && ctx.Err() == nil {
				rerr := cfg.refresh.replaceUp()
				if errors.Is(rerr, selfupgrade.ErrNoArmedAttempt) || errors.Is(rerr, selfupgrade.ErrHandoffUnreadable) {
					say(stderr, "amq-remote up: no usable armed handoff for child exit 75; using ordinary supervision: %v", rerr)
				} else {
					if rerr != nil {
						say(stderr, "amq-remote up: installed release replacement did not apply; restarting the original supervisor without consuming its crash budget: %v", rerr)
					}
					continue
				}
			}
			if code == 0 {
				// Clean exit: up ends.
				say(stderr, "amq-remote up: serve exited cleanly (0)")
				return 0, nil
			}
			if code == upStopExitCode {
				// serve refused its configuration. Respawning replays the
				// same refusal forever. Propagate the code; up ends.
				say(stderr, "amq-remote up: serve exited %d (action required); not respawning", code)
				return code, nil
			}
			uptime := now().Sub(start)
			say(stderr, "amq-remote up: serve exited %d (ran %s)", code, uptime.Round(time.Millisecond))
			// A child that ran healthy-long did not fail immediately - the
			// crash it just suffered starts a fresh failure
			// series, so the counter resets and the next wait is the base
			// step, not an escalated one.
			if uptime >= upHealthyUptime(cfg.backoffBase) {
				say(stderr, "amq-remote up: healthy uptime %s; resetting backoff series", uptime.Round(time.Second))
				restart = 0
			}
		}
		restart++
		budget++
		if cfg.maxRestarts > 0 && budget > cfg.maxRestarts {
			say(stderr, "amq-remote up: max-restarts (%d) exceeded", cfg.maxRestarts)
			return 1, fmt.Errorf("max-restarts exceeded")
		}
		// The shared failure backoff step (exponential, capped).
		// The index (restart), not the budget, drives escalation.
		delay := backoff.Step(restart, cfg.backoffBase, cfg.backoffMax)
		say(stderr, "amq-remote up: respawning in %s (attempt %d)", delay, restart)
		select {
		case <-ctx.Done():
			return 0, nil
		case <-time.After(delay):
		}
	}
}

// replacementArgs is the command line of this up or serve for the release that
// replaces its image: the flags that were given, with their parsed values. The
// root is the path that this process serves, because the folder that a typed
// relative path started from can have another name by then.
func replacementArgs(fs *flag.FlagSet, root string) []string {
	args := []string{os.Args[0], fs.Name()}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "root" {
			args = append(args, "--root", root)
			return
		}
		args = append(args, "--"+f.Name+"="+f.Value.String())
	})
	return args
}

// buildServeArgs constructs the args to pass to serve, forwarding --root and
// --me plus every serve flag the user set, preserving parsed values —
// including explicit false. Go's flag package accepts --flag=false, so serve
// parses the forwarded form fine; dropping the value would silently flip an
// explicit --fake=false back to opt-in.
func buildServeArgs(fs *flag.FlagSet, root, me string) []string {
	args := []string{"serve", "--root", root, "--me", me}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "self", "registry", "max-restarts", "root", "me":
			// handled explicitly or up-specific
		default:
			args = append(args, "--"+f.Name+"="+f.Value.String())
		}
	})
	return args
}
