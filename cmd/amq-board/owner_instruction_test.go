package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func instructionAcceptState(t *testing.T, fixture *answerFixture, row board.OwnerInstruction) board.Snapshot {
	t.Helper()
	state, err := fixture.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for i := range state.Input.Results {
		if state.Input.Results[i].Name == "amq" {
			state.Input.Results[i].Result.InstructionsRead = true
			state.Input.Results[i].Result.Instructions = []board.OwnerInstruction{row}
		}
	}
	return state
}

// Accept routes stay read-only until released readers understand the new records.
func TestOwnerInstructionAcceptWriterWaitsForReaders(t *testing.T) {
	fixture := newAnswerFixture(t, buildAnswerCLI(t), "")
	state := instructionAcceptState(t, fixture, board.OwnerInstruction{ID: "capture-1", Type: instruction.TypeInstruction,
		State: instruction.StateDeviated, CurrentID: "deviation-1", Reason: "Verified subset"})
	q := board.AnswerRequest{Action: board.ActionInstructionAccept, ActionID: ownerSendTestID("A-171717171717"), Item: "capture-1", Expect: "deviation-1"}
	result := submitOwnerInstructionAccept(t.Context(), fixture.store, fixture.env, state, q, func(context.Context) bool { return true })
	if result.OK || result.Indeterminate || result.Reason != instruction.AcceptWritesDisabledMessage {
		t.Fatalf("gated board acceptance = %+v", result)
	}
	if _, found, err := fixture.store.LookupOwnerAction(q); err != nil || found {
		t.Fatalf("gated board acceptance wrote owner action: found=%v err=%v", found, err)
	}
}

