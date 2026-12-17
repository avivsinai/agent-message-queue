package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/loginservice"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

func linkCurrentProcessImage(t *testing.T, path string) {
	t.Helper()
	current, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.Link(current, path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(filepath.Dir(path), "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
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
	linkCurrentProcessImage(t, exe)
	previousExe, previousRun, previousOutput := serviceExecutable, loginservice.Run, loginservice.RunOutput
	t.Cleanup(func() {
		serviceExecutable, loginservice.Run, loginservice.RunOutput = previousExe, previousRun, previousOutput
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

func TestImageDriftRemedyWaitsForReadyRefresh(t *testing.T) {
	reason, fix := imageDriftRemedy(nil, false, selfupgrade.Decision{State: selfupgrade.StateReady})
	if reason != "refresh pending: running binary differs from disk" || fix != "" {
		t.Fatalf("ready refresh remedy = %q, %q", reason, fix)
	}
}

func TestStaleUnitKeepsInstallRemedyAfterImageDrift(t *testing.T) {
	for _, serve := range []bool{false, true} {
		t.Run(fmt.Sprintf("serve_%t", serve), func(t *testing.T) {
			digest, exe := installImageStatusFixture(t, serve)
			u := boardServiceUnit(digest)
			wantFix := "amq-board service install"
			if serve {
				u = boardServeUnit(digest)
				wantFix += " --serve=true"
			}
			path, err := u.Path()
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
			if serve {
				st, err := inspectBoardServeForStore(versionRunner{exe: exe}, digest)
				if err != nil || st.State != "stale" || st.Fix != wantFix {
					t.Fatalf("stale serve = %+v, %v; want fix %q", st, err, wantFix)
				}
			} else {
				st, err := inspectBoardService(versionRunner{exe: exe})
				if err != nil || st.State != "stale" || st.Fix != wantFix {
					t.Fatalf("stale watch = %+v, %v; want fix %q", st, err, wantFix)
				}
			}
		})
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
		name    string
		serve   bool
		changed bool
		dead    bool
		reason  string
	}{
		{name: "watch binary changed", changed: true, reason: "restart needed: running binary differs from disk"},
		{name: "serve binary changed", serve: true, changed: true, reason: "restart needed: running binary differs from disk"},
		{name: "dead process identity", dead: true, reason: "running binary unverified"},
		{name: "serve identity error", serve: true, dead: true, reason: "running binary unverified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			digest, exe := installImageStatusFixture(t, tc.serve)
			if tc.changed {
				if err := os.Remove(exe); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(exe, []byte("different image"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.dead {
				loginservice.RunOutput = func(string, ...string) (string, error) { return managerOutputForBoardPID(99999999) }
			}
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
