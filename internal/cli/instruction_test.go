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
	setOptionalEnv(t, envMe, "", false)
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
	// JSON output alone is not success: missing proof must also fail the exit status.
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

func TestInstructionListProjectsAllOwnerRecords(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		id, words string
		kind      string
	}{
		{id: "2026-01-02T03-04-05.006Z_pid123_abcd1234", words: "Use the safe option.\n", kind: format.KindDecision},
		{id: "2026-01-02T03-04-06.006Z_pid123_abcd1235", words: "Review the queue before merging.\n", kind: format.KindTodo},
	} {
		msg := format.Message{Header: format.Header{
			Schema: format.CurrentSchema, ID: tc.id, From: thread.HumanHandle,
			To: []string{thread.HumanHandle}, Thread: "owner-instructions", Kind: tc.kind,
			Created: time.Date(2026, 1, 2, 3, 4, 5+i, 6000, time.UTC).Format(time.RFC3339Nano),
		}, Body: tc.words}
		data, err := msg.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), tc.id+".md"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr := captureOutput(t, func() error {
		return runInstruction([]string{"list", "--root", root, "--json"})
	})
	var projections []instruction.Projection
	if err := json.Unmarshal([]byte(stdout), &projections); err != nil {
		t.Fatalf("stdout: %q\nstderr: %q\n%v", stdout, stderr, err)
	}
	if len(projections) != 2 {
		t.Fatalf("projections = %#v", projections)
	}
	if projections[0].Record.Words != "Use the safe option.\n" || projections[0].Lifecycle.Type != instruction.TypeDecision ||
		projections[1].Record.Words != "Review the queue before merging.\n" || projections[1].Lifecycle.Type != instruction.TypeInstruction {
		t.Fatalf("projections = %#v", projections)
	}
	for _, projection := range projections {
		if projection.Lifecycle.State != instruction.StateOpen || projection.ErrorCode != "" {
			t.Fatalf("projection = %#v", projection)
		}
	}
}

func TestInstructionListStateOpenReturnsOnlyExplicitlyPromotedRecords(t *testing.T) {
	t.Setenv(envClaudeSession, "")
	t.Setenv("CLAUDE_CODE_HOST_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	setOptionalEnv(t, envMe, "", false)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	input := writeInstructionCLICapture(t, root, "captured-open", "review the promoted order\n", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	t.Setenv(envMe, "lead")
	_, stderr := captureOutput(t, func() error {
		return runInstruction([]string{"promote", "--root", root, "--assignee", "worker-a", input.EventID, "--json"})
	})
	if stderr != "" {
		t.Fatalf("promote stderr = %q", stderr)
	}
	legacy := format.Message{Header: format.Header{Schema: format.CurrentSchema,
		ID: "2026-01-02T03-04-06.006Z_pid123_abcd1235", From: thread.HumanHandle, To: []string{thread.HumanHandle},
		Thread: instruction.CaptureThread, Kind: format.KindTodo, Created: "2026-01-02T03:04:06Z"}, Body: "legacy open todo\n"}
	data, err := legacy.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), legacy.Header.ID+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	setOptionalEnv(t, envMe, "", false)
	stdout, stderr := captureOutput(t, func() error {
		return runInstruction([]string{"list", "--root", root, "--state", "open", "--json"})
	})
	var projections []instruction.Projection
	if err := json.Unmarshal([]byte(stdout), &projections); err != nil {
		t.Fatalf("stdout = %q, stderr = %q, err = %v", stdout, stderr, err)
	}
	if len(projections) != 1 || projections[0].Record.MessageID != input.EventID ||
		projections[0].Lifecycle.PromotionID == "" || projections[0].Lifecycle.PromotedAt == "" {
		t.Fatalf("open projections = %#v", projections)
	}
}