func TestOwnerInstructionAcceptJournalAndRecovery(t *testing.T) {
	fixture := newAnswerFixture(t, buildAnswerCLI(t), "")
	state := instructionAcceptState(t, fixture, board.OwnerInstruction{ID: "capture-1", Type: instruction.TypeInstruction,
		State: instruction.StateDeviated, CurrentID: "deviation-1", AcceptedID: "", Reason: "Verified subset"})
	q := board.AnswerRequest{Action: board.ActionInstructionAccept, ActionID: ownerSendTestID("A-121212121212"), Item: "capture-1", Expect: "deviation-1"}
	calls := 0
	fakeExec := func(_ context.Context, _ board.Env, _ string, argv []string, _ io.Reader) ([]byte, error) {
		calls++
		want := []string{"amq", "instruction", "accept", "capture-1", "--expected", "deviation-1", "--me", "user", "--json"}
		if !slices.Equal(argv, want) {
			t.Fatalf("argv = %v, want %v", argv, want)
		}
		return json.Marshal(map[string]any{
			"action_id": "accept-action-1", "operation": instruction.ActionAccept, "instruction_id": "capture-1", "channel": instruction.ChannelOwnerTerminal,
			"record":    map[string]any{"message_id": "capture-1"},
			"lifecycle": map[string]any{"state": instruction.StateDeviated, "resolution_id": "deviation-1", "accepted_id": "accept-action-1"},
		})
	}
	result := runOwnerActionWithExec(t.Context(), fixture.store, fixture.env, state, q, ownerInstructionAcceptSpec(), fakeExec, func(context.Context) bool { return true })
	if !result.OK || result.ID != "accept-action-1" || result.Item != q.Item || result.DeviationID != q.Expect || result.Channel != instruction.ChannelOwnerTerminal {
		t.Fatalf("accept result = %+v", result)
	}
	replay := runOwnerActionWithExec(t.Context(), fixture.store, fixture.env, state, q, ownerInstructionAcceptSpec(), fakeExec, func(context.Context) bool { return true })
	if !replay.OK || !replay.Replayed || calls != 1 {
		t.Fatalf("replay = %+v, calls = %d", replay, calls)
	}

	pending := q
	pending.ActionID = ownerSendTestID("A-131313131313")
	if _, found, err := fixture.store.ReserveOwnerAction(pending, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve pending accept: found=%v err=%v", found, err)
	}
	recoveryCalls := 0
	recoverExec := func(_ context.Context, _ board.Env, _ string, argv []string, _ io.Reader) ([]byte, error) {
		recoveryCalls++
		want := []string{"amq", "instruction", "show", "capture-1", "--me", "user", "--json"}
		if !slices.Equal(argv, want) {
			t.Fatalf("recovery argv = %v, want %v", argv, want)
		}
		return json.Marshal(map[string]any{
			"record":    map[string]any{"message_id": "capture-1"},
			"lifecycle": map[string]any{"state": instruction.StateDeviated, "resolution_id": "deviation-1", "accepted_id": "accept-before-crash"},
		})
	}
	recovered := runOwnerActionWithExec(t.Context(), fixture.store, fixture.env, state, pending, ownerInstructionAcceptSpec(), recoverExec, func(context.Context) bool { return true })
	if !recovered.OK || recovered.ID != "accept-before-crash" || recoveryCalls != 1 {
		t.Fatalf("recovered = %+v, calls = %d", recovered, recoveryCalls)
	}
	recoveredReplay := runOwnerActionWithExec(t.Context(), fixture.store, fixture.env, state, pending, ownerInstructionAcceptSpec(), recoverExec, func(context.Context) bool { return true })
	if !recoveredReplay.OK || !recoveredReplay.Replayed || recoveryCalls != 1 {
		t.Fatalf("recovered replay = %+v, calls = %d", recoveredReplay, recoveryCalls)
	}

	refusedQ := q
	refusedQ.ActionID = ownerSendTestID("A-161616161616")
	refuseExec := func(context.Context, board.Env, string, []string, io.Reader) ([]byte, error) {
		return nil, exitcode.WithExitCode(exitcode.ExitError, errors.New("amq: conflict: refusal=repeat_accept"))
	}
	for _, wantReplay := range []bool{false, true} {
		refused := runOwnerActionWithExec(t.Context(), fixture.store, fixture.env, state, refusedQ, ownerInstructionAcceptSpec(), refuseExec, func(context.Context) bool { return true })
		if refused.OK || refused.Indeterminate || refused.Replayed != wantReplay || !strings.HasSuffix(refused.Reason, "refusal=repeat_accept") {
			t.Fatalf("refused accept (replay=%v) = %+v", wantReplay, refused)
		}
	}

	unaccepted := q
	unaccepted.ActionID = ownerSendTestID("A-151515151515")
	if _, found, err := fixture.store.ReserveOwnerAction(unaccepted, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve unaccepted pending action: found=%v err=%v", found, err)
	}
	notAccepted := runOwnerActionWithExec(t.Context(), fixture.store, fixture.env, state, unaccepted, ownerInstructionAcceptSpec(),
		func(_ context.Context, _ board.Env, _ string, argv []string, _ io.Reader) ([]byte, error) {
			if slices.Contains(argv, "accept") {
				t.Fatal("pending recovery blindly retried accept")
			}
			return json.Marshal(map[string]any{"record": map[string]any{"message_id": "capture-1"},
				"lifecycle": map[string]any{"state": instruction.StateDeviated, "resolution_id": "deviation-1"}})
		}, func(context.Context) bool { return true })
	if !notAccepted.Indeterminate || notAccepted.OK ||
		!strings.Contains(notAccepted.CheckThread, "amq instruction show capture-1 --me user --json") ||
		strings.Contains(notAccepted.CheckThread, "owner-instructions --include-body") {
		t.Fatalf("unaccepted recovery = %+v", notAccepted)
	}
}

func buildAcceptAnswerCLI(t *testing.T) string {
	t.Helper()
	sourcePath, err := filepath.Abs(filepath.Join("..", "amq", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	source = bytes.Replace(source, []byte("\"github.com/avivsinai/agent-message-queue/internal/cli\""),
		[]byte("\"github.com/avivsinai/agent-message-queue/internal/cli\"\n\t\"github.com/avivsinai/agent-message-queue/internal/instruction\""), 1)
	source = bytes.Replace(source, []byte("err := cli.Run"), []byte("instruction.AcceptWritesEnabled = true\n\terr := cli.Run"), 1)
	dir := t.TempDir()
	replacement := filepath.Join(dir, "main.go")
	if err := os.WriteFile(replacement, source, 0o600); err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{sourcePath: replacement}})
	if err != nil {
		t.Fatal(err)
	}
	overlayPath := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayPath, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "amq")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	cmd := exec.Command("go", "build", "-overlay", overlayPath, "-o", exe, "../amq")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build accept-enabled CLI: %v: %s", err, output)
	}
	return exe
}

