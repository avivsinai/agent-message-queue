package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/loginservice"
)

func TestOpenBoardWarmStartsOnlyOpenThePage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	storeDir := filepath.Join(t.TempDir(), "store")
	record := writeOpenTestRecord(t, storeDir)
	wantURL := boardServeStatusURL(record)
	installs, serveStarts, opens := 0, 0, 0
	for range 3 {
		err := openBoardForStore(t.Context(), storeDir, func() error {
			installs++
			serveStarts++
			return nil
		}, func(target string) error {
			opens++
			if target != wantURL {
				t.Errorf("open target = %q, want %q", target, wantURL)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if installs != 0 || serveStarts != 0 || opens != 3 {
		t.Fatalf("three warm starts: installs = %d, serve starts = %d, opens = %d, want 0, 0, 3", installs, serveStarts, opens)
	}
}

func TestOpenBoardColdStartInstallsOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	storeDir := filepath.Join(t.TempDir(), "store")
	installs, serveStarts, opens := 0, 0, 0
	open := func(string) error { opens++; return nil }
	record := openTestRecord(t, storeDir, os.Getpid())
	install := func() error {
		installs++
		serveStarts++
		return writeServeFile(record)
	}
	for range 2 {
		if err := openBoardForStore(t.Context(), storeDir, install, open); err != nil {
			t.Fatal(err)
		}
	}
	if installs != 1 || serveStarts != 1 || opens != 2 {
		t.Fatalf("cold then warm start: installs = %d, serve starts = %d, opens = %d, want 1, 1, 2", installs, serveStarts, opens)
	}
}

// Review finding: a current serve can be running before its first record appears.
func TestOpenBoardRunningServeWaitsForRecord(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	storeDir := openRunFixture(t)
	project, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(project, "amq-board")
	linkCurrentProcessImage(t, exe)
	previousExe, previousRun, previousOutput := serviceExecutable, loginservice.Run, loginservice.RunOutput
	t.Cleanup(func() {
		serviceExecutable, loginservice.Run, loginservice.RunOutput = previousExe, previousRun, previousOutput
	})
	serviceExecutable = func() (string, error) { return exe, nil }
	loginservice.RunOutput = func(string, ...string) (string, error) {
		return managerOutputForBoardPID(os.Getpid())
	}
	loginservice.Run = func(name string, args ...string) error {
		_, err := loginservice.RunOutput(name, args...)
		return err
	}
	unit := boardServeUnit(storeDigest(storeDir))
	configureServe(&unit, project, exe, "sample", filepath.Join(storeDir, "serve.log"))
	unit.PathEnv, unit.HasPathEnv = loginservice.PATH(exe), true
	content, err := unit.Content()
	if err != nil {
		t.Fatal(err)
	}
	path, err := unit.Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	record := openTestRecord(t, storeDir, os.Getpid())
	writeDone := make(chan error, 1)
	go func() {
		time.Sleep(time.Second)
		writeDone <- writeServeFile(record)
	}()
	installs := 0
	err = openBoardForStore(t.Context(), storeDir, func() error {
		installs++
		return writeServeFile(record)
	}, func(string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
	if installs != 0 {
		t.Fatalf("running current serve was reinstalled %d times before it wrote its record", installs)
	}
}

func TestOpenBoardOtherStoreRecordDoesNotCountAsReuse(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	storeDir := filepath.Join(t.TempDir(), "store")
	record := writeOpenTestRecord(t, storeDir)
	valid := record
	record.StoreDigest = storeDigest(filepath.Join(t.TempDir(), "other"))
	if err := writeServeFile(record); err != nil {
		t.Fatal(err)
	}
	installs := 0
	err := openBoardForStore(t.Context(), storeDir, func() error {
		installs++
		return writeServeFile(valid)
	}, func(string) error { return nil })
	if err != nil || installs != 1 {
		t.Fatalf("other-store record: installs = %d, err = %v, want 1 and nil", installs, err)
	}
}

func TestOpenBoardRejectsReusedPID(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	storeDir := filepath.Join(t.TempDir(), "store")
	record := writeOpenTestRecord(t, storeDir)
	valid := record
	record.ProcessStart = "a-different-process-start"
	if err := writeServeFile(record); err != nil {
		t.Fatal(err)
	}
	installs := 0
	err := openBoardForStore(t.Context(), storeDir, func() error {
		installs++
		return writeServeFile(valid)
	}, func(string) error { return nil })
	if err != nil || installs != 1 {
		t.Fatalf("reused PID: installs = %d, err = %v, want 1 and nil", installs, err)
	}
}

func TestOpenBoardFindsStoreHiddenByNewerServePointer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	storeDir := filepath.Join(t.TempDir(), "store")
	first := writeOpenTestRecord(t, storeDir)
	other := openTestRecord(t, filepath.Join(t.TempDir(), "other"), os.Getppid())
	other.URL = "http://127.0.0.1:4243"
	other.Token = strings.Repeat("f", 32)
	other.StartedAt = first.StartedAt.Add(time.Minute)
	if err := writeServeFile(other); err != nil {
		t.Fatal(err)
	}
	installs := 0
	wantURL := boardServeStatusURL(first)
	err := openBoardForStore(t.Context(), storeDir, func() error {
		installs++
		return nil
	}, func(target string) error {
		if target != wantURL {
			t.Errorf("open target = %q, want hidden store URL %q", target, wantURL)
		}
		return nil
	})
	if err != nil || installs != 0 {
		t.Fatalf("hidden store: installs = %d, err = %v, want 0 and nil", installs, err)
	}
}

func TestOpenBoardConcurrentColdStartsInstallOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	storeDir := filepath.Join(t.TempDir(), "store")
	record := openTestRecord(t, storeDir, os.Getpid())
	var installs, serveStarts, opens atomic.Int32
	installStarted := make(chan struct{})
	secondStarted := make(chan struct{})
	secondInstall := make(chan struct{})
	releaseInstall := make(chan struct{})
	install := func() error {
		if installs.Add(1) == 1 {
			close(installStarted)
			<-releaseInstall
		} else {
			close(secondInstall)
		}
		serveStarts.Add(1)
		return writeServeFile(record)
	}
	open := func(string) error { opens.Add(1); return nil }
	errs := make(chan error, 2)
	go func() { errs <- openBoardForStore(context.Background(), storeDir, install, open) }()
	<-installStarted
	go func() {
		close(secondStarted)
		errs <- openBoardForStore(context.Background(), storeDir, install, open)
	}()
	<-secondStarted
	select {
	case <-secondInstall:
		t.Error("second start entered install while the first start held the lock")
	case <-time.After(100 * time.Millisecond):
	}
	close(releaseInstall)
	for range 2 {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("concurrent opens did not finish")
		}
	}
	if installs.Load() != 1 || serveStarts.Load() != 1 || opens.Load() != 2 {
		t.Fatalf("concurrent starts: installs = %d, serve starts = %d, opens = %d, want 1, 1, 2", installs.Load(), serveStarts.Load(), opens.Load())
	}
}

func TestOpenBoardWaitStartsAfterInstall(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	storeDir := filepath.Join(t.TempDir(), "store")
	record := openTestRecord(t, storeDir, os.Getpid())
	ctx, cancel := context.WithCancel(context.Background())
	installReturned := make(chan struct{})
	writeDone := make(chan error, 1)
	err := openBoardForStore(ctx, storeDir, func() error {
		cancel()
		go func() {
			<-installReturned
			time.Sleep(50 * time.Millisecond)
			writeDone <- writeServeFile(record)
		}()
		close(installReturned)
		return nil
	}, func(string) error { return nil })
	if err != nil {
		t.Fatalf("fresh post-install wait inherited the expired startup deadline: %v", err)
	}
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
}

func TestOpenBoardHeldLockTimesOut(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	storeDir := filepath.Join(t.TempDir(), "store")
	digest := storeDigest(storeDir)
	dir := filepath.Join(home, ".amq", "board")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	release, ok, err := lock.TryExclusive(filepath.Join(dir, "open-"+digest+".lock"))
	if err != nil || !ok {
		t.Fatalf("hold open lock: ok = %v, err = %v", ok, err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	started := time.Now()
	err = openBoardForStore(ctx, storeDir, func() error {
		t.Error("install ran while another open held the lock")
		return nil
	}, func(string) error { return nil })
	const want = "another amq-board open is still starting the board"
	if err == nil || err.Error() != want || time.Since(started) > time.Second {
		t.Fatalf("held lock: err = %v, elapsed = %v, want %q within the limit", err, time.Since(started), want)
	}
}

func TestOpenBoardURLKeepsTokenOutOfProcessArguments(t *testing.T) {
	target := "http://127.0.0.1:4242/" + openTestToken + "/"
	for _, test := range []struct {
		name         string
		chromeErr    error
		wantCalls    int
		wantFallback bool
	}{
		{name: "Chrome", wantCalls: 1},
		{name: "default browser fallback", chromeErr: errors.New("Chrome unavailable"), wantCalls: 2, wantFallback: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			type call struct {
				args   []string
				script string
			}
			var calls []call
			runner := func(ctx context.Context, argv []string, script string) error {
				if _, ok := ctx.Deadline(); !ok {
					t.Error("browser attempt has no timeout")
				}
				calls = append(calls, call{args: slices.Clone(argv), script: script})
				for _, arg := range argv {
					if strings.Contains(arg, openTestToken) {
						t.Errorf("token reached process argument %q", arg)
					}
				}
				if !strings.Contains(script, target) {
					t.Errorf("script did not receive the URL on stdin: %q", script)
				}
				if len(calls) == 1 {
					return test.chromeErr
				}
				return nil
			}
			if err := openBoardURL(t.Context(), target, runner); err != nil {
				t.Fatal(err)
			}
			if len(calls) != test.wantCalls {
				t.Fatalf("browser calls = %d, want %d", len(calls), test.wantCalls)
			}
			for _, call := range calls {
				if !slices.Equal(call.args, []string{"/usr/bin/osascript", "-"}) {
					t.Errorf("browser argv = %q, want the full osascript path reading stdin", call.args)
				}
			}
			if !strings.Contains(calls[0].script, "Google Chrome") {
				t.Errorf("first script does not name Chrome: %q", calls[0].script)
			}
			if test.wantFallback && strings.Contains(calls[1].script, "Google Chrome") {
				t.Errorf("fallback still names Chrome: %q", calls[1].script)
			}
		})
	}
}

func TestOpenBoardStartupFailureDoesNotLeakToken(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	storeDir := filepath.Join(t.TempDir(), "store")
	record := writeOpenTestRecord(t, storeDir)
	record.StoreDigest = storeDigest(filepath.Join(t.TempDir(), "other"))
	if err := writeServeFile(record); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := waitForBoardURL(ctx, storeDigest(storeDir))
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), openTestToken) {
		t.Fatalf("startup error = %v, want a tokenless cancellation", err)
	}
}