func TestInstructionListStateOpenReadsOwnerTerminalPromotion(t *testing.T) {
	t.Setenv(envClaudeSession, "")
	t.Setenv("CLAUDE_CODE_HOST_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	setOptionalEnv(t, envMe, "", false)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	input := writeInstructionCLICapture(t, root, "owner-terminal-open", "owner terminal order\n", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	_, stderr := captureOutput(t, func() error {
		return runInstruction([]string{"promote", "--me", "user", "--root", root, input.EventID, "--json"})
	})
	if stderr != "" {
		t.Fatalf("owner promote stderr = %q", stderr)
	}
	stdout, stderr := captureOutput(t, func() error {
		return runInstruction([]string{"list", "--root", root, "--state", "open", "--json"})
	})
	var projections []instruction.Projection
	if err := json.Unmarshal([]byte(stdout), &projections); err != nil {
		t.Fatalf("stdout = %q, stderr = %q, err = %v", stdout, stderr, err)
	}
	if len(projections) != 1 || projections[0].Record.MessageID != input.EventID || projections[0].Lifecycle.PromotionID == "" {
		t.Fatalf("owner-terminal open projections = %#v", projections)
	}
}

func TestInstructionListStateOpenRejectsActionOnUnpromotedCapture(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	input := writeInstructionCLICapture(t, root, "unpromoted-capture", "capture words must stay hidden\n", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	if err := fsq.EnsureAgentDirs(root, "lead"); err != nil {
		t.Fatal(err)
	}
	action := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "bad-action",
		From: "lead", To: []string{thread.HumanHandle}, Thread: instruction.CaptureThread,
		Kind: format.KindEvent, Priority: format.PriorityLow, Notify: format.NotifyPassive,
		Created: "2026-01-02T03:05:05Z", Refs: []string{input.EventID},
		Context: map[string]any{instruction.LifecycleContext: map[string]any{
			"schema": instruction.LifecycleSchema, "operation": instruction.ActionResolve, "actor": "lead",
			"channel": instruction.ChannelAgentSession, "instruction_id": input.EventID, "state": instruction.StateDone,
		}}}, Body: ""}
	data, err := action.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(fsq.AgentInboxNew(root, thread.HumanHandle), action.Header.ID+".md"),
		filepath.Join(fsq.AgentOutboxSent(root, "lead"), action.Header.ID+".md"),
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr := captureOutput(t, func() error {
		return runInstruction([]string{"list", "--root", root, "--state", "open", "--json"})
	})
	if strings.TrimSpace(stdout) != "[]" || stderr != "" {
		t.Fatalf("unpromoted capture became visible: stdout = %q, stderr = %q", stdout, stderr)
	}
}

func TestInstructionShowRefusesOwnerFlagFromSeat(t *testing.T) {
	t.Setenv(envMe, "worker")
	err := runInstruction([]string{"show", "--root", t.TempDir(), "--me", thread.HumanHandle, "2026-01-02T03-04-05.006Z_pid123_abcd1234", "--json"})
	if err == nil || GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), "refusing to act as reserved owner handle") {
		t.Fatalf("seat-pinned show error = %v", err)
	}
}

