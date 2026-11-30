package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// The group-3 integration commands are deprecated and will be removed (bead
// agent-message-queue-32u3.1): each prints one line on stderr on every
// invocation, while stdout and exit codes stay unchanged.
func TestIntegrationCommandsWarnRemovalOnStderr(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	workflow := filepath.Join(root, "WORKFLOW.md")
	if err := os.WriteFile(workflow, []byte("---\nname: example\n---\n\n# Workflow\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name       string
		run        func() error
		want       string
		wantStdout string
		wantExit   int
	}{
		{
			name: "symphony init --check --json keeps its stdout and success",
			run: func() error {
				return runSymphonyInit([]string{"--me", "alice", "--check", "--json", "--root", root, "--workflow", workflow})
			},
			want:       "amq integration symphony init is deprecated and will be removed",
			wantStdout: `"workflow_path"`,
			wantExit:   0,
		},
		{
			name: "symphony emit missing event keeps its usage status",
			run: func() error {
				return runSymphonyEmit([]string{"--me", "alice", "--root", root})
			},
			want:       "amq integration symphony emit is deprecated and will be removed",
			wantStdout: "",
			wantExit:   ExitUsage,
		},
		{
			name: "kanban bridge bad url keeps its usage status",
			run: func() error {
				return runKanbanBridge([]string{"--root", root, "--me", "alice", "--url", "http://127.0.0.1:1/ws"})
			},
			want:       "amq integration kanban bridge is deprecated and will be removed",
			wantStdout: "",
			wantExit:   ExitUsage,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			stdout, stderr, err := captureEnvOutput(t, test.run)
			if !strings.Contains(stderr, test.want) {
				t.Fatalf("stderr = %q, want removal warning %q", stderr, test.want)
			}
			if got := GetExitCode(err); got != test.wantExit {
				t.Fatalf("exit = %d (err %v), want %d", got, err, test.wantExit)
			}
			if test.wantStdout == "" {
				if stdout != "" {
					t.Fatalf("stdout = %q, want empty", stdout)
				}
				return
			}
			if !strings.Contains(stdout, test.wantStdout) {
				t.Fatalf("stdout = %q, want it to contain %q", stdout, test.wantStdout)
			}
		})
	}
}

// A valid --check --json run must keep its JSON on stdout and succeed even
// when the stderr write fails underneath the warning (gate finding, codex
// 2026-11-30: the warning error used to fail the command).
func TestSymphonyInitCheckJSONKeepsResultWithClosedStderr(t *testing.T) {
	root := t.TempDir()
	workflow := filepath.Join(root, "WORKFLOW.md")
	if err := os.WriteFile(workflow, []byte("---\nname: example\n---\n\n# Workflow\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := captureEnvOutput(t, func() error {
		// A closed stderr underneath the warning write: captureEnvOutput's
		// pipe replaces os.Stderr, so close the pipe it installed.
		_ = os.Stderr.Close()
		return runSymphonyInit([]string{"--me", "alice", "--check", "--json", "--root", root, "--workflow", workflow})
	})
	if err != nil {
		t.Fatalf("valid --check --json failed with failing stderr: %v", err)
	}
	if !json.Valid([]byte(stdout)) {
		t.Fatalf("stdout is not valid JSON: %q", stdout)
	}
	if stderr != "" {
		t.Fatalf("stderr = %q, want empty (pipe closed)", stderr)
	}
}
