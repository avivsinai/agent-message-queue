//go:build darwin || linux

package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/terminalrelay"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// envLaunchStartupHold carries the wake hold's write end through the managed
// wrapper. The provider never receives it: the relay keeps it in the AMQ
// process and the descriptor is close-on-exec everywhere else.
const (
	envLaunchStartupHold       = "AMQ_LAUNCH_STARTUP_HOLD_FD"
	envLaunchStartupMarkerOnly = "AMQ_LAUNCH_STARTUP_MARKER_ONLY"
)

func carryLaunchStartupHold(env []string, hold *os.File) ([]string, error) {
	if hold == nil {
		return env, nil
	}
	fd := hold.Fd()
	flags, err := unix.FcntlInt(fd, unix.F_GETFD, 0)
	if err != nil {
		return nil, err
	}
	if _, err := unix.FcntlInt(fd, unix.F_SETFD, flags&^unix.FD_CLOEXEC); err != nil {
		return nil, err
	}
	return setEnvVar(unsetEnvVar(env, envLaunchStartupHold), envLaunchStartupHold, strconv.Itoa(int(fd))), nil
}

func adoptLaunchStartupHold() (*os.File, error) {
	raw, present := os.LookupEnv(envLaunchStartupHold)
	if !present {
		return nil, nil
	}
	if err := os.Unsetenv(envLaunchStartupHold); err != nil {
		return nil, err
	}
	fd, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || fd < 3 {
		return nil, fmt.Errorf("%s is invalid", envLaunchStartupHold)
	}
	unix.CloseOnExec(fd)
	hold := os.NewFile(uintptr(fd), "amq-launch-startup-hold")
	if hold == nil {
		return nil, fmt.Errorf("%s is unavailable", envLaunchStartupHold)
	}
	return hold, nil
}

func currentStartupDialogMarker(root, handle string) (wakeDialogMarker, bool, error) {
	agentDir, err := openExistingWakeAgentDir(root, handle)
	if err != nil {
		return wakeDialogMarker{}, false, err
	}
	defer func() { _ = agentDir.Close() }()
	entries, err := readWakeDialogEntriesInDir(agentDir)
	if err != nil {
		return wakeDialogMarker{}, false, err
	}
	for _, entry := range entries {
		if entry.readErr != nil {
			return wakeDialogMarker{}, false, entry.readErr
		}
		var marker wakeDialogMarker
		if json.Unmarshal(entry.raw, &marker) == nil && marker.Schema == 1 && marker.Event == wakeDialogStartupEvent {
			return marker, true, nil
		}
	}
	return wakeDialogMarker{}, false, nil
}

type startupHoldWatcher struct {
	hold     *os.File
	done     chan struct{}
	stopped  chan struct{}
	stopOnce sync.Once
}

// watchStartupHold releases the wake pipe only after this launch's Startup
// marker is gone. Another Startup launch keeps it held. An unreadable or
// malformed replacement also keeps it held. Ordinary first-turn markers can
// remain for the wake's normal dialog reader after the pipe closes.
func watchStartupHold(root, handle string, marker wakeDialogMarker, hold *os.File) (*startupHoldWatcher, error) {
	agentDir, err := openExistingWakeAgentDir(root, handle)
	if err != nil {
		return nil, err
	}
	watcher := &startupHoldWatcher{hold: hold, done: make(chan struct{}), stopped: make(chan struct{})}
	go func() {
		defer close(watcher.stopped)
		defer func() { _ = agentDir.Close() }()
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			entries, readErr := readWakeDialogEntriesInDir(agentDir)
			if readErr == nil && startupMarkerRemoved(marker, entries) {
				_ = hold.Close()
				return
			}
			select {
			case <-watcher.done:
				return
			case <-ticker.C:
			}
		}
	}()
	return watcher, nil
}

func startupMarkerRemoved(marker wakeDialogMarker, entries []wakeDialogEntry) bool {
	for _, entry := range entries {
		if entry.readErr != nil {
			return false
		}
		var current wakeDialogMarker
		if json.Unmarshal(entry.raw, &current) != nil || current.Schema != 1 {
			return false
		}
		if current.Event == wakeDialogStartupEvent {
			return false
		}
	}
	return marker.Event == wakeDialogStartupEvent
}

func (watcher *startupHoldWatcher) Close() {
	if watcher == nil {
		return
	}
	watcher.stopOnce.Do(func() { close(watcher.done) })
	<-watcher.stopped
	_ = watcher.hold.Close()
}

func flushStartupTerminalInput() error {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return nil
	}
	return flushTerminalInput(fd)
}

// runStartupProviderRelay keeps the coop PID and terminal while the provider
// runs one process below AMQ. The write end closes on exact Startup evidence
// or operator close, and always closes when the provider target exits.
func runStartupProviderRelay(root, handle string, marker wakeDialogMarker, hold *os.File, binaryPath string, argv, env, signalPaths []string) error {
	var watcher *startupHoldWatcher
	var sink *agyDialogSink
	var sinkMu sync.Mutex
	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			if sink != nil {
				_ = sink.Close()
			}
			watcher.Close()
			removeStartupSignalFiles(signalPaths)
		})
	}
	defer cleanup()
	var err error
	if hold != nil && marker.Event == wakeDialogStartupEvent {
		watcher, err = watchStartupHold(root, handle, marker, hold)
		if err != nil {
			_ = hold.Close()
			return fmt.Errorf("watch startup hold: %w", err)
		}
		defer watcher.Close()
	} else if hold != nil {
		_ = hold.Close()
	}
	output := io.Writer(os.Stdout)
	if launch.ProviderForExecutable(binaryPath) == launch.AgyProvider {
		env = setEnvVar(env, agyStatusEnv, "on")
		log, _ := openCoopWakeOutput(root, handle)
		var sinkErr error
		sink, sinkErr = newAgyDialogSink(root, handle, log)
		if sinkErr != nil {
			_ = writeStderr("warning: cannot watch agy's prompts (%v); Startup remains held for operator close\n", sinkErr)
			sink = nil
		}
		parser := &osc7501Parser{onState: func(state, kind string) {
			sinkMu.Lock()
			defer sinkMu.Unlock()
			sink.onState(state, kind)
		}}
		if sink != nil {
			output = agyRelayWriter{parser: parser}
		}
		env = agyRelayEnv(env)
	}
	if err := flushStartupTerminalInput(); err != nil {
		_ = writeStderr("warning: cannot flush pending startup input (%v); starting provider\n", err)
	}
	code, targetStarted, err := terminalrelay.RunWithTargetStart(binaryPath, argv, env, output)
	sinkMu.Lock()
	cleanup()
	sinkMu.Unlock()
	if err != nil {
		if targetStarted {
			// The provider owns its exit after a successful start. Reverting the
			// launch here would erase the ready conversation during team close.
			os.Exit(code)
		}
		return err
	}
	os.Exit(code)
	return nil
}