// The owner's base-root sender copy carries a bare handle. Only the queue
// holding the direct delivery can bind that handle to the intended recipient.
func TestInstructionAnswerVerifiesOnlyTheDirectRecipient(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "team")
	other := filepath.Join(base, "other")
	for _, q := range []string{base, root, other} {
		if err := fsq.EnsureRootDirs(q); err != nil {
			t.Fatal(err)
		}
		if err := fsq.EnsureAgentDirs(q, "reader"); err != nil {
			t.Fatal(err)
		}
	}
	if err := fsq.EnsureAgentDirs(base, thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	id := "2026-01-02T03-04-05.006Z_pid123_abcd1234"
	words := "Use the first option.\nKeep the original words.\n"
	msg := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id,
		From: thread.HumanHandle, To: []string{"reader"}, Thread: "options", Kind: format.KindAnswer,
		Created: "2026-01-02T03:04:05.006Z"}, Body: words}
	data, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	inbox := filepath.Join(fsq.AgentInboxNew(root, "reader"), id+".md")
	if err := os.WriteFile(inbox, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(base, thread.HumanHandle), id+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{root, other} {
		rootID, baseID := treeIdentityTokens(q, base)
		t.Setenv(envRoot, q)
		t.Setenv(envBaseRoot, base)
		t.Setenv(envRootID, rootID)
		t.Setenv(envBaseRootID, baseID)
		t.Setenv(envSession, filepath.Base(q))
		t.Setenv(envMe, "reader")
		var result error
		stdout, _ := captureOutput(t, func() error {
			result = runInstruction([]string{"answer", id, "--json"})
			return nil
		})
		if q == other {
			if result == nil || GetExitCode(result) != ExitActionRequired || stdout != "" {
				t.Fatalf("same handle in another queue got %q, %v", stdout, result)
			}
			continue
		}
		var out struct {
			Record       instruction.Record       `json:"record"`
			Verification instruction.Verification `json:"verification"`
			Permission   string                   `json:"permission_to_execute"`
		}
		if result != nil || json.Unmarshal([]byte(stdout), &out) != nil || out.Record.Words != words ||
			out.Record.ID != instruction.QualifiedID(base, id) || out.Verification.State != "missing_provenance" ||
			out.Verification.OwnerVerified || out.Permission != "not_granted" {
			t.Fatalf("answer = %q, error = %v", stdout, result)
		}
	}
	// Review regression: equivalent spellings of the sessionless root must
	// resolve a qualified ID and must not search one sender mailbox twice.
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(base, "reader"), id+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	setDoctorIdentityPin(t, base)
	t.Setenv(envRoot, base)
	t.Setenv(envBaseRoot, base+string(filepath.Separator))
	for _, ref := range []string{id, instruction.QualifiedID(base, id)} {
		_, _, err := captureEnvOutput(t, func() error {
			return runInstruction([]string{"answer", ref, "--json"})
		})
		if err != nil {
			t.Errorf("sessionless answer %q: %v", ref, err)
		}
	}

	if _, err := os.Stat(inbox); err != nil {
		t.Fatalf("lookup moved the message: %v", err)
	}
}

func TestInstructionListAcceptsBoardRoutePins(t *testing.T) {
	for _, name := range []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_HOST_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION",
		"AI_AGENT", "CODEX_THREAD_ID", "AMQ_PI_SESSION_ID", "AMQ_MANAGED_SESSION"} {
		setOptionalEnv(t, name, "", false)
	}
	setOptionalEnv(t, envMe, "", false)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	input := writeInstructionCLICapture(t, root, "board-pinned-open", "board pinned order\n", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	if _, stderr := captureOutput(t, func() error {
		return runInstruction([]string{"promote", "--me", "user", "--root", root, input.EventID, "--json"})
	}); stderr != "" {
		t.Fatalf("owner promote stderr = %q", stderr)
	}
	// amq-board pins every amq child: AM_ME is present but empty for an
	// unpinned owner terminal, and the managed root pins are set.
	setOptionalEnv(t, envMe, "", true)
	for _, name := range []string{"AM_ROOT", "AM_BASE_ROOT"} {
		t.Setenv(name, root)
	}
	for _, name := range []string{"AM_ROOT_ID", "AM_BASE_ROOT_ID"} {
		t.Setenv(name, "board-pinned-id")
	}
	list := func() (string, error) {
		var err error
		stdout, _ := captureOutput(t, func() error {
			err = runInstruction([]string{"list", "--root", root, "--ignore-session-pin", "--me", "user", "--state", "open", "--json"})
			return nil
		})
		return stdout, err
	}
	stdout, err := list()
	var projections []instruction.Projection
	if err != nil || json.Unmarshal([]byte(stdout), &projections) != nil || len(projections) != 1 {
		t.Fatalf("board-pinned owner list = %q, %v", stdout, err)
	}
	t.Setenv("CLAUDECODE", "1")
	if stdout, err := list(); err == nil || strings.Contains(stdout, "board pinned order") {
		t.Fatalf("agent-session list = %q, %v", stdout, err)
	}
}
