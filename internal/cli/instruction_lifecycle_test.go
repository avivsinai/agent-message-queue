package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type instructionCLIInput struct {
	EventID    string
	Words      string
	ObservedAt time.Time
}

func writeInstructionCLICapture(t *testing.T, root, id, words string, observed time.Time) instructionCLIInput {
	t.Helper()
	created := observed.UTC().Format(time.RFC3339Nano)
	proof := instruction.Capture{Schema: instruction.CaptureSchema, Type: "terminal_prompt", CapturedAt: created,
		BodySHA256: instruction.Digest(words), Source: instruction.Source{Channel: instruction.ChannelTerminal,
			Harness: "pi", NativeSession: "session-1", Seat: "lead", RootNamespace: root,
			TargetID: "pi:lead", Instance: "instance-1", EventID: id, Method: "input.interactive"}}
	message := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id,
		From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: instruction.CaptureThread,
		Created: created, Kind: format.KindEvent, Context: map[string]any{instruction.CaptureContext: proof}}, Body: words}
	data, err := message.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), id+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return instructionCLIInput{EventID: id, Words: words, ObservedAt: observed}
}

type instructionCLIResult struct {
	ActionID      string                   `json:"action_id"`
	Operation     string                   `json:"operation"`
	InstructionID string                   `json:"instruction_id"`
	Channel       string                   `json:"channel"`
	Record        instruction.Record       `json:"record"`
	Lifecycle     instruction.Lifecycle    `json:"lifecycle"`
	Verification  instruction.Verification `json:"verification"`
	Permission    string                   `json:"permission_to_execute"`
}

