//go:build darwin || linux

package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// envLaunchStartupHold carries the initial pipe only into the managed
// wrapper. The wrapper closes it after durable marker/signal setup and before
// exec, so the provider never inherits it and no relay is needed.
const envLaunchStartupHold = "AMQ_LAUNCH_STARTUP_HOLD_FD"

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

func flushStartupTerminalInput() error {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return nil
	}
	return flushTerminalInput(fd)
}
