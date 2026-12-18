package main

import (
	"fmt"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/loginservice"
)

const boardRestartWait = 5 * time.Second

func runServiceRestart(asJSON bool) int {
	watch, err := inspectBoardService(execRunner{})
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitActionRequired
	}
	if watch.requestedStoreDigest == "" {
		fmt.Fprintln(os.Stderr, "amq-board: restart refused: the project store is unresolved")
		return exitActionRequired
	}
	serve, err := inspectBoardServeForStore(execRunner{}, watch.requestedStoreDigest)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitActionRequired
	}
	if watch.State == "missing" && serve.State == "missing" {
		fmt.Fprintln(os.Stderr, "amq-board: no login service for this project; run amq-board service install")
		return exitActionRequired
	}
	if watch.otherStore || serve.otherStore || watch.State != "missing" && serve.State != "missing" && watch.StoreDigest != serve.StoreDigest {
		fmt.Fprintln(os.Stderr, "amq-board: restart refused: the installed units do not belong to one project store")
		return exitActionRequired
	}
	if watch.State != "missing" && watch.Exe == "" {
		fmt.Fprintln(os.Stderr, "amq-board: restart refused: the watch unit has no executable")
		return exitActionRequired
	}
	if serve.State != "missing" && serve.Exe == "" {
		fmt.Fprintln(os.Stderr, "amq-board: restart refused: the page unit has no executable")
		return exitActionRequired
	}
	if watch.State != "missing" {
		if err := restartBoardUnit(boardServiceUnit(watch.StoreDigest), watch.Path, watch.Exe, watch.Running, nil); err != nil {
			fmt.Fprintln(os.Stderr, "amq-board: watch restart failed:", err)
			_ = runServiceStatus(asJSON)
			return exitActionRequired
		}
	}
	if serve.State != "missing" {
		unit := boardServeUnit(serve.StoreDigest)
		ready := func(pid int) bool {
			record, _, found := serveRecordForStore(serve.StoreDigest, pid)
			return found && boardServeProcessMatches(unit, record)
		}
		if err := restartBoardUnit(unit, serve.Path, serve.Exe, serve.Running, ready); err != nil {
			fmt.Fprintln(os.Stderr, "amq-board: page restart failed:", err)
			_ = runServiceStatus(asJSON)
			return exitActionRequired
		}
	}
	return runServiceStatus(asJSON)
}

func restartBoardUnit(u loginservice.Unit, path, exe string, wasRunning bool, ready func(pid int) bool) error {
	oldPID := 0
	if wasRunning {
		oldPID, _ = u.ProcessID()
	}
	started, err := u.Load(path)
	if err != nil {
		return err
	}
	if !started {
		return fmt.Errorf("the service manager did not start the unit in this login session")
	}
	deadline := loginservice.StartNow().Add(boardRestartWait)
	for {
		pid, ok := u.ProcessID()
		if ok && pid != oldPID {
			matched, probeErr := u.RunningImageMatches(exe)
			current, currentOK := u.ProcessID()
			if probeErr == nil && matched && currentOK && current == pid && (ready == nil || ready(pid)) {
				return nil
			}
		}
		if !loginservice.StartNow().Before(deadline) {
			return fmt.Errorf("the new process image was not verified within %s", boardRestartWait)
		}
		loginservice.StartSleep(100 * time.Millisecond)
	}
}