func TestOwnerInstructionSourceViewAcceptRealCLI(t *testing.T) {
	cli := buildAcceptAnswerCLI(t)
	t.Setenv("PATH", filepath.Dir(cli)+string(os.PathListSeparator)+os.Getenv("PATH"))
	fixture := newAnswerFixture(t, cli, "")
	root := fixture.store.BaseRoot
	const id = "capture-owner-accept-e2e"
	words := "Implement the verified subset and report the difference.\n"
	created := time.Now().UTC()
	proof := instruction.Capture{Schema: instruction.CaptureSchema, Type: "terminal_prompt", CapturedAt: created.Format(time.RFC3339Nano),
		BodySHA256: instruction.Digest(words), Source: instruction.Source{Channel: instruction.ChannelTerminal,
			Harness: "pi", NativeSession: "session-1", Seat: "lead", RootNamespace: root,
			TargetID: "pi:lead", Instance: "instance-1", EventID: id, Method: "input.interactive"}}
	message := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id,
		From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: instruction.CaptureThread,
		Created: created.Format(time.RFC3339Nano), Kind: format.KindEvent,
		Context: map[string]any{instruction.CaptureContext: proof}}, Body: words}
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
	type mutation struct {
		Lifecycle instruction.Lifecycle `json:"lifecycle"`
	}
	promotedRaw := fixture.run("instruction", "promote", id, "--root", root, "--me", "lead", "--assignee", "coder", "--json")
	var promoted mutation
	if err := json.Unmarshal(promotedRaw, &promoted); err != nil {
		t.Fatal(err)
	}
	deviatedRaw := fixture.run("instruction", "resolve", id, "--root", root, "--me", "coder", "--state", "deviated",
		"--expected", promoted.Lifecycle.CurrentID, "--reason", "Verified subset", "--json")
	var deviated mutation
	if err := json.Unmarshal(deviatedRaw, &deviated); err != nil || deviated.Lifecycle.State != instruction.StateDeviated {
		t.Fatalf("deviation = %#v, %v", deviated, err)
	}

	env := fixture.env
	env.HasInstructionLifecycle = true
	read := (source.AMQ{}).Read(t.Context(), env)
	if !read.InstructionsRead || len(read.Instructions) != 1 || read.Instructions[0].ID != id ||
		read.Instructions[0].State != instruction.StateDeviated || read.Instructions[0].CurrentID != deviated.Lifecycle.CurrentID {
		t.Fatalf("source instructions = %#v, read = %v", read.Instructions, read.InstructionsRead)
	}
	state, err := fixture.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for i := range state.Input.Results {
		if state.Input.Results[i].Name == "amq" {
			state.Input.Results[i].Result = read
		}
	}
	projection := state.ProjectFresh(board.DefaultConfig(), fixture.env.Now(), "test", fixture.store.Freshness())
	view, err := board.SelectView(t.Context(), "instructions", state, &projection, false)
	if err != nil {
		t.Fatal(err)
	}
	fields := view.JSONFields(projection)
	rows, ok := fields["instructions"].([]board.OwnerInstruction)
	if !ok || len(rows) != 1 || rows[0].CurrentID != deviated.Lifecycle.CurrentID || rows[0].AcceptedID != "" {
		t.Fatalf("view rows = %#v", fields["instructions"])
	}

	var text strings.Builder
	if err := board.WriteViewText(&text, projection, "instructions"); err != nil {
		t.Fatal(err)
	}
	acceptCopy := ""
	for _, line := range strings.Split(text.String(), "\n") {
		if strings.Contains(line, "amq instruction accept") {
			acceptCopy = strings.TrimSpace(line)
		}
	}
	if acceptCopy == "" {
		t.Fatal("owner instruction text omitted its accept command")
	}

	q := board.AnswerRequest{Action: board.ActionInstructionAccept, ActionID: ownerSendTestID("A-141414141414"),
		Item: rows[0].ID, Expect: rows[0].CurrentID}
	result := runOwnerAction(t.Context(), fixture.store, fixture.env, state, q, ownerInstructionAcceptSpec(), func(context.Context) bool { return true })
	if !result.OK || result.ID == "" || result.DeviationID != deviated.Lifecycle.CurrentID || result.Channel != instruction.ChannelOwnerTerminal {
		t.Fatalf("real board acceptance = %+v", result)
	}
	shownRaw := fixture.run("instruction", "show", id, "--root", root, "--me", "user", "--json")
	var shown mutation
	if err := json.Unmarshal(shownRaw, &shown); err != nil || shown.Lifecycle.AcceptedID != result.ID ||
		shown.Lifecycle.ResolutionID != deviated.Lifecycle.CurrentID || shown.Lifecycle.Reason != "Verified subset" {
		t.Fatalf("accepted show = %#v, %v", shown, err)
	}
	// The copied owner-terminal command must establish its own identity and
	// project route with AM_ME unset. It now reaches the lifecycle and reports
	// the existing acceptance rather than failing before command dispatch.
	copyOut, copyErr := runPrintedCommandWithCLI(t, cli, acceptCopy, fixture.projectDir, filepath.Join(fixture.projectDir, "wrong-queue"), "", fixture.home)
	if copyErr == nil || !strings.Contains(string(copyOut), "repeat_accept") || strings.Contains(string(copyOut), "--me is required") {
		t.Fatalf("copied accept command: error=%v output=%s command=%s", copyErr, copyOut, acceptCopy)
	}
}

