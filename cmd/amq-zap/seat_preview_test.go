//go:build darwin || linux

package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
)

// A worker preview selects one seat and one declared linked tree without the
// whole-family export contract that #2563 found too broad.
func TestSeatPreviewSelectsOneWorktreeAndKeepsSiblingQueueOpen(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	t.Setenv("HOME", dir)
	root := filepath.Join(dir, "queue")
	mustOK(t, fsq.EnsureRootDirs(root))
	mustOK(t, fsq.EnsureAgentDirs(root, "worker"))
	mustOK(t, fsq.EnsureAgentDirs(filepath.Join(root, "child"), "builder"))
	mustOK(t, fsq.EnsureAgentDirs(filepath.Join(root, "child"), "other"))
	put(t, filepath.Join(dir, ".amq", "zap.json"), []byte(`{"version":1,"env":"demo","root":"queue","sessions":["child"],"repositories":[{"id":"app","worktrees":["trees/build","trees/review"]}],"seats":["worker","builder","other"],"tracker":{"kind":"none","remote":""}}`))
	for _, args := range [][]string{
		{"init", "-q"}, {"add", ".amq/zap.json"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "declare scope"},
		{"worktree", "add", "-b", "build", filepath.Join(dir, "trees", "build")},
		{"worktree", "add", "-b", "review", filepath.Join(dir, "trees", "review")},
	} {
		if out, err := zapTestGit(append([]string{"-C", dir}, args...)...); err != nil {
			t.Fatalf("initialize scope: %v %s", err, out)
		}
	}
	planPeer(t, root)
	planPeer(t, filepath.Join(root, "child"))
	control := filepath.Join(dir, "control")
	mustOK(t, os.Mkdir(control, 0o700))
	incarnation := strings.Repeat("a", 32)
	identity, err := fsq.StableTreeIdentity(root)
	mustOK(t, err)
	mustOK(t, zapslot.Add(zapslot.Slot{Version: 1, Env: "demo", Root: root, RootIdentity: identity, Workspace: dir, Control: control, PeerHostID: "destination", Incarnation: incarnation, Created: time.Now().UTC()}))
	registered, err := zapslot.Load("demo")
	mustOK(t, err)
	before := tree(t, dir)
	head, err := zapTestGit("-C", filepath.Join(dir, "trees", "build"), "rev-parse", "HEAD")
	mustOK(t, err)
	report, err := seatPreview(t.Context(), "demo", "builder", "destination/worker", "", "trees/build")
	mustOK(t, err)
	if report.Seat != "builder" || report.Session != "session/child" || report.Worktree.Key != "trees/build" || report.Worktree.Base != strings.TrimSpace(head) || report.Worktree.Head != report.Worktree.Base {
		t.Fatalf("selected report = %+v", report)
	}
	if !report.PeerPinned || !report.LocalOnly || !report.QueueOpen || report.Reserved || report.Exported {
		t.Fatalf("preview made a capability or transfer claim: %+v", report)
	}
	oldStdout := os.Stdout
	reader, writer, err := os.Pipe()
	mustOK(t, err)
	os.Stdout = writer
	code := run([]string{"seat", "preview", "demo", "--seat", "child/builder", "--to", "destination/worker", "--worktree", "trees/build", "--json"})
	mustOK(t, writer.Close())
	os.Stdout = oldStdout
	encoded, err := io.ReadAll(reader)
	mustOK(t, err)
	mustOK(t, reader.Close())
	if code != 0 {
		t.Fatalf("seat preview command exited %d: %s", code, encoded)
	}
	var fromCLI seatPreviewReport
	if err := json.Unmarshal(encoded, &fromCLI); err != nil {
		t.Fatalf("CLI output is not a preview report: %v: %s", err, encoded)
	}
	if fromCLI.Seat != "builder" || fromCLI.Session != "session/child" || fromCLI.Worktree.Key != "trees/build" || fromCLI.Worktree.Base != report.Worktree.Base {
		t.Fatalf("CLI report = %+v", fromCLI)
	}
	if strings.Contains(string(encoded), "trees/review") {
		t.Fatalf("preview expanded to a sibling tree: %s", encoded)
	}
	after, err := zapslot.Load("demo")
	mustOK(t, err)
	if after != registered {
		t.Fatal("preview changed the registered slot")
	}
	if !reflect.DeepEqual(before, tree(t, dir)) {
		t.Fatal("preview changed the queue, slot or worktree")
	}
	queue, err := openSeatPreviewRoot(root, "child")
	mustOK(t, err)
	message, err := (format.Message{Header: format.Header{ID: "sibling", From: "other", To: []string{"builder"}, Thread: "work/sibling", Created: time.Now().UTC().Format(time.RFC3339)}, Body: "queue remains open"}).Marshal()
	mustOK(t, err)
	_, err = fsq.DeliverToExistingInbox(queue, "builder", "sibling.md", message)
	mustOK(t, err)
	mustOK(t, queue.Close())
	gate, _, err := zapgate.Status(root)
	mustOK(t, err)
	if gate.State != zapgate.StateOpen {
		t.Fatalf("queue gate = %s", gate.State)
	}
	if _, err := seatPreview(t.Context(), "demo", "child/builder", "destination/worker", "", ""); err == nil {
		t.Fatal("preview accepted an absent explicit selection")
	}
}
