package board

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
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
		if err := testenv.BuildGoProgram(context.Background(), testenv.GoBuildOptions{
			Dir:      boardTestPackageDir(),
			Output:   exe,
			Packages: []string{"../../cmd/" + name},
		}); err != nil {
			sharedExecErr = fmt.Errorf("build %s: %w", name, err)
			return
		}
		sharedExecExe[name] = exe
	})
	if sharedExecErr != nil {
		t.Fatalf("shared test binary: %v", sharedExecErr)
	}
	return sharedExecExe[name]
}

// Keep the install-scoped label key private while the nested CLI builds
// reuse the caller's module and build caches, even under direct go test (#3140).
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
	testenv.RunWithPrivateHomeAndSetup(m, func() {
		home, err := os.UserHomeDir()
		if err != nil {
			panic(err)
		}
		if err := os.Mkdir(filepath.Join(home, ".amq"), 0o700); err != nil {
			panic(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".amq", "board-label-key"), testLabelKey, 0o600); err != nil {
			panic(err)
		}
	}, func() {
		after, afterErr := os.Stat(realKey)
		switch {
		case afterErr != nil && !os.IsNotExist(afterErr):
			panic(afterErr)
		case beforeErr == nil && afterErr != nil,
			beforeErr != nil && afterErr == nil,
			beforeErr == nil && afterErr == nil && (before.Size() != after.Size() || before.ModTime() != after.ModTime() || !os.SameFile(before, after)):
			panic("test touched the real board label key")
		}
	})
}
