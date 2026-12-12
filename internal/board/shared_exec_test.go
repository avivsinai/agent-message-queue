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

// TestMain builds no binaries itself; it only removes the shared binary
// directory that sharedExecBinary created during the run.
func TestMain(m *testing.M) {
	code := m.Run()
	if sharedExecDir != "" {
		_ = os.RemoveAll(sharedExecDir)
	}
	os.Exit(code)
}
