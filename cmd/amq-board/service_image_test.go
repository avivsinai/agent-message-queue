package main

import (
	"bufio"
	"context"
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
	// A hard link gives the test binary's vnode a second name, and macOS's
	// per-vnode name cache can then report either name to proc_pidpath or a
	// mapped-region scan; the two path-keyed corroboration scans in
	// InspectDarwinMappedImage can disagree while the vnode never changes and
	// the probe fails with "running binary unknown" (full-package run of
	// TestBoardServiceStatus, 2026-12-18). Production installs put a symlink
	// on PATH, so mirror that instead: one real file, one name.
	if err := os.Symlink(current, path); err != nil {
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

func buildVersionedImage(t *testing.T, path, version string) {
	t.Helper()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "candidate.go")
	program := `package main
import ("fmt"; "os"; "time")
var version string
func main() {
	if len(os.Args) > 1 && os.Args[1] == "--version" { fmt.Println(version); return }
	fmt.Println("ready")
	time.Sleep(time.Minute)
}`
	if err := os.WriteFile(source, []byte(program), 0o600); err != nil {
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

func startVersionedImage(t *testing.T, path, version string) int {
	t.Helper()
	buildVersionedImage(t, path, version)
	cmd := exec.Command(path)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	// Review finding: a child that stalls before main must fail with a clear readiness error.
	readiness := stdout.(*os.File)
	if err := readiness.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatalf("set versioned candidate readiness deadline: %v", err)
	}
	ready, err := bufio.NewReader(readiness).ReadString('\n')
	if errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("versioned candidate did not print ready within 30s: %v", err)
	}
	if err != nil {
		t.Fatalf("read versioned candidate readiness: %v", err)
	}
	if ready != "ready\n" {
		t.Fatalf("versioned candidate readiness = %q", ready)
	}
	return cmd.Process.Pid
}

// Regression: PR #2695 review (comment 7822772216), a new watch publication must not make an older serve process look current.
func TestServeRefreshUsesProcessVersionNotPublication(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	oldVersion := version
	version = "1.1.0"
	t.Cleanup(func() { version = oldVersion })
	run, _ := watchFixture(t)
	published, err := run.pass(context.Background())
	if err != nil || published.Input.Version != "1.1.0" {
		t.Fatalf("publication = %+v, %v", published.Input, err)
	}
	project := evalSymlinksFatal(t, t.TempDir())
	t.Chdir(project)
	t.Setenv("HOME", project)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("TMPDIR", filepath.Join(project, "tmp"))
	t.Setenv("PATH", project)
	route, err := json.Marshal(boardContext{Root: run.store.BaseRoot, RootID: run.store.BaseRootID, BaseRoot: run.store.BaseRoot, BaseRootID: run.store.BaseRootID, Session: "sample", Project: project, Me: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	amq := "#!/bin/sh\nif [ \"$1\" = env ] && [ \"$2\" = --json ]; then printf '%s\\n' '" + string(route) + "'; fi\n"
	if err := os.WriteFile(filepath.Join(project, "amq"), []byte(amq), 0o700); err != nil {
		t.Fatal(err)
	}
	newExe := filepath.Join(project, "amq-board")
	buildVersionedImage(t, newExe, "1.1.0")
	oldExe := filepath.Join(project, "old", "amq-board")
	pid := startVersionedImage(t, oldExe, "1.0.0")
	previousExe, previousRun, previousOutput := serviceExecutable, loginservice.Run, loginservice.RunOutput
	t.Cleanup(func() {
		serviceExecutable, loginservice.Run, loginservice.RunOutput = previousExe, previousRun, previousOutput
	})
	serviceExecutable = func() (string, error) { return newExe, nil }
	loginservice.RunOutput = func(string, ...string) (string, error) { return managerOutputForBoardPID(pid) }
	loginservice.Run = func(name string, args ...string) error {
		_, err := loginservice.RunOutput(name, args...)
		return err
	}
	digest := storeDigest(run.store.Dir)
	u := boardServeUnit(digest)
	configureServe(&u, project, newExe, "sample", filepath.Join(run.store.Dir, "serve.log"))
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
	st, err := inspectBoardServeForStore(versionRunner{exe: newExe}, digest)
	if err != nil || st.State != "stale" || st.Reason != "refresh pending: running binary differs from disk" || st.Fix != "" {
		t.Fatalf("serve status = %+v, %v", st, err)
	}
}

// Regression: PR #2695 review (comment 7817046022), refresh remedies must use the running process release and its own held record.
func TestRunningImageRemedyUsesProcessRefreshEvidence(t *testing.T) {
	digest, exe := installImageStatusFixture(t, false)
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	buildVersionedImage(t, exe, "1.1.0")
	runningExe := filepath.Join(filepath.Dir(exe), "running", "amq-board")
	pid := startVersionedImage(t, runningExe, "1.0.0")
	loginservice.RunOutput = func(string, ...string) (string, error) { return managerOutputForBoardPID(pid) }
	u := boardServiceUnit(digest)
	storeDir := filepath.Join(filepath.Dir(exe), "extensions", "board")
	publisher := func() servicePublisher {
		return servicePublisher{version: "9.9.9", stateDir: storeDir, capable: false, known: true}
	}
	for _, tc := range []struct {
		name       string
		disabled   bool
		held       bool
		wantReason string
		wantFix    string
		keepNotice bool
	}{
		{name: "ready", wantReason: "refresh pending: running binary differs from disk", keepNotice: true},
		{name: "disabled", disabled: true, wantReason: "restart needed: running binary differs from disk", wantFix: "amq-board service restart"},
		{name: "held", held: true, wantReason: "restart needed: running binary differs from disk", wantFix: "amq-board service restart"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.held {
				candidate, err := selfupgrade.CaptureImageEvidence(exe, "1.1.0")
				if err != nil {
					t.Fatal(err)
				}
				state := map[string]any{"schema": 1, "attempts": []selfupgrade.Attempt{selfupgrade.NewAttempt(candidate, time.Now())}}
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
			reason, fix, keepNotice := runningImageRemedy(u, exe, "board-watch", tc.disabled, func() servicePublisher { return evidence })
			if reason != tc.wantReason || fix != tc.wantFix || keepNotice != tc.keepNotice {
				t.Fatalf("remedy = %q, %q, keep notice %t; want %q, %q, %t", reason, fix, keepNotice, tc.wantReason, tc.wantFix, tc.keepNotice)
			}
		})
	}
	// Review finding: probe diagnostics must not reveal filesystem paths.
	t.Run("probe error log omits path", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "private", "amq-board")
		stderr := captureTestStderr(t, func() {
			reason, _, _ := runningImageRemedy(u, missing, "board-watch", false, func() servicePublisher {
				t.Fatal("publisher evidence read after a failed image probe")
				return servicePublisher{}
			})
			if reason != "running binary unknown" {
				t.Fatalf("failed-probe remedy = %q", reason)
			}
		})
		if !strings.HasPrefix(stderr, "amq-board: running image probe for board-watch:") || !strings.Contains(stderr, "lstat:") {
			t.Fatalf("probe diagnostic = %q", stderr)
		}
		if strings.Contains(stderr, missing) {
			t.Fatalf("probe diagnostic contains path %q: %q", missing, stderr)
		}
	})
}

// Regression: PR #2695 review (comment 7817046022), stale unit content must keep its install remedy when the process image also differs.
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

// Regression: PR #2695 review (comment 7817046022), drift must keep the restart remedy consistent between status and review routes.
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

// Regression: PR #2695 review (comment 7822772216), process-image drift must be detected and unreadable identity must fail closed.
func TestServiceStatusChecksRunningImage(t *testing.T) {
	for _, tc := range []struct {
		name        string
		serve       bool
		changed     bool
		dead        bool
		unversioned bool
		reason      string
	}{
		{name: "watch binary changed", changed: true, reason: "restart needed: running binary differs from disk"},
		{name: "serve binary changed", serve: true, changed: true, reason: "restart needed: running binary differs from disk"},
		{name: "dead process identity", dead: true, reason: "running binary unknown"},
		{name: "serve identity error", serve: true, dead: true, reason: "running binary unknown"},
		{name: "image without embedded version", unversioned: true, reason: "running binary unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			digest, exe := installImageStatusFixture(t, tc.serve)
			if tc.changed {
				t.Setenv(selfupgrade.EnvNoSelfUpgrade, "1")
				if err := os.Remove(exe); err != nil {
					t.Fatal(err)
				}
				buildVersionedImage(t, exe, "1.1.0")
				runningExe := filepath.Join(filepath.Dir(exe), "running", "amq-board")
				pid := startVersionedImage(t, runningExe, "1.0.0")
				loginservice.RunOutput = func(string, ...string) (string, error) { return managerOutputForBoardPID(pid) }
			}
			if tc.dead {
				loginservice.RunOutput = func(string, ...string) (string, error) { return managerOutputForBoardPID(99999999) }
			}
			if tc.unversioned {
				if err := os.Remove(exe); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(exe, []byte("not a Go image"), 0o700); err != nil {
					t.Fatal(err)
				}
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
