package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/loginservice"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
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
	root := fs.String("root", os.Getenv("AM_ROOT"), "local AMQ root")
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
	if err := xferv3.CheckEmptyLedger(*root, *ack); err != nil {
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
	return xferv3.HoldPID(*root, version, func() error {
		if *once {
			return printStatus(*root)
		}
		logf := func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }
		ctrl := newUpController(*root, version, *noSelfUpgrade)
		driver := &upRefreshDriver{ctrl: ctrl, argv: os.Args, env: os.Environ(), now: time.Now, logf: logf}
		return startUpWatch(context.Background(), *root, *interval, driver)
	})
}

func runStatus(args []string) error {
	fs := flag.NewFlagSet("amq-bridge status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", os.Getenv("AM_ROOT"), "local AMQ root")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*root) == "" {
		return fmt.Errorf("bridge root is required")
	}
	return printStatus(*root)
}

func runDiscard(args []string) error {
	fs := flag.NewFlagSet("amq-bridge discard", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", os.Getenv("AM_ROOT"), "local AMQ root")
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
	if err := xferv3.Discard(*root, peer, id); err != nil {
		return err
	}
	fmt.Printf("discarded peer=%s id=%s\n", peer.String(), id.String())
	return nil
}

func printStatus(root string) error {
	report, err := xferv3.CollectStatus(root)
	if err != nil {
		return err
	}
	fmt.Printf("owed=%d oldest=%s ledger_bytes=%d uncertain=%d\n", len(report.Owed), report.OldestAge.Round(time.Second), report.LedgerBytes, report.Uncertain)
	for _, item := range report.Owed {
		reason := item.Reason
		if reason == "" {
			reason = "owed"
		}
		fmt.Printf("peer=%s id=%s reason=%s age=%s\n", item.Peer, item.ID, reason, item.Age.Round(time.Second))
	}
	printUpRefresh(root, "amq-bridge")
	if report.Unhealthy {
		return fmt.Errorf("xferv3: status is unhealthy")
	}
	return nil
}

func watchUpLoop(ctx context.Context, root string, interval time.Duration, refresh upRefresher) error {
	for ctx.Err() == nil {
		replace, err := watchUpPass(ctx, root, interval, refresh)
		if err != nil {
			return err
		}
		if !replace {
			return nil
		}
	}
	return nil
}

func watchUpPass(ctx context.Context, root string, interval time.Duration, refresh upRefresher) (bool, error) {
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
	if err := os.MkdirAll(tx, 0o700); err != nil {
		return false, err
	}
	if err := watchTxTree(watcher, tx); err != nil {
		return false, err
	}
	cleanTick := func() {
		if err := settleStatusTick(root, refresh); err != nil {
			fmt.Fprintf(os.Stderr, "amq-bridge: %v\n", err)
		}
	}
	timer := time.NewTimer(jitter(interval))
	defer timer.Stop()
	for {
		select {
		case ev, ok := <-watcher.events:
			if !ok {
				return false, nil
			}
			if ev.Op&(fsnotify.Create|fsnotify.Rename) != 0 {
				info, err := os.Stat(ev.Name)
				if err == nil && info.IsDir() {
					_ = watcher.add(ev.Name)
				}
			}
			cleanTick()
			resetTimer(timer, interval)
		case <-timer.C:
			_ = watchTxTree(watcher, tx)
			cleanTick()
			resetTimer(timer, interval)
		case err := <-watcher.errors:
			if err != nil {
				return false, err
			}
		case <-pass.Done():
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
			stop()
			replace()
			return true, nil
		}
	}
}

func settleStatusTick(root string, refresh upRefresher) error {
	err := printStatus(root)
	if err != nil || refresh == nil {
		return nil
	}
	if err := refresh.settle(); err != nil {
		return fmt.Errorf("self-refresh settle: %w", err)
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