func TestOwnerInstructionAcceptCLIRefusalsAreTerminal(t *testing.T) {
	q := board.AnswerRequest{Action: board.ActionInstructionAccept, ActionID: "A-00000000-000000000000", Item: "capture-1", Expect: "deviation-1"}
	for _, tc := range []struct {
		name, refusal string
		code          int
	}{
		{name: "stale", refusal: "stale_expected_id", code: exitcode.ExitError},
		{name: "repeat", refusal: "repeat_accept", code: exitcode.ExitError},
		{name: "owner proof", refusal: "cli_refusal", code: exitcode.ExitContextMismatch},
		{name: "timeout", refusal: "", code: exitcode.ExitTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmdErr := exitcode.WithExitCode(tc.code, errors.New("amq: instruction accept refused"))
			if tc.code == exitcode.ExitError {
				cmdErr = exitcode.WithExitCode(tc.code, errors.New("amq: conflict: refusal="+tc.refusal))
			}
			outcome := interpretOwnerInstructionAccept(q, nil, cmdErr)
			if tc.refusal == "" {
				if outcome.commit || !outcome.result.Indeterminate {
					t.Fatalf("unproven CLI failure outcome = %+v", outcome)
				}
				return
			}
			if !outcome.commit || !outcome.terminal || outcome.state != board.OwnerActionRefused || outcome.result.Indeterminate ||
				!strings.Contains(outcome.result.Reason, "refusal="+tc.refusal) {
				t.Fatalf("CLI refusal outcome = %+v", outcome)
			}
		})
	}
}

func TestOwnerInstructionAcceptRefusesStaleAndOpenRows(t *testing.T) {
	spec := ownerInstructionAcceptSpec()
	for _, tc := range []struct {
		name, state, current, accepted, want string
	}{
		{name: "open", state: instruction.StateOpen, current: "deviation-1", want: "refusal=not_deviated"},
		{name: "repeat", state: instruction.StateDeviated, current: "deviation-1", accepted: "accept-1", want: "refusal=repeat_accept"},
		{name: "stale", state: instruction.StateDeviated, current: "deviation-2", want: "refusal=stale_expected_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := board.AnswerRequest{Action: board.ActionInstructionAccept, ActionID: "A-00000000-000000000000", Item: "capture-1", Expect: "deviation-1"}
			model := board.Model{InstructionsRead: true, Instructions: []board.OwnerInstruction{{ID: q.Item, State: tc.state, CurrentID: tc.current, AcceptedID: tc.accepted}}}
			_, reason := spec.plan(board.Store{BaseRoot: t.TempDir()}, q, model)
			if !strings.Contains(reason, tc.want) || !strings.Contains(reason, "instruction_id=capture-1") ||
				!strings.Contains(reason, "deviation_id=deviation-1") || !strings.Contains(reason, "channel=owner_terminal") {
				t.Fatalf("reason = %q", reason)
			}
		})
	}
}
