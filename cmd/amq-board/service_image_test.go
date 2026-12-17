package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/loginservice"
)

func stubServiceImageMatch(t *testing.T) {
	t.Helper()
	previous := boardRunningImageMatches
	t.Cleanup(func() { boardRunningImageMatches = previous })
	boardRunningImageMatches = func(loginservice.Unit, string) (bool, error) { return true, nil }
}

func installImageStatusFixture(t *testing.T, serve bool) (string, string) {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	dir := evalSymlinksFatal(t, t.TempDir())
	t.Chdir(dir)
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("TMPDIR", filepath.Join(dir, "tmp"))
	t.Setenv("PATH", dir)
	exe := filepath.Join(dir, "amq-board")
	if err := os.WriteFile(exe, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	previousExe, previousProbe, previousRun, previousOutput := serviceExecutable, boardRunningImageMatches, loginservice.Run, loginservice.RunOutput
	t.Cleanup(func() {
		serviceExecutable, boardRunningImageMatches, loginservice.Run, loginservice.RunOutput = previousExe, previousProbe, previousRun, previousOutput
	})
	serviceExecutable = func() (string, error) { return exe, nil }
	loginservice.RunOutput = func(string, ...string) (string, error) { return managerOutputForBoardPID(os.Getpid()) }
	loginservice.Run = func(name string, args ...string) error {
		_, err := loginservice.RunOutput(name, args...)
		return err
	}
	store := filepath.Join(dir, "extensions", "board")
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	digest := storeDigest(store)
	var u loginservice.Unit
	if serve {
		u = boardServeUnit(digest)
		configureServe(&u, dir, exe, "sample", filepath.Join(store, "serve.log"))
	} else {
		u = boardServiceUnit(digest)
		configureWatch(&u, dir, exe, "sample", "", "floor", filepath.Join(store, "watch.log"))
	}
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
	return digest, exe
}

func managerOutputForBoardPID(pid int) (string, error) {
	if runtime.GOOS == "darwin" {
		return "\tstate = running\n\tpid = " + strconv.Itoa(pid) + "\n", nil
	}
	return strconv.Itoa(pid) + "\n", nil
}

func TestStoppedServiceDoesNotProbeImage(t *testing.T) {
	_, exe := installImageStatusFixture(t, false)
	loginservice.RunOutput = func(string, ...string) (string, error) { return "", errors.New("inactive") }
	calls := 0
	boardRunningImageMatches = func(loginservice.Unit, string) (bool, error) { calls++; return true, nil }
	st, err := inspectBoardService(versionRunner{exe: exe})
	if err != nil || st.Running || calls != 0 {
		t.Fatalf("stopped status = %+v, probe calls %d, error %v", st, calls, err)
	}
}

func TestReviewRouteUsesImageRestartRemedy(t *testing.T) {
	dir := evalSymlinksFatal(t, t.TempDir())
	t.Chdir(dir)
	t.Setenv("HOME", dir)
	config := `{"forges":{"github":{"repos":["example/repo"],"review_routes":{"example/repo":"review/reviewer"}}}}`
	if err := os.MkdirAll(filepath.Join(dir, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".amq", "board.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	digest := storeDigest(filepath.Join(dir, "extensions", "board"))
	st := serviceState{State: "stale", Reason: "restart needed: running binary differs from disk", Fix: "amq-board service restart",
		Dir: dir, StoreDigest: digest, requestedStoreDigest: digest, Running: true}
	routes := inspectReviewRoutes(dir, st, "sample", true)
	if len(routes) != 1 || routes[0].Fix != "amq-board service restart" || routes[0].Detail != st.Reason {
		t.Fatalf("drift route = %+v", routes)
	}
}

func TestServiceStatusChecksRunningImage(t *testing.T) {
	for _, tc := range []struct {
		name       string
		serve      bool
		probeError error
		matched    bool
		reason     string
	}{
		{name: "watch binary changed", matched: false, reason: "restart needed: running binary differs from disk"},
		{name: "serve binary changed", serve: true, matched: false, reason: "restart needed: running binary differs from disk"},
		{name: "dead process identity", probeError: errors.New("process does not exist"), reason: "running binary unverified"},
		{name: "serve identity error", serve: true, probeError: errors.New("process does not exist"), reason: "running binary unverified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			digest, exe := installImageStatusFixture(t, tc.serve)
			boardRunningImageMatches = func(loginservice.Unit, string) (bool, error) { return tc.matched, tc.probeError }
			if tc.serve {
				st, err := inspectBoardServeForStore(versionRunner{exe: exe}, digest)
				if err != nil || st.State != "stale" || st.Reason != tc.reason || st.Fix != "amq-board service restart" {
					t.Fatalf("serve status = %+v, %v", st, err)
				}
			} else {
				st, err := inspectBoardService(versionRunner{exe: exe})
				if err != nil || st.State != "stale" || st.Reason != tc.reason || st.Fix != "amq-board service restart" {
					t.Fatalf("watch status = %+v, %v", st, err)
				}
			}
		})
	}
}