func TestInstructionLifecycleCLI(t *testing.T) {
	clearInstructionAgentMarkers(t)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	setOptionalEnv(t, envMe, "", false)
	input := writeInstructionCLICapture(t, root, "captured-owner-words", "complete this instruction\nkeep exact words\n",
		time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))

	call := func(args ...string) (instructionCLIResult, error) {
		t.Helper()
		var result instructionCLIResult
		stdout, stderr, err := captureEnvOutput(t, func() error { return runInstruction(args) })
		if stderr != "" {
			t.Fatalf("command %v stderr = %q", args, stderr)
		}
		if stdout == "" {
			return result, err
		}
		if decodeErr := json.Unmarshal([]byte(stdout), &result); decodeErr != nil {
			t.Fatalf("command %v output = %q: %v", args, stdout, decodeErr)
		}
		return result, err
	}

	shown, err := call("show", input.EventID, "--root", root, "--json", "--verify-owner")
	if err != nil || shown.Lifecycle.State != instruction.StateUnpromoted || !shown.Verification.OwnerVerified ||
		shown.Record.BodySHA256 != instruction.Digest(input.Words) || shown.Permission != "not_granted" {
		t.Fatalf("raw show = %#v, %v", shown, err)
	}

	t.Setenv("AM_ME", "lead")
	promoted, err := call("promote", "--root", root, "--assignee", "coder", input.EventID, "--json")
	if err != nil || promoted.Lifecycle.State != instruction.StateOpen || promoted.Lifecycle.Assignee != "coder" ||
		promoted.Record.Type != instruction.TypeInstruction || promoted.Record.Words != input.Words {
		t.Fatalf("promotion = %#v, %v", promoted, err)
	}
	if promoted.ActionID == "" || promoted.Lifecycle.CurrentID != promoted.ActionID {
		t.Fatalf("promotion link = %#v", promoted)
	}

	dropInput := writeInstructionCLICapture(t, root, "captured-owner-drop", "withdraw this instruction\n", input.ObservedAt.Add(time.Second))
	t.Setenv("AM_ME", "lead")
	dropPromotion, err := call("promote", "--root", root, dropInput.EventID, "--json")
	if err != nil {
		t.Fatalf("drop promotion = %v", err)
	}
	setOptionalEnv(t, envMe, "", false)
	dropped, err := call("resolve", "--root", root, "--state", "withdrawn", "--expected", dropPromotion.Lifecycle.CurrentID,
		dropInput.EventID, "--me", "user", "--json")
	if err != nil || dropped.Lifecycle.State != instruction.StateWithdrawn || dropped.Lifecycle.ResolutionID != dropped.ActionID {
		t.Fatalf("drop = %#v, %v", dropped, err)
	}
	dropShown, err := call("show", dropInput.EventID, "--root", root, "--json")
	if err != nil || dropShown.Lifecycle.State != instruction.StateWithdrawn || dropShown.Lifecycle.CurrentID != dropped.ActionID {
		t.Fatalf("drop show = %#v, %v", dropShown.Lifecycle, err)
	}

	t.Setenv("AM_ME", "other")
	if _, err := call("resolve", input.EventID, "--root", root, "--state", "done", "--expected", promoted.Lifecycle.CurrentID, "--json"); err == nil {
		t.Fatal("another agent resolved the instruction")
	}
	t.Setenv("AM_ME", "coder")
	deviated, err := call("resolve", "--root", root, "--state", "deviated", "--expected", promoted.Lifecycle.CurrentID, input.EventID,
		"--reason", "implemented the verified subset", "--json")
	if err != nil || deviated.Lifecycle.State != instruction.StateDeviated || deviated.Lifecycle.Reason != "implemented the verified subset" {
		t.Fatalf("deviation = %#v, %v", deviated, err)
	}

	if _, err := call("accept", input.EventID, "--root", root, "--expected", deviated.Lifecycle.CurrentID, "--json"); err == nil ||
		!strings.Contains(err.Error(), "instruction_id="+input.EventID) || !strings.Contains(err.Error(), "deviation_id="+deviated.Lifecycle.CurrentID) ||
		!strings.Contains(err.Error(), "channel="+instruction.ChannelAgentSession) || !strings.Contains(err.Error(), "refusal=agent_channel") {
		t.Fatalf("agent acceptance error = %v", err)
	}
	setOptionalEnv(t, envMe, "", false)
	accepted, err := call("accept", input.EventID, "--me", "user", "--root", root, "--expected", deviated.Lifecycle.CurrentID, "--json")
	if err != nil || accepted.Lifecycle.AcceptedID != accepted.ActionID || accepted.Lifecycle.CurrentID != accepted.ActionID ||
		accepted.Lifecycle.ResolutionID != deviated.Lifecycle.ResolutionID {
		t.Fatalf("acceptance = %#v, %v", accepted, err)
	}
	acceptedShow, err := call("show", input.EventID, "--root", root, "--json")
	if err != nil || acceptedShow.Lifecycle.AcceptedID != accepted.ActionID {
		t.Fatalf("accepted show = %#v, %v", acceptedShow.Lifecycle, err)
	}
	successor := writeInstructionCLICapture(t, root, "captured-successor", "replacement instruction\n", input.ObservedAt.Add(time.Second))
	t.Setenv("AM_ME", "lead")
	successorPromotion, err := call("promote", successor.EventID, "--root", root, "--json")
	if err != nil || successorPromotion.Lifecycle.Assignee != "lead" {
		t.Fatalf("default assignee = %#v, %v", successorPromotion, err)
	}

	setOptionalEnv(t, envMe, "", false)
	superseded, err := call("supersede", "--me", "user", "--root", root, "--expected", accepted.Lifecycle.CurrentID, input.EventID,
		"--body-sha256", shown.Record.BodySHA256, "--successor", successor.EventID, "--json")
	if err != nil || superseded.Lifecycle.State != instruction.StateSuperseded || superseded.Lifecycle.SuccessorID != successor.EventID ||
		superseded.Permission != "not_granted" {
		t.Fatalf("supersession = %#v, %v", superseded, err)
	}
	final, err := call("show", input.EventID, "--root", root, "--json")
	if err != nil || !reflect.DeepEqual(final.Lifecycle, superseded.Lifecycle) || final.Lifecycle.AcceptedID != accepted.ActionID || final.Record.Words != input.Words {
		t.Fatalf("final show = %#v, %v", final, err)
	}
}

