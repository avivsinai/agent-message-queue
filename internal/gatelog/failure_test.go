package gatelog

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/gate"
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

func TestWrongExistingModeIsRefusedWithoutChangingBytes(t *testing.T) {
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
