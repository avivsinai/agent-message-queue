package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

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
	reason, fix, keepNotice := imageDriftRemedy(nil, false, selfupgrade.Decision{State: selfupgrade.StateReady})
	if reason != "refresh pending: running binary differs from disk" || fix != "" || !keepNotice {
		t.Fatalf("ready refresh remedy = %q, %q, keep notice %t", reason, fix, keepNotice)
	}
}

func buildVersionedImage(t *testing.T, path, version string) {
	t.Helper()
	dir := filepath.Dir(path)
	source := filepath.Join(dir, "candidate.go")
	if err := os.WriteFile(source, []byte("package main\nvar version string\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := amqTestBuildCommandEnv()
	for _, entry := range env {
		if path, ok := strings.CutPrefix(entry, "PATH="); ok {
			t.Setenv("PATH", path)
		}
	}
	cmd := exec.Command("go", "build", "-o", path, "-ldflags", "-X main.version="+version, source)
	cmd.Dir = dir
	cmd.Env = env
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build versioned candidate: %v: %s", err, output)
	}
}

func TestRunningImageRemedyUsesPublisherRefreshEvidence(t *testing.T) {
	digest, exe := installImageStatusFixture(t, false)
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	buildVersionedImage(t, exe, "1.1.0")
	u := boardServiceUnit(digest)
	storeDir := filepath.Join(filepath.Dir(exe), "extensions", "board")
	publisher := func() servicePublisher {
		return servicePublisher{version: "1.0.0", stateDir: storeDir, capable: true, known: true}
	}
	for _, tc := range []struct {
		name       string
		capable    bool
		disabled   bool
		held       bool
		wantReason string
		wantFix    string
		keepNotice bool
	}{
		{name: "ready", capable: true, wantReason: "refresh pending: running binary differs from disk", keepNotice: true},
		{name: "incapable publisher", wantReason: "restart needed: running binary differs from disk", wantFix: "amq-board service restart"},
		{name: "disabled", capable: true, disabled: true, wantReason: "restart needed: running binary differs from disk", wantFix: "amq-board service restart"},
		{name: "held", capable: true, held: true, wantReason: "restart needed: running binary differs from disk", wantFix: "amq-board service restart"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.held {
				candidate, err := selfupgrade.CaptureImageEvidence(exe, "1.1.0")
				if err != nil {
					t.Fatal(err)
				}
				state := struct {
					Schema   int                   `json:"schema"`
					Attempts []selfupgrade.Attempt `json:"attempts"`
				}{Schema: 1, Attempts: []selfupgrade.Attempt{selfupgrade.NewAttempt(candidate, time.Now())}}
				raw, err := json.Marshal(state)
				if err != nil {
					t.Fatal(err)
				}
				path, _ := selfupgrade.StatePaths(storeDir, "board-watch")
				if err := os.WriteFile(path, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			evidence := publisher()
			evidence.capable = tc.capable
			reason, fix, keepNotice := runningImageRemedy(u, exe, "board-watch", tc.disabled, func() servicePublisher { return evidence })
			if reason != tc.wantReason || fix != tc.wantFix || keepNotice != tc.keepNotice {
				t.Fatalf("remedy = %q, %q, keep notice %t; want %q, %q, %t", reason, fix, keepNotice, tc.wantReason, tc.wantFix, tc.keepNotice)
			}
		})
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
			if err := os.Remove(exe); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(exe, []byte("different image"), 0o700); err != nil {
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
