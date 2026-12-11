package board

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// The board CLI-boundary tests execute the real amq and amq-board binaries.
// Building them is several seconds, so each binary is built once per test
// run and shared by every test instead of rebuilt per test.
var (
	sharedExecOnce sync.Once
	sharedExecDir  string
	sharedExecErr  error
)

// sharedExecBinary returns the path to the named test binary (amq or
// amq-board), building it into a run-scoped temp directory on first use.
func sharedExecBinary(t *testing.T, name string) string {
	t.Helper()
	sharedExecOnce.Do(func() {
		dir, err := os.MkdirTemp("", "amq-board-exec-bin")
		if err != nil {
			sharedExecErr = err
			return
		}
		sharedExecDir = dir
		for _, bin := range []string{"amq", "amq-board"} {
			exe := filepath.Join(dir, bin)
			if out, err := exec.Command("go", "build", "-o", exe, "../../cmd/"+bin).CombinedOutput(); err != nil {
				sharedExecErr = err
				_ = out
				return
			}
		}
	})
	if sharedExecErr != nil {
		t.Fatalf("build shared test binaries: %v", sharedExecErr)
	}
	return filepath.Join(sharedExecDir, name)
}
