package gatelog

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const rotationTestCap int64 = 6000

func TestConcurrentRotationBoundary(t *testing.T) {
	if os.Getenv("GATELOG_ROTATION_HELPER") == "1" {
		for i := 0; i < 5; i++ {
			err := appendForConcurrency(os.Getenv("GATELOG_ROTATION_HOME"), "Bash", gate.Result{Decision: gate.Ask, Action: "pr_merge"}, rotationTestCap)
			if err != nil {
				_, _ = fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
		}
		return
	}
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := lock.WithSharedFileLock(filepath.Join(home, ".amq", lockName), func() error {
		return appendWithLimit(home, "Bash", gate.Result{Decision: gate.Allow}, rotationTestCap)
	}); !errors.Is(err, lock.ErrStopped) {
		t.Fatalf("append did not exclude a shared lock holder: %v", err)
	}
	const (
		goroutines = 40
		processes  = 8
		total      = goroutines + processes*5
	)
	var wg sync.WaitGroup
	errs := make(chan error, goroutines+processes)
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- appendForConcurrency(home, "Bash", gate.Result{Decision: gate.Ask, Action: "pr_merge"}, rotationTestCap)
		}()
	}
	for i := 0; i < processes; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestConcurrentRotationBoundary$")
			cmd.Env = append(os.Environ(), "GATELOG_ROTATION_HELPER=1", "GATELOG_ROTATION_HOME="+home)
			if output, err := cmd.CombinedOutput(); err != nil {
				errs <- fmt.Errorf("rotation helper: %w: %s", err, output)
				return
			}
			errs <- nil
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	retained := 0
	for _, name := range []string{Filename, rotatedName} {
		path := filepath.Join(home, ".amq", name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > rotationTestCap {
			t.Errorf("%s exceeds rotation cap: %d", name, info.Size())
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %04o, want 0600", name, info.Mode().Perm())
		}
		records := readRecords(t, path)
		if len(records) == 0 {
			t.Errorf("%s has no complete retained records", name)
		}
		for _, record := range records {
			if record.Decision != gate.Ask || record.RuleID != "pr_merge" || record.ToolName != "Bash" {
				t.Errorf("unexpected retained record: %+v", record)
			}
		}
		retained += len(records)
	}
	if retained != total {
		t.Fatalf("retained records = %d, want all %d after exactly one rotation", retained, total)
	}
}
