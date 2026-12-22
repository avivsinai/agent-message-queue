package launch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testRealHome is the operator's real home as resolved by TestMain before the
// override; the home-isolation regression test compares against it.
var testRealHome string

// launchIsolatedHomeEnv records the fake home created by the parent TestMain
// so re-exec'd helper subprocesses only skip TestMain isolation when they
// actually inherited that isolated HOME.
const launchIsolatedHomeEnv = "AMQ_LAUNCH_TEST_ISOLATED_HOME"

// TestMain isolates HOME for the whole package run (issue #988). The tmux
// backend tests spawn real `tmux new-session` shells; a spawned login shell
// inherits the test process environment and writes its history file into
// $HOME, so without the seam a suite run on a machine with a live home
// appends to the operator's real ~/.zsh_history. The seam points HOME,
// USERPROFILE and the Windows drive-letter pair (HOMEDRIVE/HOMEPATH) at one
// fresh temp dir, and temp-directory selection (TMPDIR/TMP/TEMP) at a private
// dir inside it so t.TempDir() can never resolve outside the isolated home;
// CLAUDE_CONFIG_DIR outranks HOME and is isolated too (w7bd review finding).
// it pins the Go toolchain caches to their pre-override locations
// (commands_test builds the amq binary). It restores the process cwd and
// removes the temp dirs after m.Run(); the env overrides themselves are not
// restored, but the process exits immediately afterwards so nothing observes
// them. Per-test t.Setenv("HOME", ...) keeps working.
//
// The fake home is created under the real home, not os.TempDir(): the
// --inject-via ancestor check refuses group/world-writable ancestors and
// os.TempDir() is /tmp (mode 1777) on Linux CI runners.
func TestMain(m *testing.M) {
	// Helper subprocesses re-exec'd by tests must inherit the parent's isolated
	// HOME rather than creating a nested home or writing to captured stderr.
	// Refuse if the parent did not export a matching isolated home so setting
	// AMQ_TEST_HELPER_LIVE=1 in a shell can never bypass home isolation.
	if os.Getenv("AMQ_TEST_HELPER_LIVE") == "1" {
		isolated := os.Getenv(launchIsolatedHomeEnv)
		if isolated == "" || os.Getenv("HOME") != isolated {
			_, _ = fmt.Fprintf(os.Stderr, "launch test helper: %s must be set and equal HOME\n", launchIsolatedHomeEnv)
			os.Exit(1)
		}
		os.Exit(m.Run())
	}
	realHome, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(realHome) == "" {
		_, _ = fmt.Fprintf(os.Stderr, "resolve real home directory for test isolation: %v\n", err)
		os.Exit(1)
	}
	testRealHome = realHome

	realGopath := os.Getenv("GOPATH")
	if realGopath == "" {
		realGopath = filepath.Join(realHome, "go")
	}
	realGomodcache := os.Getenv("GOMODCACHE")
	if realGomodcache == "" && realGopath != "" {
		realGomodcache = filepath.Join(realGopath, "pkg", "mod")
	}
	realGocache := os.Getenv("GOCACHE")
	if realGocache == "" {
		if userCache, uerr := os.UserCacheDir(); uerr == nil {
			realGocache = filepath.Join(userCache, "go-build")
		}
	}

	fakeHome, err := os.MkdirTemp(realHome, ".amq-launch-test-home-")
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "create isolated test home: %v\n", err)
		os.Exit(1)
	}
	if err := os.Chmod(fakeHome, 0o700); err != nil {
		_ = os.RemoveAll(fakeHome)
		_, _ = fmt.Fprintf(os.Stderr, "secure isolated test home: %v\n", err)
		os.Exit(1)
	}
	testTmpDir := filepath.Join(fakeHome, "tmp")
	if err := os.MkdirAll(testTmpDir, 0o700); err != nil {
		_ = os.RemoveAll(fakeHome)
		_, _ = fmt.Fprintf(os.Stderr, "create isolated test temp dir: %v\n", err)
		os.Exit(1)
	}
	for _, env := range []struct{ key, value string }{
		{"HOME", fakeHome},
		{launchIsolatedHomeEnv, fakeHome},
		{"USERPROFILE", fakeHome},
		{"HOMEDRIVE", filepath.VolumeName(fakeHome)},
		{"HOMEPATH", strings.TrimPrefix(fakeHome, filepath.VolumeName(fakeHome))},
		{"TMPDIR", testTmpDir},
		{"TMP", testTmpDir},
		{"TEMP", testTmpDir},
		{"GOPATH", realGopath},
		{"GOMODCACHE", realGomodcache},
		{"GOCACHE", realGocache},
	} {
		if err := os.Setenv(env.key, env.value); err != nil {
			_ = os.RemoveAll(fakeHome)
			_, _ = fmt.Fprintf(os.Stderr, "set %s for tests: %v\n", env.key, err)
			os.Exit(1)
		}
	}
	workingDir, err := os.Getwd()
	if err != nil {
		_ = os.RemoveAll(fakeHome)
		_, _ = fmt.Fprintf(os.Stderr, "resolve test working directory: %v\n", err)
		os.Exit(1)
	}

	// Tests never read the configured user's Claude transcript store.
	if err := os.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(fakeHome, "claude")); err != nil {
		_ = os.RemoveAll(fakeHome)
		_, _ = fmt.Fprintf(os.Stderr, "isolate Claude transcript store: %v\n", err)
		os.Exit(1)
	}

	// Bindings default to host-name identity in tests so the existing
	// host.test fixtures are deterministic regardless of the real machine id.
	// Tests that exercise machine-keyed identity override this seam locally.
	currentMachineIdentity = func() string { return "" }

	exitCode := m.Run()
	if err := os.Chdir(workingDir); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "restore test working directory: %v\n", err)
		exitCode = 1
	}
	if err := os.RemoveAll(fakeHome); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "remove isolated test home: %v\n", err)
		exitCode = 1
	}
	os.Exit(exitCode)
}

// TestTestHomeIsIsolatedFromRealHome pins the seam: during the package run
// os.UserHomeDir must resolve to the isolated home, never the operator's real
// home (issue #988), and os.TempDir must resolve inside it, so a test cwd can
// never be an ancestor-escape path back into the real home (rev-853 P0).
// Reverting either part of the TestMain seam fails this everywhere, not only
// on a machine with a live ~/.zsh_history.
func TestTestHomeIsIsolatedFromRealHome(t *testing.T) {
	if testRealHome == "" {
		t.Fatal("TestMain did not record the real home; the seam is not in effect")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	homeInfo, err := os.Stat(home)
	if err != nil {
		t.Fatal(err)
	}
	realInfo, err := os.Stat(testRealHome)
	if err == nil && os.SameFile(homeInfo, realInfo) {
		t.Fatalf("os.UserHomeDir still resolves the real home %s during the package run", testRealHome)
	}
	if !homeInfo.IsDir() || homeInfo.Mode().Perm()&0o777 != 0o700 {
		t.Fatalf("isolated test home %s is not a 0700 directory", home)
	}
	// w7bd review finding: this selected directory outranks the test HOME.
	if claudeDir := os.Getenv("CLAUDE_CONFIG_DIR"); !strings.HasPrefix(claudeDir, home+string(filepath.Separator)) {
		t.Fatalf("Claude transcript store escapes isolated test home: %q", claudeDir)
	}
	homeResolved, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	tmpResolved, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tmpResolved, homeResolved+string(filepath.Separator)) {
		t.Fatalf("os.TempDir %s is not under the isolated test home %s", tmpResolved, homeResolved)
	}
}