func TestRunOpenStartupFailuresDoNotLeakToken(t *testing.T) {
	for _, tc := range []struct {
		name         string
		warm         bool
		installCode  int
		wantBrowsers int
	}{
		{name: "install", installCode: 1},
		{name: "browser", warm: true, wantBrowsers: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storeDir := openRunFixture(t)
			record := openTestRecord(t, storeDir, os.Getpid())
			if tc.warm {
				if err := writeServeFile(record); err != nil {
					t.Fatal(err)
				}
			}
			browserCalls := 0
			code := 0
			stdout, stderr := captureTestOutput(t, func() {
				code = runOpenWithHooks("darwin", nil, boardOpenHooks{
					installer: func(string, []string, string, *bool, bool, string, serveNetwork) int {
						if tc.installCode != 0 {
							if err := writeServeFile(record); err != nil {
								t.Error(err)
							}
						}
						return tc.installCode
					},
					browser: func(_ context.Context, _ []string, script string) error {
						browserCalls++
						if !strings.Contains(script, openTestToken) {
							t.Error("browser script did not receive the token URL")
						}
						return errors.New("fake browser failed")
					},
					desktop:      func() bool { return true },
					loginSession: func() bool { return true },
					lockTimeout:  time.Minute,
				})
			})
			if code != exitActionRequired || browserCalls != tc.wantBrowsers {
				t.Fatalf("code = %d, browser calls = %d; want %d, %d", code, browserCalls, exitActionRequired, tc.wantBrowsers)
			}
			if strings.Contains(stdout+stderr, openTestToken) {
				t.Fatalf("startup failure leaked the token: stdout = %q, stderr = %q", stdout, stderr)
			}
		})
	}
}