func TestInstructionOwnerMutationRequiresIdentityAndPlainTerminal(t *testing.T) {
	root := t.TempDir()
	setOptionalEnv(t, envMe, "", false)
	t.Setenv(envClaudeSession, "")
	t.Setenv("CLAUDE_CODE_HOST_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	if err := runInstruction([]string{"resolve", "id", "--root", root, "--state", "done", "--expected", "current", "--json"}); err == nil || !strings.Contains(err.Error(), "--me is required") {
		t.Fatalf("missing identity error = %v", err)
	}
	t.Setenv("AM_ME", "coder")
	if err := runInstruction([]string{"promote", "id", "--me", "user", "--root", root, "--json"}); err == nil || !strings.Contains(err.Error(), "unpinned owner terminal") {
		t.Fatalf("owner pin override error = %v", err)
	}
	t.Setenv("AM_ME", "user")
	for _, name := range []string{envClaudeSession, "CLAUDE_CODE_HOST_SESSION_ID", "CODEX_THREAD_ID"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(envClaudeSession, "")
			t.Setenv("CLAUDE_CODE_HOST_SESSION_ID", "")
			t.Setenv("CODEX_THREAD_ID", "")
			t.Setenv(name, "session-in-agent")
			if err := runInstruction([]string{"supersede", "old", "--root", root, "--expected", "current", "--body-sha256", strings.Repeat("a", 64), "--successor", "new", "--json"}); err == nil || !strings.Contains(err.Error(), "outside an agent session") {
				t.Fatalf("agent-session owner error = %v", err)
			}
		})
	}
}

func TestInstructionOwnerProofUsesResolvedSessionRoot(t *testing.T) {
	t.Run("non-owner seat keeps main behavior", func(t *testing.T) {
		clearSendMailboxTestEnv(t)
		root := t.TempDir()
		configureSendTestRoot(t, root, "lead", "coder", thread.HumanHandle)
		input := writeInstructionCLICapture(t, root, "captured-lead-seat", "complete the lead instruction\n", time.Now().UTC())
		t.Setenv(envClaudeSession, "agent-session")
		stdout, stderr, err := captureEnvOutput(t, func() error {
			return runInstruction([]string{"promote", input.EventID, "--root", root, "--me", "lead", "--assignee", "coder", "--json"})
		})
		if err != nil || stderr != "" {
			t.Fatalf("non-owner promotion error = %v, stderr=%s", err, stderr)
		}
		var result instructionMutationResult
		if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.ActionID == "" {
			t.Fatalf("non-owner promotion output = %s, err=%v", stdout, err)
		}
	})
	setup := func(t *testing.T) (string, string, string, instructionCLIInput) {
		clearSendMailboxTestEnv(t)
		base := t.TempDir()
		configureSendTestRoot(t, base, thread.HumanHandle)
		source := filepath.Join(base, "s1")
		if err := fsq.EnsureRootDirs(source); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(base, "s2")
		configureSendTestRoot(t, target, thread.HumanHandle)
		input := writeInstructionCLICapture(t, target, "captured-resolved-root", "complete the resolved-root instruction\n", time.Now().UTC())
		return base, source, target, input
	}
	t.Run("session pin refuses sibling", func(t *testing.T) {
		base, source, target, input := setup(t)
		pinSendSessionForTest(t, base, source, "s1")
		t.Setenv(envMe, thread.HumanHandle)
		before := snapshotTreeDigest(t, target)
		stdout, _, err := captureEnvOutput(t, func() error {
			return runInstruction([]string{"promote", input.EventID, "--session", "s2", "--json"})
		})
		if err == nil || GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), "does not match AM_ROOT") {
			t.Fatalf("sibling promotion error = %v (exit %d), stdout=%s", err, GetExitCode(err), stdout)
		}
		if after := snapshotTreeDigest(t, target); after != before {
			t.Fatalf("sibling promotion changed the target: before=%s after=%s", before, after)
		}
	})
	t.Run("base pin permits direct child", func(t *testing.T) {
		base, _, target, input := setup(t)
		setDoctorIdentityPin(t, base)
		t.Setenv(envRoot, base)
		t.Setenv(envMe, thread.HumanHandle)
		stdout, stderr, err := captureEnvOutput(t, func() error {
			return runInstruction([]string{"promote", input.EventID, "--session", "s2", "--json"})
		})
		if err != nil || stderr != "" {
			t.Fatalf("direct-child promotion error = %v, stderr=%s", err, stderr)
		}
		var result instructionMutationResult
		if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.ActionID == "" {
			t.Fatalf("direct-child promotion output = %s, err=%v", stdout, err)
		}
		if result.Record.Namespace != target {
			t.Fatalf("promotion root = %q, want %q", result.Record.Namespace, target)
		}
	})
}

