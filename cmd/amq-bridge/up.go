package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/loginservice"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

var (
	startUpWatch     = watchUpLoop
	startUpFromStore = selfupgrade.RunFromStore
	newUpWatcher     = func() (*upWatcher, error) { return newRealUpWatcher() }
)

type upWatcher struct {
	events <-chan fsnotify.Event
	errors <-chan error
	add    func(string) error
	close  func() error
}

func newRealUpWatcher() (*upWatcher, error) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	return &upWatcher{events: watcher.Events, errors: watcher.Errors, add: watcher.Add, close: watcher.Close}, nil
}

func runUp(args []string) error {
	fs := flag.NewFlagSet("amq-bridge up", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", os.Getenv(sessionpin.EnvRoot), "local AMQ root")
	useLink := fs.Bool("link", false, "serve and exchange paired mail and signed agent lists through amq-link")
	ensure := fs.Bool("ensure", false, "write the launchd template and exit")
	ack := fs.Bool("acknowledge-empty-ledger", false, "allow start when mail exists and the v3 ledger is empty")
	once := fs.Bool("once", false, "run one status tick and exit")
	interval := fs.Duration("interval", 15*time.Minute, "owed-mail timer")
	noSelfUpgrade := fs.Bool("no-self-upgrade", false, "keep the current binary when a newer release is installed")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*root) == "" {
		return fmt.Errorf("bridge root is required")
	}
	var native *link.Provider
	var lease *zapgate.WriterLease
	var err error
	if *useLink {
		if *ensure || *once {
			return usageError("--link cannot be used with --once or --ensure")
		}
		native, err = link.NewCourier(*root, func(err error) { fmt.Fprintln(os.Stderr, "amq-bridge:", err) })
		if err != nil {
			return err
		}
		*root = native.Path
		if _, err := checkLinkCommands(*root, native.Bindings(linkipc.Mail), nil); err != nil {
			return err
		}
		lease, err = linkWriter(native)
	} else {
		lease, err = zapgate.AcquireWriterLease(*root)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return err
	}
	defer lease.Release()
	if err := xferv3.CheckEmptyLedger(*root, *ack); err != nil {
		if errors.Is(err, xferv3.ErrEmptyLedger) {
			return fmt.Errorf("%w; restore the ledger or add --acknowledge-empty-ledger only if you accept that an old message can arrive a second time", err)
		}
		return err
	}
	if *ensure {
		bin, warning, err := loginservice.StableBinary(os.Args[0], "amq-bridge")
		if warning != "" {
			fmt.Fprintln(os.Stderr, "amq-bridge:", warning)
		}
		if err != nil {
			return err
		}
		fmt.Print(xferv3.LaunchdPlist(bin, *root))
		return nil
	}
	if !*once {
		// The courier runs from the version store, so a package manager that
		// deletes the installed image leaves it a named image.
		if err := startUpFromStore(version); err != nil {
			fmt.Fprintln(os.Stderr, "amq-bridge: keeps running from the installed image:", err)
		}
	}
	err = xferv3.HoldPID(*root, version, func() error {
		if *once {
			_, err := printStatus(*root)
			return err
		}
		logf := func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }
		ctrl := newUpController(*root, version, *noSelfUpgrade)
		// Only persistent options cross an upgrade. A lost ledger needs fresh consent.
		argv := []string{os.Args[0], "up", "--root", *root, "--interval", interval.String()}
		driver := &upRefreshDriver{ctrl: ctrl, argv: argv, env: os.Environ(), now: time.Now, logf: logf}
		if native != nil {
			// The PID lock remains held. No idle link courier can block a move.
			if err := os.MkdirAll(filepath.Join(*root, "bridge", "tx"), 0700); err != nil {
				return err
			}
			lease.Release()
			driver.argv = append(driver.argv, "--link")
			driver.admit = func() (func(), error) {
				held, err := linkWriter(native)
				if err != nil {
					return nil, err
				}
				return held.Release, nil
			}
			return watchCourier(context.Background(), *root, *interval, driver, native)
		}
		return startUpWatch(context.Background(), *root, *interval, driver)
	})
	if native != nil && (errors.Is(err, xferv3.ErrUpRunning) || errors.Is(err, syscall.EADDRINUSE)) {
		return fmt.Errorf("another courier is running; stop it before starting the courier for queue %q: %w", *root, err)
	}
	return err
}