func TestOpenBoardServiceSettingsPreserveExistingWatch(t *testing.T) {
	session, recipients, observer := boardServiceInstallSettings("requested", serviceState{
		Session: "office", Notify: "lead,alt", As: "floor",
	})
	if session != "office" || !slices.Equal(recipients, []string{"lead", "alt"}) || observer != "floor" {
		t.Fatalf("preserved settings = %q, %q, %q", session, recipients, observer)
	}
	session, recipients, observer = boardServiceInstallSettings("requested", serviceState{
		Session: "old", Notify: "old", As: "old", otherStore: true,
	})
	if session != "requested" || recipients != nil || observer != "" {
		t.Fatalf("other-store settings leaked into install = %q, %q, %q", session, recipients, observer)
	}
}

func TestRunOpenKeepsExistingPortProxyAndMetrics(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix login service")
	}
	storeDir := openRunFixture(t)
	project, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(project, "amq-board")
	linkCurrentProcessImage(t, exe)
	previousExe, previousRun, previousOutput := serviceExecutable, loginservice.Run, loginservice.RunOutput
	t.Cleanup(func() {
		serviceExecutable, loginservice.Run, loginservice.RunOutput = previousExe, previousRun, previousOutput
	})
	serviceExecutable = func() (string, error) { return exe, nil }
	loginservice.RunOutput = func(string, ...string) (string, error) {
		return "", errors.New("not running")
	}
	loginservice.Run = func(_ string, args ...string) error {
		if len(args) > 0 && args[0] == "print" {
			return errors.New("not running")
		}
		return nil
	}
	digest := storeDigest(storeDir)
	metricsPath := filepath.Join(project, "board.prom")
	const proxyOrigin = "https://board.example.ts.net"
	watch := boardServiceUnit(digest)
	configureWatch(&watch, project, exe, "sample", "", "", filepath.Join(storeDir, "watch.log"))
	watch.Args = append(watch.Args, "--metrics-out", metricsPath)
	watch.PathEnv, watch.HasPathEnv = loginservice.PATH(exe), true
	serve := boardServeUnit(digest)
	configureServe(&serve, project, exe, "sample", filepath.Join(storeDir, "serve.log"))
	serve.Args = append(serve.Args, "--port", "8765", "--proxy-origin", proxyOrigin)
	serve.PathEnv, serve.HasPathEnv = loginservice.PATH(exe), true
	writeUnit := func(unit loginservice.Unit) string {
		t.Helper()
		content, err := unit.Content()
		if err != nil {
			t.Fatal(err)
		}
		path, err := unit.Path()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	watchPath, servePath := writeUnit(watch), writeUnit(serve)
	record := openTestRecord(t, storeDir, os.Getpid())
	code := 0
	_, stderr := captureTestOutput(t, func() {
		code = runOpenWithHooks("darwin", nil, boardOpenHooks{
			installer: func(session string, recipients []string, observer string, serveChoice *bool, asJSON bool, metricsOut string, network serveNetwork) int {
				if code := runServiceInstall(session, recipients, observer, serveChoice, asJSON, metricsOut, network); code != 0 {
					return code
				}
				if err := writeServeFile(record); err != nil {
					t.Error(err)
					return 1
				}
				return 0
			},
			browser: func(context.Context, []string, string) error {
				t.Error("browser ran without a desktop")
				return nil
			},
			desktop:      func() bool { return false },
			loginSession: func() bool { return true },
			lockTimeout:  time.Minute,
		})
	})
	if code != 0 {
		t.Fatalf("open exited %d: %s", code, stderr)
	}
	installedWatch, err := watch.Installed(watchPath)
	if err != nil {
		t.Fatal(err)
	}
	wantWatchArgs := []string{exe, "sync", "--watch", "--session", "sample", "--metrics-out", metricsPath}
	if !slices.Equal(installedWatch.Args, wantWatchArgs) {
		t.Errorf("reinstalled watch args = %q, want %q", installedWatch.Args, wantWatchArgs)
	}
	installedServe, err := serve.Installed(servePath)
	if err != nil {
		t.Fatal(err)
	}
	wantServeArgs := []string{exe, "serve", "--session", "sample", "--port", "8765", "--proxy-origin", proxyOrigin}
	if !slices.Equal(installedServe.Args, wantServeArgs) {
		t.Errorf("reinstalled serve args = %q, want %q", installedServe.Args, wantServeArgs)
	}
}

