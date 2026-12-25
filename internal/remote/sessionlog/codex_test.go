package sessionlog

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
)

// The mirror reads the Codex thread's current rollout file: the binding's
// Transcript after a rebind, and the file a thread/revert moved the thread
// to, as Codex picks it.
func TestCodexLocateFollowsTheThread(t *testing.T) {
	const thread = "01a18747-db9a-7e92-9cdf-08f39de60875"
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	day := filepath.Join(tmp, "sessions", "2026", "11", "05")
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	file := func(name string) string {
		path := filepath.Join(day, name)
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	orig := file("rollout-2026-11-05T09-00-00-" + thread + ".jsonl")
	other := file("rollout-2026-11-05T09-30-00-01a18747-db9a-7e92-9cdf-08f39de60876.jsonl")
	// agent-message-queue-7fz review: a rebind kept reading the old file.
	if got := codexLocate(binding.Binding{Transcript: other}, orig); got != other {
		t.Fatalf("after a rebind: %q, want the new Transcript %q", got, other)
	}
	// agent-message-queue-7fz review: the file a thread/revert moved the
	// thread to was never read.
	reverted := file("rollout-2026-11-05T09-10-00-" + thread + "_01a18747-0000-7000-8000-000000000001.jsonl")
	file("rollout-2026-11-05T09-10-00-" + thread + "_01a18747-0000-7000-8000-000000000000.jsonl")
	b := binding.Binding{Transcript: orig}
	if got := codexLocate(b, orig); got != reverted {
		t.Fatalf("after a revert: %q, want the newest file %q", got, reverted)
	}
	if err := os.Rename(orig, orig+".zst"); err != nil {
		t.Fatal(err)
	}
	if got := codexLocate(b, orig); got != reverted {
		t.Fatalf("original compressed: %q, want %q", got, reverted)
	}
	// agent-message-queue-7fz review: a binding moved to a thread with no
	// rollout kept reading the old thread's file into the new channel.
	moved := binding.Binding{}
	moved.AppServer.Thread = "01a18747-db9a-7e92-9cdf-08f39de60877"
	if got := codexLocate(moved, reverted); got != "" {
		t.Fatalf("moved to a thread with no rollout: %q, want none", got)
	}

	// agent-message-queue-7fz live check: a plain Codex TUI's binding had no
	// Transcript, so its turns were never read. The rollout is the one this
	// binding's holder (here the test process) keeps open; a guardian's
	// thread open beside it is not, and two user threads are not one.
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return
	}
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	open := func(name, source, threadSource string) string {
		path := filepath.Join(day, name)
		meta := `{"timestamp":"2026-11-05T10:00:00Z","type":"session_meta","payload":{"id":"x","source":` + source + `,"thread_source":"` + threadSource + `","history_mode":"paginated"}}` + "\n"
		if err := os.WriteFile(path, []byte(meta), 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return path
	}
	held := binding.Binding{Holder: holder}
	if got := codexLocate(held, ""); got != "" {
		t.Fatalf("holder with no open rollout: %q, want none", got)
	}
	user := open("rollout-2026-11-05T10-00-00-01a18747-db9a-7e92-9cdf-08f39de60880.jsonl", `"cli"`, "user")
	open("rollout-2026-11-05T10-00-01-01a18747-db9a-7e92-9cdf-08f39de60881.jsonl", `{"subagent":{"other":"guardian"}}`, "guardian_review")
	if got := codexLocate(held, ""); got != user {
		t.Fatalf("holder with one open user rollout: %q, want %q", got, user)
	}
	open("rollout-2026-11-05T10-00-02-01a18747-db9a-7e92-9cdf-08f39de60882.jsonl", `"cli"`, "user")
	if got := codexLocate(held, ""); got != "" {
		t.Fatalf("holder with two open user rollouts: %q, want none", got)
	}
}
