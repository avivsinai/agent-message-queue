package board

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

// The board CLI-boundary tests execute the real amq and amq-board binaries.
// Building a binary is several seconds, so each is built at most once per
// test run and shared by every test instead of rebuilt per test.
var (
	sharedExecDir  string
	sharedExecErr  error
	sharedExecOnce = map[string]*sync.Once{
		"amq":       {},
		"amq-board": {},
	}
	sharedExecExe = map[string]string{}
)

// boardTestPackageDir anchors the build working directory to this source
// file so a test that changes the process working directory cannot break it.
func boardTestPackageDir() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		panic("board test package source path unavailable")
	}
	return filepath.Dir(file)
}

// sharedExecBinary returns the path to the named test binary (amq or
// amq-board), building it into a run-scoped temp directory on first use.
// TestMain removes the directory after the run.
func sharedExecBinary(t *testing.T, name string) string {
	t.Helper()
	once, ok := sharedExecOnce[name]
	if !ok {
		t.Fatalf("unknown shared test binary %q", name)
	}
	once.Do(func() {
		if sharedExecDir == "" {
			dir, err := os.MkdirTemp("", "amq-board-exec-bin")
			if err != nil {
				sharedExecErr = err
				return
			}
			sharedExecDir = dir
		}
		exe := filepath.Join(sharedExecDir, name)
		build := exec.Command("go", "build", "-o", exe, "../../cmd/"+name)
		build.Dir = boardTestPackageDir()
		if out, err := build.CombinedOutput(); err != nil {
			sharedExecErr = fmt.Errorf("build %s in %s: %w\n%s", name, build.Dir, err, out)
			return
		}
		sharedExecExe[name] = exe
	})
	if sharedExecErr != nil {
		t.Fatalf("shared test binary: %v", sharedExecErr)
	}
	return sharedExecExe[name]
}

// TestMain builds no binaries itself; it removes the shared binary directory
// and isolates the install-scoped label key from the caller's real home.
func TestMain(m *testing.M) {
	realHome, err := os.UserHomeDir()
	if err != nil {
		panic(err)
	}
	realKey := filepath.Join(realHome, ".amq", "board-label-key")
	before, beforeErr := os.Stat(realKey)
	if beforeErr != nil && !os.IsNotExist(beforeErr) {
		panic(beforeErr)
	}
	home, err := os.MkdirTemp("", "amq-board-label-tests-")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("HOME", home); err != nil {
		panic(err)
	}
	if err := os.Mkdir(filepath.Join(home, ".amq"), 0o700); err != nil {
		panic(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "board-label-key"), testLabelKey, 0o600); err != nil {
		panic(err)
	}
	code := m.Run()
	after, afterErr := os.Stat(realKey)
	switch {
	case afterErr != nil && !os.IsNotExist(afterErr):
		panic(afterErr)
	case beforeErr == nil && afterErr != nil,
		beforeErr != nil && afterErr == nil,
		beforeErr == nil && afterErr == nil && (before.Size() != after.Size() || before.ModTime() != after.ModTime() || !os.SameFile(before, after)):
		panic("test touched the real board label key")
	}
	if sharedExecDir != "" {
		_ = os.RemoveAll(sharedExecDir)
	}
	_ = os.RemoveAll(home)
	os.Exit(code)
}
