//go:build linux

package cli

import (
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestCodexNonDumpableStartupHelper runs only as the dedicated fixture's child.
func TestCodexNonDumpableStartupHelper(t *testing.T) {
	if os.Getenv("AMQ_TEST_CODEX_NONDUMPABLE") != "1" {
		return
	}
	if err := unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(unix.SIGKILL), 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	fmt.Println("ready")
	time.Sleep(30 * time.Second)
}
