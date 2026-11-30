package cli

import (
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// The group-3 integration commands leave in the next release (bead
// agent-message-queue-32u3.g3): each prints one line on stderr on use, while
// stdout and exit codes stay unchanged.
func TestIntegrationCommandsWarnRemovalOnStderr(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		run  func() error
		want string
	}{
		{
			name: "symphony init",
			run: func() error {
				return runSymphonyInit([]string{"--me", "alice", "--check", "--root", root, "--workflow", "WORKFLOW.md"})
			},
			want: "amq integration symphony init leaves in the next release",
		},
		{
			name: "symphony emit",
			run: func() error {
				return runSymphonyEmit([]string{"--event", "after_run", "--me", "alice", "--root", root})
			},
			want: "amq integration symphony emit leaves in the next release",
		},
		{
			name: "kanban bridge",
			run: func() error {
				return runKanbanBridge([]string{"--root", root, "--me", "alice", "--url", "http://127.0.0.1:1/ws"})
			},
			want: "amq integration kanban bridge leaves in the next release",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, stderr, err := captureEnvOutput(t, test.run)
			if !strings.Contains(stderr, test.want) {
				t.Fatalf("stderr = %q, want removal warning %q", stderr, test.want)
			}
			if stderr == "" {
				t.Fatal("no stderr output")
			}
			if err != nil && GetExitCode(err) == 0 {
				t.Fatalf("warning changed the outcome: %v", err)
			}
		})
	}
}