func runStatus(args []string) error {
	fs := flag.NewFlagSet("amq-bridge status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", os.Getenv(sessionpin.EnvRoot), "local AMQ root")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*root) == "" {
		return fmt.Errorf("bridge root is required")
	}
	_, err := printStatus(*root)
	printUpRefresh(*root, "amq-bridge")
	return err
}

func runDiscard(args []string) error {
	fs := flag.NewFlagSet("amq-bridge discard", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", os.Getenv(sessionpin.EnvRoot), "local AMQ root")
	peerName := fs.String("peer", "", "peer host")
	idText := fs.String("id", "", "transfer id")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*root) == "" {
		return fmt.Errorf("bridge root is required")
	}
	peer, err := xferv3.ParseHost(*peerName)
	if err != nil {
		return err
	}
	id, err := xferv3.ParseID(*idText)
	if err != nil {
		return err
	}
	admission, err := zapgate.Admit(*root)
	if err != nil {
		return err
	}
	defer admission.Release()
	if err := xferv3.Discard(*root, peer, id); err != nil {
		return err
	}
	fmt.Printf("discarded peer=%s id=%s\n", peer.String(), id.String())
	return nil
}

var collectUpStatus = xferv3.CollectStatus

func printStatus(root string) (xferv3.Report, error) {
	report, err := collectUpStatus(root)
	if err != nil {
		return report, err
	}
	fmt.Printf("owed=%d oldest=%s ledger_bytes=%d uncertain=%d\n", len(report.Owed), report.OldestAge.Round(time.Second), report.LedgerBytes, report.Uncertain)
	for _, item := range report.Owed {
		reason := item.Reason
		if reason == "" {
			reason = "owed"
		}
		fmt.Printf("peer=%s id=%s reason=%s age=%s\n", item.Peer, item.ID, reason, item.Age.Round(time.Second))
	}
	if report.Unhealthy {
		return report, fmt.Errorf("xferv3: status is unhealthy")
	}
	return report, nil
}

func watchUpLoop(ctx context.Context, root string, interval time.Duration, refresh upRefresher) error {
	return watchCourier(ctx, root, interval, refresh, nil)
}

func watchCourier(ctx context.Context, root string, interval time.Duration, refresh upRefresher, native *link.Provider) error {
	for ctx.Err() == nil {
		replace, err := watchUpPass(ctx, root, interval, refresh, 30*time.Second, native)
		if err != nil {
			return err
		}
		if !replace {
			return nil
		}
	}
	return nil
}