func TestInstructionContextKeysAreReservedInSendAndReply(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := t.TempDir()
	if err := runInit([]string{"--root", root, "--agents", "coder,user"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ME", "coder")
	reserved := []string{"instruction_lifecycle", "OWNER_INPUT", "Owner_Import", "Owner_Relay"}
	for _, key := range reserved {
		err := runSend([]string{"--root", root, "--me", "coder", "--to", "user", "--body", "text", "--context", `{"` + key + `":{}}`})
		if err == nil || !strings.Contains(err.Error(), "reserved for amq instruction") {
			t.Fatalf("send context %s error = %v", key, err)
		}
	}
	if err := runSend([]string{"--root", root, "--me", "coder", "--to", "user", "--body", "text", "--context", `{"pictures":[]}`}); err == nil || !strings.Contains(err.Error(), "reserved for --picture") {
		t.Fatalf("picture context error = %v", err)
	}
	original := runSendJSONForTest(t, "--root", root, "--me", "coder", "--to", "user", "--kind", "question", "--body", "Choose", "--json")
	if err := runReply([]string{"--root", root, "--me", "coder", "--id", original["id"].(string), "--body", "answer", "--context", `{"pictures":[]}`}); err == nil || !strings.Contains(err.Error(), "reserved for --picture") {
		t.Fatalf("reply picture context error = %v", err)
	}
	for _, key := range reserved {
		err := runReply([]string{"--root", root, "--me", "coder", "--id", original["id"].(string), "--body", "answer", "--context", `{"` + key + `":{}}`})
		if err == nil || !strings.Contains(err.Error(), "reserved for amq instruction") {
			t.Fatalf("reply context %s error = %v", key, err)
		}
	}
	// An agent could state that the owner approved its own message.
	for _, key := range []string{"owner_proof", "Owner_Proof"} {
		context := `{"` + key + `":{"surface":"board","proof":"passkey"}}`
		if err := runSend([]string{"--root", root, "--me", "coder", "--to", "user", "--body", "text", "--context", context}); err == nil || !strings.Contains(err.Error(), "reserved for the owner") {
			t.Fatalf("send context %s error = %v", key, err)
		}
		if err := runReply([]string{"--root", root, "--me", "coder", "--id", original["id"].(string), "--body", "answer", "--context", context}); err == nil || !strings.Contains(err.Error(), "reserved for the owner") {
			t.Fatalf("reply context %s error = %v", key, err)
		}
	}
}

func TestInstructionResolveRejectsMissingDeviationReason(t *testing.T) {
	t.Setenv("AM_ME", "coder")
	args := []string{"resolve", "instruction-id", "--root", t.TempDir(), "--state", "deviated", "--expected", "current-id", "--json"}
	if err := runInstruction(args); err == nil {
		t.Fatal("deviated resolution accepted no reason")
	}
}
