package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const openUsage = `Usage: amq-board open [--session <name>]

On macOS, reuse a live board or install and start its login service.
Open the page in Google Chrome, falling back to the default browser.
Without a desktop session, print the tokenless address and open no browser.
Set {"open":{"enabled":false}} in ~/.amq/board.json to switch this off.
The board keeps running after the coordinator ends.
Stop the board and its watcher with: amq-board service uninstall
The token URL is never printed or placed in process arguments.
`

type boardServiceInstaller func(string, []string, string, *bool, bool, string, serveNetwork) int

type boardOpenHooks struct {
	installer    boardServiceInstaller
	browser      boardScriptRunner
	desktop      func() bool
	loginSession func() bool
	lockTimeout  time.Duration
}

var (
	errBoardOpenStarting           = errors.New("another amq-board open is still starting the board")
	errBoardServeStartsAtNextLogin = errors.New("board service starts at the next login")
)

func runOpen(args []string) int { return runOpenWith(runtime.GOOS, args, runServiceInstall) }

func runOpenWith(goos string, args []string, installer boardServiceInstaller) int {
	return runOpenWithTimeouts(goos, args, installer, time.Minute)
}

func runOpenWithTimeouts(goos string, args []string, installer boardServiceInstaller, lockTimeout time.Duration) int {
	return runOpenWithHooks(goos, args, boardOpenHooks{
		installer: installer, browser: runBoardScript, desktop: currentBoardDesktopAvailable,
		loginSession: currentBoardLoginSessionAvailable, lockTimeout: lockTimeout,
	})
}

func runOpenWithHooks(goos string, args []string, hooks boardOpenHooks) int {
	flags := flag.NewFlagSet("amq-board open", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	session := sessionFlag(flags, "resolve the board in this AMQ session")
	flags.Usage = func() { _, _ = fmt.Fprint(os.Stderr, openUsage) }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if flags.NArg() != 0 {
		_, _ = fmt.Fprintln(os.Stderr, "amq-board open: unexpected arguments:", strings.Join(flags.Args(), " "))
		return exitUsage
	}
	if goos != "darwin" {
		_, _ = fmt.Fprintln(os.Stderr, "amq-board: open is supported only on macOS")
		return exitUsage
	}
	dir, err := os.Getwd()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	cfg, warnings := loadConfig(dir)
	for _, warning := range warnings {
		_, _ = fmt.Fprintln(os.Stderr, "amq-board: config:", warning)
	}
	printDeprecations(cfg)
	if !cfg.Board.Open.Enabled {
		_, _ = fmt.Fprintln(os.Stdout, "Board auto-start is disabled.")
		return 0
	}
	resolveCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	store, _, err := resolveBoardSession(resolveCtx, newEnv(dir, execRunner{}), *session)
	cancel()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitcode.GetExitCode(err)
	}
	install := func() error {
		state, err := inspectBoardService(execRunner{})
		if err != nil {
			return err
		}
		serviceSession, recipients, observer := boardServiceInstallSettings(*session, state)
		withServe := true
		if code := hooks.installer(serviceSession, recipients, observer, &withServe, false, "", serveNetwork{}); code != 0 {
			return fmt.Errorf("install board service: exit %d", code)
		}
		if !hooks.loginSession() {
			return errBoardServeStartsAtNextLogin
		}
		return nil
	}
	open := func(target string) error {
		if !hooks.desktop() {
			parsed, err := url.Parse(target)
			if err != nil || parsed.Scheme == "" || parsed.Host == "" {
				return errors.New("board address is invalid")
			}
			_, _ = fmt.Fprintf(os.Stdout, "Board address: %s://%s\n", parsed.Scheme, parsed.Host)
			return nil
		}
		return openBoardURL(context.Background(), target, hooks.browser)
	}
	lockCtx, cancel := context.WithTimeout(context.Background(), hooks.lockTimeout)
	defer cancel()
	if err := openBoardForStore(lockCtx, store.Dir, install, open); err != nil {
		if errors.Is(err, errBoardServeStartsAtNextLogin) {
			return 0
		}
		_, _ = fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitActionRequired
	}
	return 0
}