func watchUpPass(ctx context.Context, root string, interval time.Duration, refresh upRefresher, refreshInterval time.Duration, native *link.Provider) (bool, error) {
	pass, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	watcher, err := newUpWatcher()
	if err != nil {
		return false, err
	}
	closed := false
	defer func() {
		if !closed {
			_ = watcher.close()
		}
	}()
	tx := filepath.Join(root, "bridge", "tx")
	if native == nil {
		if err := os.MkdirAll(tx, 0o700); err != nil {
			return false, err
		}
	}
	if err := watchTxTree(watcher, tx); err != nil {
		return false, err
	}
	cleanTick := func() {
		if err := settleStatusTick(root, refresh); err != nil {
			fmt.Fprintf(os.Stderr, "amq-bridge: %v\n", err)
		}
	}
	var dialer *upDialScheduler
	var failed <-chan error
	var services *linkServices
	if native != nil {
		dialer = newLinkDialer(native)
		services, err = listenLink(pass, native, dialer)
		if err != nil {
			dialer.close()
			return false, err
		}
		defer services.close()
		failed = services.failed
	} else {
		dialer, err = newUpDialer(root)
		if err != nil {
			return false, err
		}
	}
	defer dialer.close()
	// The 100 ms dial tick exists only while at least one dial record is
	// scheduled: an up with none must cost nothing. The scheduler reports
	// the transitions; the tick starts on the first record and stops after
	// the last one is cleared.
	var dialC <-chan time.Time
	var dialTicker *time.Ticker
	defer func() {
		if dialTicker != nil {
			dialTicker.Stop()
		}
	}()
	dialer.onPeersChanged = func(hasPeers bool) {
		if hasPeers && dialTicker == nil {
			dialTicker = time.NewTicker(100 * time.Millisecond)
			dialC = dialTicker.C
		}
		if !hasPeers && dialTicker != nil {
			dialTicker.Stop()
			dialTicker, dialC = nil, nil
		}
	}
	if dialer.hasPeers() {
		dialer.onPeersChanged(true)
	}
	cleanTick()
	timer := time.NewTimer(jitter(interval))
	defer timer.Stop()
	// The rescan cadence is independent of the tx cleanup interval and of
	// tx traffic: one readdir every 5 s is the only cost with no records,
	// and a new, changed, or refused record is re-read at that rescan.
	rescanTicker := time.NewTicker(5 * time.Second)
	defer rescanTicker.Stop()
	refreshTicker := time.NewTicker(refreshInterval)
	defer refreshTicker.Stop()
	for {
		select {
		case err := <-failed:
			return false, err
		case ev, ok := <-watcher.events:
			if !ok {
				return false, nil
			}
			if ev.Op&(fsnotify.Create|fsnotify.Rename) != 0 {
				info, err := os.Stat(ev.Name)
				if err == nil && info.IsDir() {
					_ = watcher.add(ev.Name)
					// The first file may have arrived before the new peer
					// directory was watched. Coalesce it with the file event.
					if native != nil && filepath.Dir(ev.Name) == tx {
						dialer.txChanged(filepath.Base(ev.Name))
					}
				}
			}
			// Only a new transfer file arms the tx dial: consumption and
			// refusal notes are this host's own exchange output, and each
			// sending exchange must not trigger a second connection.
			if ev.Op&(fsnotify.Create|fsnotify.Write) != 0 {
				dialer.txChanged(upDialPeerName(ev.Name, root))
			}
			cleanTick()
			resetTimer(timer, interval)
		case <-timer.C:
			_ = watchTxTree(watcher, tx)
			cleanTick()
			resetTimer(timer, interval)
		case <-rescanTicker.C:
			if services != nil {
				services.checkCompanion()
			}
			dialer.rescan()
		case err := <-watcher.errors:
			if err != nil {
				return false, err
			}
		case now := <-dialC:
			if services == nil || services.ready.Load() {
				dialer.tick(now)
			}
		case <-refreshTicker.C:
			if refresh != nil {
				if err := refresh.settle(); err != nil {
					fmt.Fprintf(os.Stderr, "amq-bridge: self-refresh settle: %v\n", err)
					continue
				}
			}
		case <-pass.Done():
			return false, nil
		}
		if pass.Err() != nil {
			return false, nil
		}
		if refresh == nil {
			continue
		}
		replace, err := refresh.armReady()
		if err != nil {
			fmt.Fprintln(os.Stderr, "amq-bridge:", err)
			continue
		}
		if replace != nil {
			timer.Stop()
			if err := watcher.close(); err != nil {
				fmt.Fprintf(os.Stderr, "amq-bridge: close file watcher: %v\n", err)
			}
			closed = true
			refreshTicker.Stop()
			stop()
			dialer.close()
			if services != nil {
				services.close()
			}
			replace()
			return true, nil
		}
	}
}

func settleStatusTick(root string, refresh upRefresher) error {
	report, err := printStatus(root)
	return settleStatusReport(report, err, refresh)
}

func settleStatusReport(report xferv3.Report, reportErr error, refresh upRefresher) error {
	// An unhealthy report proves the running status query completed; an I/O
	// failure does not. Business-loop health must not suppress process recovery.
	if reportErr != nil && !report.Unhealthy {
		return reportErr
	}
	if refresh != nil {
		if err := refresh.settle(); err != nil {
			return fmt.Errorf("self-refresh settle: %w", err)
		}
	}
	return nil
}

func watchTxTree(watcher *upWatcher, tx string) error {
	if err := watcher.add(tx); err != nil {
		return err
	}
	entries, err := os.ReadDir(tx)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if err := watcher.add(filepath.Join(tx, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func resetTimer(timer *time.Timer, interval time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(jitter(interval))
}

func jitter(interval time.Duration) time.Duration {
	if interval <= 0 {
		return 15 * time.Minute
	}
	return interval + time.Duration(os.Getpid()%17)*time.Second
}
