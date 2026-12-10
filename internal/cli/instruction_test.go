package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestInstructionShowRejectsAmbiguousIDs(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{
			name: "both id sources",
			args: []string{"show", "--id", "first", "second", "--json"},
			want: "not both",
		},
		{
			name: "multiple positionals",
			args: []string{"show", "first", "second", "--json"},
			want: "only one positional",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _ = captureOutput(t, func() error {
				if err := runInstruction(tc.args); err == nil || GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error = %v, want usage error containing %q", err, tc.want)
				}
				return nil
			})
		})
	}
}

func TestInstructionHelpListsSubcommands(t *testing.T) {
	stdout, stderr := captureOutput(t, func() error { return runInstruction([]string{"--help"}) })
	if !strings.Contains(stdout, "Subcommands:") || !strings.Contains(stdout, "show") {
		t.Fatalf("help does not expose show to the CLI document generator: stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestInstructionShowReturnsExactWordsAndSeparateOriginResult(t *testing.T) {
	// An owner terminal has no agent seat identity; the CLI must not bypass this check for a pinned seat.
	t.Setenv("AM_ME", "")
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	words := "Do exactly this\nKeep the second line.\n"
	msg := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: "2026-01-02T03-04-05.006Z_pid123_abcd1234",
		From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: "owner-instructions",
		Kind: format.KindTodo, Created: time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC).Format(time.RFC3339Nano),
	}, Body: words}
	data, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), msg.Header.ID+".md")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	// PR #2108 review: flags must work both before and after the documented ID.
	var callErr error
	stdout, stderr := captureOutput(t, func() error {
		callErr = runInstruction([]string{"show", "--root", root, msg.Header.ID, "--json", "--verify-owner"})
		return nil
	})
	// OI-F6: the JSON is available, but missing proof must also fail the exit status.
	if callErr == nil || GetExitCode(callErr) != ExitActionRequired {
		t.Fatalf("verification exit = %v, stderr = %q", callErr, stderr)
	}
	var out struct {
		Record       instruction.Record       `json:"record"`
		Verification instruction.Verification `json:"verification"`
		Permission   string                   `json:"permission_to_execute"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("stdout: %q\nstderr: %q\n%v", stdout, stderr, err)
	}
	if out.Record.Words != words || out.Record.ID != root+"#"+msg.Header.ID || out.Record.Namespace != root {
		t.Fatalf("record = %#v", out.Record)
	}
	if out.Verification.OwnerVerified || out.Verification.State != "missing_provenance" {
		t.Fatalf("legacy result = %#v", out.Verification)
	}
	if out.Permission != "not_granted" {
		t.Fatalf("execution permission = %q", out.Permission)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(fsq.AgentInboxCur(root, thread.HumanHandle), msg.Header.ID+".md")); !os.IsNotExist(err) {
		t.Fatalf("lookup claimed mail: %v", err)
	}
}
