package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/loginservice"
)

type restartManager struct {
	loaded map[string]bool
	pids   map[string]int
	loads  []string
}

func restartTarget(name string, args []string) string {
	joined := strings.Join(args, " ")
	if strings.Contains(joined, ".serve") {
		return "serve"
	}
	if strings.Contains(joined, ".amq-board.") {
		return "watch"
	}
	return "domain"
}

func (m *restartManager) output(name string, args ...string) (string, error) {
	target := restartTarget(name, args)
	if target == "domain" {
		return "", nil
	}
	if !m.loaded[target] {
		return "", errors.New("not running")
	}
	if name == "systemctl" && slices.Contains(args, "is-active") {
		return "", nil
	}
	return managerOutputForBoardPID(m.pids[target])
}

func (m *restartManager) run(name string, args ...string) error {
	target := restartTarget(name, args)
	if name == "launchctl" && len(args) > 0 {
		if args[0] == "print" {
			_, err := loginservice.RunOutput(name, args...)
			return err
		}
		switch args[0] {
		case "bootout":
			m.loaded[target] = false
		case "bootstrap":
			m.loaded[target] = true
			m.pids[target] += 2
			m.loads = append(m.loads, target)
		case "kickstart":
			return errors.New("kickstart must not replace Load")
		}
	}
	if name == "systemctl" && slices.Contains(args, "restart") {
		m.loaded[target] = true
		m.pids[target] += 2
		m.loads = append(m.loads, target)
	}
	return nil
}

func installRestartFixture(t *testing.T) (string, string) {
	t.Helper()
	digest, exe := installImageStatusFixture(t, false)
	u := boardServeUnit(digest)
	configureServe(&u, filepath.Dir(exe), exe, "sample", filepath.Join(filepath.Dir(exe), "extensions", "board", "serve.log"))
	raw, err := u.Content()
	if err != nil {
		t.Fatal(err)
	}
	path, err := u.Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return digest, exe
}

func TestBoardServiceRestartLoadsOwnedUnits(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	_, _ = installRestartFixture(t)
	manager := &restartManager{loaded: map[string]bool{"watch": true, "serve": true}, pids: map[string]int{"watch": 73, "serve": 74}}
	previousRun, previousOutput, previousProbe := loginservice.Run, loginservice.RunOutput, boardRunningImageMatches
	t.Cleanup(func() {
		loginservice.Run, loginservice.RunOutput, boardRunningImageMatches = previousRun, previousOutput, previousProbe
	})
	loginservice.Run, loginservice.RunOutput = manager.run, manager.output
	boardRunningImageMatches = func(loginservice.Unit, string) (bool, error) { return true, nil }
	if code := runServiceRestart(false); code != 0 {
		t.Fatalf("restart exited %d", code)
	}
	if !slices.Equal(manager.loads, []string{"watch", "serve"}) {
		t.Fatalf("Load calls = %v, want only owned watch and serve", manager.loads)
	}
	if manager.pids["watch"] == 73 || manager.pids["serve"] == 74 {
		t.Fatalf("restart retained old PIDs: %v", manager.pids)
	}
}

func TestBoardServiceRestartRequiresNewVerifiedPID(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	_, _ = installRestartFixture(t)
	manager := &restartManager{loaded: map[string]bool{"watch": true, "serve": true}, pids: map[string]int{"watch": 73, "serve": 74}}
	previousRun, previousOutput, previousNow, previousSleep := loginservice.Run, loginservice.RunOutput, loginservice.StartNow, loginservice.StartSleep
	t.Cleanup(func() {
		loginservice.Run, loginservice.RunOutput, loginservice.StartNow, loginservice.StartSleep = previousRun, previousOutput, previousNow, previousSleep
	})
	run := func(name string, args ...string) error {
		target := restartTarget(name, args)
		if name == "launchctl" && len(args) > 0 && args[0] == "print" {
			_, err := loginservice.RunOutput(name, args...)
			return err
		}
		if name == "launchctl" && len(args) > 0 && args[0] == "bootout" {
			manager.loaded[target] = false
		}
		if name == "launchctl" && len(args) > 0 && args[0] == "bootstrap" {
			manager.loaded[target] = true
			manager.loads = append(manager.loads, target)
		}
		if name == "systemctl" && slices.Contains(args, "restart") {
			manager.loads = append(manager.loads, target)
		}
		return nil
	}
	loginservice.Run, loginservice.RunOutput = run, manager.output
	now := time.Now()
	loginservice.StartNow = func() time.Time { now = now.Add(6 * time.Second); return now }
	loginservice.StartSleep = func(time.Duration) {}
	if code := runServiceRestart(false); code != exitActionRequired {
		t.Fatalf("restart with an old PID exited %d, want %d", code, exitActionRequired)
	}
}

func TestBoardServiceRestartReportsMissingGUISession(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd GUI-session failure")
	}
	_, _ = installRestartFixture(t)
	manager := &restartManager{loaded: map[string]bool{"watch": true, "serve": true}, pids: map[string]int{"watch": 73, "serve": 74}}
	previousRun, previousOutput := loginservice.Run, loginservice.RunOutput
	t.Cleanup(func() { loginservice.Run, loginservice.RunOutput = previousRun, previousOutput })
	loginservice.Run = manager.run
	loginservice.RunOutput = func(name string, args ...string) (string, error) {
		if restartTarget(name, args) == "domain" {
			return "", fmt.Errorf("no GUI session")
		}
		return manager.output(name, args...)
	}
	if code := runServiceRestart(false); code != exitActionRequired {
		t.Fatalf("restart without a GUI session exited %d, want %d", code, exitActionRequired)
	}
}