func currentBoardDesktopAvailable() bool {
	currentUID := ""
	if current, err := user.Current(); err == nil {
		currentUID = current.Uid
	}
	consoleUID := ""
	out, statErr := exec.Command("/usr/bin/stat", "-f", "%u", "/dev/console").Output()
	if statErr == nil {
		consoleUID = strings.TrimSpace(string(out))
	}
	return boardDesktopAvailable(os.Getenv, currentUID, consoleUID, statErr != nil)
}

func currentBoardLoginSessionAvailable() bool {
	currentUID := ""
	if current, err := user.Current(); err == nil {
		currentUID = current.Uid
	}
	consoleUID := ""
	out, statErr := exec.Command("/usr/bin/stat", "-f", "%u", "/dev/console").Output()
	if statErr == nil {
		consoleUID = strings.TrimSpace(string(out))
	}
	return boardLoginSessionAvailable(currentUID, consoleUID, statErr != nil)
}

func boardLoginSessionAvailable(currentUID, consoleUID string, consoleReadFailed bool) bool {
	return !consoleReadFailed && currentUID != "" && currentUID == consoleUID
}

func boardDesktopAvailable(getenv func(string) string, currentUID, consoleUID string, consoleReadFailed bool) bool {
	return getenv("SSH_CONNECTION") == "" && getenv("SSH_TTY") == "" && getenv("CI") == "" &&
		boardLoginSessionAvailable(currentUID, consoleUID, consoleReadFailed)
}

func boardServiceInstallSettings(requested string, state serviceState) (string, []string, string) {
	if state.otherStore {
		return requested, nil, ""
	}
	session := state.Session
	if session == "" {
		session = requested
	}
	var recipients []string
	if state.Notify != "" {
		recipients = strings.Split(state.Notify, ",")
	}
	return session, recipients, state.As
}

func openBoardForStore(ctx context.Context, storeDir string, install func() error, open func(string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	target, err := boardURLForStore(storeDir)
	if err == nil && target == "" {
		digest := storeDigest(storeDir)
		err = withBoardOpenLock(ctx, digest, func() error {
			target, err = boardURLForStore(storeDir)
			if err != nil || target != "" {
				return err
			}
			state, inspectErr := inspectBoardServeForStore(execRunner{}, digest)
			serveStarting := inspectErr == nil && state.State == "current" && state.Running
			if !serveStarting {
				if err := install(); err != nil {
					return err
				}
			}
			waitCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			target, err = waitForBoardURL(waitCtx, digest)
			return err
		})
	}
	if err != nil {
		return err
	}
	return open(target)
}

func withBoardOpenLock(ctx context.Context, digest string, fn func() error) error {
	home, err := amqhome.EnsureDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(home, "board")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if !lock.AdvisoryLockAvailable() {
		return fn()
	}
	path := filepath.Join(dir, "open-"+digest+".lock")
	err = lock.WithExclusiveFileLockUntil(path, func() bool { return ctx.Err() != nil }, fn)
	if errors.Is(err, lock.ErrStopped) {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errBoardOpenStarting
		}
		return context.Cause(ctx)
	}
	return err
}

func boardURLForStore(storeDir string) (string, error) {
	digest := storeDigest(storeDir)
	state, inspectErr := inspectBoardServeForStore(execRunner{}, digest)
	if inspectErr == nil && state.URL != "" {
		return state.URL, nil
	}
	target, err := sealedBoardURLForStore(digest)
	if target != "" || err != nil {
		return target, err
	}
	return "", inspectErr
}

func sealedBoardURLForStore(digest string) (string, error) {
	records, err := liveServes()
	for _, record := range records {
		if record.StoreDigest == digest {
			if target := boardServeStatusURL(record); target != "" {
				return target, nil
			}
		}
	}
	return "", err
}

func waitForBoardURL(ctx context.Context, digest string) (string, error) {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		target, err := sealedBoardURLForStore(digest)
		if err != nil || target != "" {
			return target, err
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("wait for board server: %w", context.Cause(ctx))
		case <-ticker.C:
		}
	}
}
