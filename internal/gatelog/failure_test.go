package gatelog

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

type partialWriter struct {
	truncated int64
}

func (w *partialWriter) Write(data []byte) (int, error) {
	return len(data) - 1, nil
}

func (w *partialWriter) Truncate(size int64) error {
	w.truncated = size
	return nil
}

func TestPartialAppendRollsBackItsIncompleteLine(t *testing.T) {
	writer := &partialWriter{truncated: -1}
	if err := writeWhole(writer, []byte("record\n"), 42); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("partial write error = %v", err)
	}
	if writer.truncated != 42 {
		t.Fatalf("rollback size = %d, want 42", writer.truncated)
	}
}

func TestRotationFailurePreservesCurrentLog(t *testing.T) {
	home := t.TempDir()
	if err := appendWithLimit(home, "Bash", gate.Result{Decision: gate.Allow}, 128); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".amq", Filename)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, ".amq", rotatedName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := appendWithLimit(home, "Bash", gate.Result{Decision: gate.Ask, Action: "pr_merge"}, 128); err == nil {
		t.Fatal("rotation through a directory succeeded")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("failed rotation changed the current log")
	}
}

func TestHeldLockStopsAppendWithoutCreatingARecord(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".amq")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	release, ok, err := lock.TryExclusive(filepath.Join(dir, lockName))
	if err != nil || !ok {
		t.Fatalf("acquire fixture lock: ok=%v err=%v", ok, err)
	}
	done := make(chan error, 1)
	go func() { done <- Append(home, "Bash", gate.Result{Decision: gate.Allow}) }()
	select {
	case err := <-done:
		release()
		if !errors.Is(err, lock.ErrStopped) {
			t.Fatalf("append error = %v, want ErrStopped", err)
		}
	case <-time.After(3 * time.Second):
		release()
		t.Fatal("append stayed blocked behind the held log lock")
	}
	if _, err := os.Stat(filepath.Join(dir, Filename)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("timed-out append created a log: %v", err)
	}
}

func TestLogLockTimeoutSaysRecordSkippedAndDecisionKept(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".amq")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	release, ok, err := lock.TryExclusive(filepath.Join(dir, lockName))
	if err != nil || !ok {
		t.Fatalf("acquire fixture lock: ok=%v err=%v", ok, err)
	}
	failureOnce = sync.Once{}
	t.Cleanup(func() { failureOnce = sync.Once{} })
	read, write, err := os.Pipe()
	if err != nil {
		release()
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = write
	t.Cleanup(func() {
		os.Stderr = old
		_ = read.Close()
		_ = write.Close()
	})
	Log(home, "Bash", gate.Result{Decision: gate.Allow})
	os.Stderr = old
	release()
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	want := "gate log: lock busy after 500ms; record skipped, decision kept\n"
	if string(data) != want {
		t.Fatalf("stderr = %q, want %q", data, want)
	}
}

func TestWrongExistingModeIsRefusedWithoutChangingBytes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not preserve Unix permission bits")
	}
	home := t.TempDir()
	path := filepath.Join(home, ".amq", Filename)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	content := []byte("preserve\n")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Append(home, "Bash", gate.Result{Decision: gate.Allow}); err == nil {
		t.Fatal("mode 0644 log was accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(content) {
		t.Fatal("refused append changed the existing file")
	}
}
