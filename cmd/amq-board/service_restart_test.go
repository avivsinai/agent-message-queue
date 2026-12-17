package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/loginservice"
)

type restartManager struct {
	digest string
	loaded map[string]bool
	pids   map[string]int
	loads  []string
	newPID int
}

func newRestartManager(digest string) *restartManager {
	return &restartManager{
		digest: digest,
		loaded: map[string]bool{"watch": true, "serve": true},
		pids:   map[string]int{"watch": 73, "serve": 74},
		newPID: os.Getpid(),
	}
}

func (m *restartManager) restartTarget(args []string) string {
	watch, serve := boardServiceUnit(m.digest), boardServeUnit(m.digest)
	for _, arg := range args {
		if arg == serve.Name || strings.HasSuffix(arg, "/"+serve.Label) || strings.HasSuffix(arg, "/"+serve.Label+".plist") {
			return "serve"
		}
		if arg == watch.Name || strings.HasSuffix(arg, "/"+watch.Label) || strings.HasSuffix(arg, "/"+watch.Label+".plist") {
			return "watch"
		}
	}
	if strings.Contains(strings.Join(args, " "), "amq-board") {
		return "foreign"
	}
	return "domain"
}

func (m *restartManager) output(name string, args ...string) (string, error) {
	target := m.restartTarget(args)
	if target == "domain" {
		return "", nil
	}
	if target == "foreign" || !m.loaded[target] {
		return "", errors.New("not running")
	}
	if name == "systemctl" && slices.Contains(args, "is-active") {
		return "", nil
	}
	return managerOutputForBoardPID(m.pids[target])
}

func (m *restartManager) start(target string) {
	m.loaded[target] = true
	m.pids[target] = m.newPID
	m.loads = append(m.loads, target)
}

func (m *restartManager) run(name string, args ...string) error {
	target := m.restartTarget(args)
	if name == "launchctl" && len(args) > 0 {
		if args[0] == "print" {
			_, err := loginservice.RunOutput(name, args...)
			return err
		}
		switch args[0] {
		case "bootout":
			m.loaded[target] = false
		case "bootstrap":
			m.start(target)
		case "kickstart":
			return errors.New("kickstart must not replace Load")
		}
	}
	if name == "systemctl" && slices.Contains(args, "restart") {
		m.start(target)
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

func installRestartManager(t *testing.T, digest string) *restartManager {
	t.Helper()
	manager := newRestartManager(digest)
	previousRun, previousOutput := loginservice.Run, loginservice.RunOutput
	t.Cleanup(func() { loginservice.Run, loginservice.RunOutput = previousRun, previousOutput })
	loginservice.Run, loginservice.RunOutput = manager.run, manager.output
	return manager
}

func accelerateRestartClock(t *testing.T) {
	t.Helper()
	previousNow, previousSleep := loginservice.StartNow, loginservice.StartSleep
	t.Cleanup(func() { loginservice.StartNow, loginservice.StartSleep = previousNow, previousSleep })
	now := time.Now()
	loginservice.StartNow = func() time.Time { now = now.Add(6 * time.Second); return now }
	loginservice.StartSleep = func(time.Duration) {}
}

func writeRestartRoute(t *testing.T) {
	t.Helper()
	dir, err := serviceProject()
	if err != nil {
		t.Fatal(err)
	}
	route, err := json.Marshal(boardContext{BaseRoot: dir, Root: dir, RootID: "root", BaseRootID: "root", Session: "sample"})
	if err != nil {
		t.Fatal(err)
	}
	body := "#!/bin/sh\nif [ \"$1\" = env ] && [ \"$2\" = --json ]; then printf '%s\\n' '" + string(route) + "'; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "amq"), []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
}

func writeRestartServeRecord(t *testing.T, digest string) string {
	t.Helper()
	owner, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Skipf("process-start identity is unavailable: %v", err)
	}
	token := strings.Repeat("a", 32)
	record := serveRecord{URL: "http://127.0.0.1:4242", Token: token, PID: owner.PID, ProcessStart: owner.ProcessStart, StoreDigest: digest}
	if err := writeServeFile(record); err != nil {
		t.Fatal(err)
	}
	return token
}

func TestBoardServiceRestartLoadsOwnedUnits(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	digest, _ := installRestartFixture(t)
	writeRestartRoute(t)
	token := writeRestartServeRecord(t, digest)
	manager := installRestartManager(t, digest)
	var code int
	output, _ := captureTestOutput(t, func() { code = runServiceRestart(false) })
	if code != 0 || !strings.Contains(output, "Board URL: http://127.0.0.1:4242/"+token+"/") {
		t.Fatalf("restart code/output = %d, %s", code, output)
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
	digest, _ := installRestartFixture(t)
	writeRestartRoute(t)
	manager := installRestartManager(t, digest)
	manager.newPID = 73
	accelerateRestartClock(t)
	if code := runServiceRestart(false); code != exitActionRequired {
		t.Fatalf("restart with an old PID exited %d, want %d", code, exitActionRequired)
	}
}

func TestBoardServiceRestartRefusesUnresolvedStore(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	digest, _ := installRestartFixture(t)
	manager := installRestartManager(t, digest)
	if code := runServiceRestart(false); code != exitActionRequired {
		t.Fatalf("restart with an unresolved store exited %d, want %d", code, exitActionRequired)
	}
	if len(manager.loads) != 0 {
		t.Fatalf("unresolved-store units loaded: %v", manager.loads)
	}
}

func TestBoardServiceRestartWaitsForServeURL(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	digest, _ := installRestartFixture(t)
	writeRestartRoute(t)
	_ = installRestartManager(t, digest)
	accelerateRestartClock(t)
	var code int
	output, _ := captureTestOutput(t, func() { code = runServiceRestart(false) })
	if code != exitActionRequired {
		t.Fatalf("restart without a URL record exited %d, want %d", code, exitActionRequired)
	}
	if !strings.Contains(output, "Page service") {
		t.Fatalf("failure status is missing: %s", output)
	}
}

func TestBoardServiceRestartRefusesOtherStore(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	digest, exe := installRestartFixture(t)
	writeRestartRoute(t)
	removeUnit := func(u loginservice.Unit) {
		path, err := u.Path()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	removeUnit(boardServiceUnit(digest))
	removeUnit(boardServeUnit(digest))
	writeUnit := func(u loginservice.Unit) {
		raw, err := u.Content()
		if err != nil {
			t.Fatal(err)
		}
		path, err := u.Path()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	otherDigest := storeDigest(filepath.Join(filepath.Dir(exe), "previous", "extensions", "board"))
	otherWatch := boardServiceUnit(otherDigest)
	configureWatch(&otherWatch, filepath.Dir(exe), exe, "sample", "", "floor", "")
	writeUnit(otherWatch)
	otherServe := boardServeUnit(otherDigest)
	configureServe(&otherServe, filepath.Dir(exe), exe, "sample", "")
	writeUnit(otherServe)
	manager := installRestartManager(t, digest)
	if code := runServiceRestart(false); code != exitActionRequired {
		t.Fatalf("other-store restart exited %d, want %d", code, exitActionRequired)
	}
	if len(manager.loads) != 0 {
		t.Fatalf("other-store units loaded: %v", manager.loads)
	}
}