func TestRunOpenRefusesNonDarwinBeforeWork(t *testing.T) {
	for _, goos := range []string{"linux", "windows"} {
		t.Run(goos, func(t *testing.T) {
			code := 0
			stdout, stderr := captureTestOutput(t, func() {
				code = runOpenWith(goos, nil, func(string, []string, string, *bool, bool, string, serveNetwork) int {
					t.Fatal("installer ran on a refused platform")
					return 0
				})
			})
			if code != exitUsage || stdout != "" || stderr != "amq-board: open is supported only on macOS\n" {
				t.Fatalf("platform refusal: code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
			}
		})
	}
}

func openRunFixture(t *testing.T) string {
	t.Helper()
	project := evalSymlinksFatal(t, t.TempDir())
	t.Chdir(project)
	t.Setenv("HOME", project)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("TMPDIR", filepath.Join(project, "tmp"))
	for _, name := range []string{"AM_ROOT", "AM_ROOT_ID", "AM_BASE_ROOT", "AM_BASE_ROOT_ID", "AM_SESSION", "AM_ME"} {
		t.Setenv(name, "")
	}
	run, _ := watchFixture(t)
	route := boardContext{Root: run.store.BaseRoot, RootID: run.store.BaseRootID, BaseRoot: run.store.BaseRoot, BaseRootID: run.store.BaseRootID, Session: "sample", Project: project, Me: "owner"}
	rawRoute, err := json.Marshal(route)
	if err != nil {
		t.Fatal(err)
	}
	amq := filepath.Join(project, "amq")
	body := "#!/bin/sh\nif [ \"$1\" = env ] && [ \"$2\" = --json ]; then printf '%s\\n' '" + string(rawRoute) + "'; fi\n"
	if err := os.WriteFile(amq, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", project)
	return run.store.Dir
}

func TestRunOpenInstallsWithServe(t *testing.T) {
	openRunFixture(t)
	called := false
	code := runOpenWith("darwin", nil, func(_ string, _ []string, _ string, serve *bool, _ bool, _ string, _ serveNetwork) int {
		called = true
		if serve == nil || !*serve {
			t.Error("runOpen did not pass withServe=true")
		}
		return 1
	})
	if code != exitActionRequired || !called {
		t.Fatalf("runOpen: code = %d, installer called = %v", code, called)
	}
}

func TestRunOpenHeldLockPrintsTimeout(t *testing.T) {
	storeDir := openRunFixture(t)
	dir := filepath.Join(os.Getenv("HOME"), ".amq", "board")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "open-"+storeDigest(storeDir)+".lock")
	release, ok, err := lock.TryExclusive(path)
	if err != nil || !ok {
		t.Fatalf("hold open lock: ok = %v, err = %v", ok, err)
	}
	defer release()
	code, started := 0, time.Now()
	stdout, stderr := captureTestOutput(t, func() {
		code = runOpenWithTimeouts("darwin", nil, func(string, []string, string, *bool, bool, string, serveNetwork) int {
			t.Error("installer ran while another open held the lock")
			return 1
		}, 40*time.Millisecond)
	})
	const want = "amq-board: another amq-board open is still starting the board\n"
	if code != exitActionRequired || stdout != "" || stderr != want || time.Since(started) > time.Second {
		t.Fatalf("held lock: code = %d, stdout = %q, stderr = %q, elapsed = %v", code, stdout, stderr, time.Since(started))
	}
}

// Review finding: a slow installer must finish before the lock opens, then
// continue to the record wait and browser. Installation has no time limit.
func TestOpenBoardLateInstallSuccessWaitsForRecord(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	storeDir := filepath.Join(t.TempDir(), "store")
	record := openTestRecord(t, storeDir, os.Getpid())
	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan error, 1)
	opened := make(chan string, 1)
	go func() {
		finished <- openBoardForStore(t.Context(), storeDir, func() error {
			close(started)
			<-release
			return writeServeFile(record)
		}, func(target string) error {
			opened <- target
			return nil
		})
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("installer did not start")
	}
	select {
	case err := <-finished:
		t.Fatalf("open returned while its installer was still running: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("late successful install: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("open did not return after its installer finished")
	}
	select {
	case target := <-opened:
		if target != boardServeStatusURL(record) {
			t.Fatalf("open target = %q, want %q", target, boardServeStatusURL(record))
		}
	case <-time.After(time.Second):
		t.Fatal("late successful install did not reach the browser")
	}
}

// Review finding: launchd cannot start the service without a GUI login.
// Do not wait ten seconds for a record that cannot appear.
func TestRunOpenWithoutLoginSessionDoesNotWaitForRecord(t *testing.T) {
	openRunFixture(t)
	installs := 0
	code := 0
	started := time.Now()
	stdout, stderr := captureTestOutput(t, func() {
		code = runOpenWithHooks("darwin", nil, boardOpenHooks{
			installer: func(string, []string, string, *bool, bool, string, serveNetwork) int {
				installs++
				_, _ = os.Stdout.WriteString("Wrote fake board service: starts at the next login.\n")
				return 0
			},
			browser: func(context.Context, []string, string) error {
				t.Error("browser ran without a login session")
				return nil
			},
			desktop:      func() bool { return false },
			loginSession: func() bool { return false },
			lockTimeout:  time.Minute,
		})
	})
	if code != 0 || installs != 1 || !strings.Contains(stdout, "starts at the next login") || stderr != "" || time.Since(started) > time.Second {
		t.Fatalf("no login session: code = %d, installs = %d, stdout = %q, stderr = %q, elapsed = %v", code, installs, stdout, stderr, time.Since(started))
	}
}

func TestRunOpenBrowserPolicy(t *testing.T) {
	const address = "Board address: http://127.0.0.1:4242\n"
	for _, tc := range []struct {
		name                        string
		marker                      string
		currentUID, consoleUID      string
		consoleReadFailed, disabled bool
		wantInstall                 int
		wantBrowser                 int
		wantStdout                  string
	}{
		{name: "desktop", currentUID: "501", consoleUID: "501", wantInstall: 1, wantBrowser: 1},
		{name: "ssh connection", marker: "SSH_CONNECTION", currentUID: "501", consoleUID: "501", wantInstall: 1, wantStdout: address},
		{name: "ssh tty", marker: "SSH_TTY", currentUID: "501", consoleUID: "501", wantInstall: 1, wantStdout: address},
		{name: "ci", marker: "CI", currentUID: "501", consoleUID: "501", wantInstall: 1, wantStdout: address},
		{name: "no console session", currentUID: "501", wantInstall: 1, wantStdout: address},
		{name: "different console user", currentUID: "501", consoleUID: "502", wantInstall: 1, wantStdout: address},
		{name: "console stat error", currentUID: "501", consoleUID: "501", consoleReadFailed: true, wantInstall: 1, wantStdout: address},
		{name: "disabled", currentUID: "501", consoleUID: "501", disabled: true, wantStdout: "Board auto-start is disabled.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storeDir := openRunFixture(t)
			for _, name := range []string{"SSH_CONNECTION", "SSH_TTY", "CI"} {
				t.Setenv(name, "")
			}
			if tc.marker != "" {
				t.Setenv(tc.marker, "1")
			}
			if tc.disabled {
				configDir := filepath.Join(os.Getenv("HOME"), ".amq")
				if err := os.MkdirAll(configDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(configDir, "board.json"), []byte(`{"open":{"enabled":false}}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			installs, browserCalls := 0, 0
			code := 0
			stdout, stderr := captureTestOutput(t, func() {
				code = runOpenWithHooks("darwin", nil, boardOpenHooks{
					installer: func(string, []string, string, *bool, bool, string, serveNetwork) int {
						installs++
						if err := writeServeFile(openTestRecord(t, storeDir, os.Getpid())); err != nil {
							t.Fatal(err)
						}
						return 0
					},
					browser: func(context.Context, []string, string) error {
						browserCalls++
						return nil
					},
					desktop: func() bool {
						return boardDesktopAvailable(os.Getenv, tc.currentUID, tc.consoleUID, tc.consoleReadFailed)
					},
					loginSession: func() bool { return true },
					lockTimeout:  time.Minute,
				})
			})
			if code != 0 || installs != tc.wantInstall || browserCalls != tc.wantBrowser || stdout != tc.wantStdout || stderr != "" {
				t.Errorf("code = %d, installs = %d, browser calls = %d, stdout = %q, stderr = %q; want 0, %d, %d, %q, empty", code, installs, browserCalls, stdout, stderr, tc.wantInstall, tc.wantBrowser, tc.wantStdout)
			}
			for _, line := range strings.Split(stdout+stderr, "\n") {
				if strings.Contains(line, openTestToken) {
					t.Errorf("printed line contains board token: %q", line)
				}
			}
		})
	}
}

func TestOpenHelpStatesBoardLifetime(t *testing.T) {
	code := 0
	_, stderr := captureTestOutput(t, func() { code = runOpen([]string{"--help"}) })
	if code != 0 || !strings.Contains(stderr, "after the coordinator ends") || !strings.Contains(stderr, "amq-board service uninstall") {
		t.Fatalf("open help: code = %d, text = %q", code, stderr)
	}
}
