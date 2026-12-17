package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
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

// Ask again never attempts a self-send for an owner-assigned instruction.
func TestOwnerInstructionAgainRefusesOwnerAssignee(t *testing.T) {
	q := board.AnswerRequest{Action: board.ActionInstructionAgain, ActionID: ownerSendTestID("A-232323232323"), Item: "capture-1", Expect: "promote-1"}
	_, reason := ownerInstructionActionSpec(q.Action).plan(board.Store{BaseRoot: t.TempDir()}, q, board.Model{InstructionsRead: true,
		Instructions: []board.OwnerInstruction{{ID: q.Item, State: instruction.StateOpen, CurrentID: q.Expect, Assignee: thread.HumanHandle, Words: "words"}}})
	if reason == "" {
		t.Fatal("owner-assigned Ask again was not refused")
	}
}

func TestOwnerInstructionImportedHistoryRefusesEveryAction(t *testing.T) {
	for _, action := range []string{board.ActionInstructionDone, board.ActionInstructionDrop, board.ActionInstructionAgain, board.ActionInstructionAccept} {
		state := instruction.StateOpen
		if action == board.ActionInstructionAccept {
			state = instruction.StateDeviated
		}
		q := board.AnswerRequest{Action: action, ActionID: ownerSendTestID("A-232323232323"), Item: "import-1", Expect: "import-1"}
		_, reason := ownerInstructionActionSpec(action).plan(board.Store{BaseRoot: t.TempDir()}, q, board.Model{InstructionsRead: true,
			Instructions: []board.OwnerInstruction{{ID: q.Item, State: state, CurrentID: q.Expect, Assignee: "worker", Words: "historical words",
				Imported: &instruction.ImportedLifecycle{Source: "example:source-1", ImportedAt: "2026-01-01T00:00:00Z"}}}})
		if reason != "imported history is read-only" {
			t.Fatalf("%s imported reason = %q", action, reason)
		}
	}
}

// The owner buttons reuse real resolve/send writes, while gated Drop creates no journal or lifecycle record.
func TestOwnerInstructionActionsRealCLI(t *testing.T) {
	fixture := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, true, "")
	root := fixture.store.BaseRoot
	const id = "capture-owner-actions-e2e"
	words := "Implement the owner request and report the result."
	created := time.Now().UTC()
	proof := instruction.Capture{Schema: instruction.CaptureSchema, Type: "terminal_prompt", CapturedAt: created.Format(time.RFC3339Nano),
		BodySHA256: instruction.Digest(words), Source: instruction.Source{Channel: instruction.ChannelTerminal,
			Harness: "pi", NativeSession: "session-1", Seat: "lead", RootNamespace: root,
			TargetID: "pi:lead", Instance: "instance-1", EventID: id, Method: "input.interactive"}}
	message := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id,
		From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: instruction.CaptureThread,
		Created: created.Format(time.RFC3339Nano), Kind: format.KindEvent,
		Context: map[string]any{instruction.CaptureContext: proof}}, Body: words}
	data, err := message.MarshalPreserveBody()
	if err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), id+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	promotedRaw := fixture.run("instruction", "promote", id, "--root", root, "--me", "lead", "--assignee", "worker", "--json")
	promoted, err := instructionLifecycleJSON(promotedRaw)
	if err != nil || promoted.State != instruction.StateOpen {
		t.Fatalf("promotion = %#v, %v", promoted, err)
	}

	env := fixture.env
	env.HasInstructionLifecycle = true
	read := (source.AMQ{}).Read(t.Context(), env)
	if !read.InstructionsRead || len(read.Instructions) != 1 || read.Instructions[0].CurrentID != promoted.CurrentID {
		t.Fatalf("source instructions = %#v, read=%v", read.Instructions, read.InstructionsRead)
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
	matches := func(context.Context) bool { return true }
	stale := board.AnswerRequest{Action: board.ActionInstructionDone, ActionID: ownerSendTestID("A-171717171717"), Item: id, Expect: "stale-current-id"}
	staleResult := submitOwnerInstructionAction(t.Context(), fixture.store, fixture.env, state, stale, matches)
	if staleResult.OK || !strings.Contains(staleResult.Reason, "update first") {
		t.Fatalf("stale done = %+v", staleResult)
	}
	if _, found, err := fixture.store.LookupOwnerAction(stale); err != nil || found {
		t.Fatalf("stale done wrote owner action: found=%v err=%v", found, err)
	}
	drop := board.AnswerRequest{Action: board.ActionInstructionDrop, ActionID: ownerSendTestID("A-181818181818"), Item: id, Expect: promoted.CurrentID}
	dropped := submitOwnerInstructionAction(t.Context(), fixture.store, fixture.env, state, drop, matches)
	if dropped.OK || dropped.Indeterminate || dropped.Reason != instruction.WithdrawnResolveWritesDisabledMessage {
		t.Fatalf("gated board drop = %+v", dropped)
	}
	if _, found, err := fixture.store.LookupOwnerAction(drop); err != nil || found {
		t.Fatalf("gated drop wrote owner action: found=%v err=%v", found, err)
	}

	again := board.AnswerRequest{Action: board.ActionInstructionAgain, ActionID: ownerSendTestID("A-191919191919"), Item: id, Expect: promoted.CurrentID}
	againResult := submitOwnerInstructionAction(t.Context(), fixture.store, fixture.env, state, again, matches)
	if !againResult.OK || againResult.ID == "" || againResult.Item != id || againResult.Recipient != "worker" {
		t.Fatalf("ask again = %+v", againResult)
	}
	againReplay := submitOwnerInstructionAction(t.Context(), fixture.store, fixture.env, state, again, matches)
	if !againReplay.OK || !againReplay.Replayed || againReplay.ID != againResult.ID {
		t.Fatalf("ask again replay = %+v", againReplay)
	}
	foundAgain := false
	for _, mailbox := range []string{"new", "cur"} {
		entries, err := os.ReadDir(filepath.Join(root, "agents", "worker", "inbox", mailbox))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			raw, err := os.ReadFile(filepath.Join(root, "agents", "worker", "inbox", mailbox, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			got, err := format.ParseMessage(raw)
			if err == nil && slices.Contains(got.Header.Refs, id) && got.Body == words+"\n" && got.Header.From == thread.HumanHandle {
				foundAgain = true
			}
		}
	}
	if !foundAgain {
		t.Fatal("ask again did not deliver the referenced owner words with the message-format newline")
	}

	done := board.AnswerRequest{Action: board.ActionInstructionDone, ActionID: ownerSendTestID("A-202020202020"), Item: id, Expect: promoted.CurrentID}
	doneResult := submitOwnerInstructionAction(t.Context(), fixture.store, fixture.env, state, done, matches)
	if !doneResult.OK || doneResult.ID == "" || doneResult.Item != id {
		t.Fatalf("done = %+v", doneResult)
	}
	replay := submitOwnerInstructionAction(t.Context(), fixture.store, fixture.env, state, done, matches)
	if !replay.OK || !replay.Replayed || replay.ID != doneResult.ID {
		t.Fatalf("done replay = %+v", replay)
	}
	beforeStale := boardOwnerTreeDigest(t, root)
	for _, tc := range []struct {
		action, id string
	}{{board.ActionInstructionDone, "A-212121212121"}, {board.ActionInstructionAgain, "A-222222222222"}} {
		q := board.AnswerRequest{Action: tc.action, ActionID: ownerSendTestID(tc.id), Item: id, Expect: promoted.CurrentID}
		result := submitOwnerInstructionAction(t.Context(), fixture.store, fixture.env, state, q, matches)
		if result.OK || result.Indeterminate || result.Reason != "instruction changed or is unavailable; refresh before acting" {
			t.Fatalf("live stale %s = %+v", tc.action, result)
		}
		if _, found, err := fixture.store.LookupOwnerAction(q); err != nil || found {
			t.Fatalf("live stale %s wrote owner action: found=%v err=%v", tc.action, found, err)
		}
	}
	if after := boardOwnerTreeDigest(t, root); after != beforeStale {
		t.Fatal("live stale actions changed the queue")
	}
	shownRaw := fixture.run("instruction", "show", id, "--root", root, "--me", "user", "--json")
	shown, err := instructionLifecycleJSON(shownRaw)
	if err != nil || shown.State != instruction.StateDone || shown.ResolutionID != doneResult.ID {
		t.Fatalf("done show = %#v, %v", shown, err)
	}
	// A pending Done answers indeterminate before any transient guard.
	pending := board.AnswerRequest{Action: board.ActionInstructionDone, ActionID: ownerSendTestID("A-242424242424"), Item: id, Expect: promoted.CurrentID}
	if _, found, err := fixture.store.ReserveOwnerAction(pending, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve pending done: found=%v err=%v", found, err)
	}
	degraded := state
	degraded.Input.Results = slices.Clone(state.Input.Results)
	for i := range degraded.Input.Results {
		if degraded.Input.Results[i].Name == "amq" {
			degraded.Input.Results[i].Result.Status = board.StatusDegraded
		}
	}
	if got := submitOwnerInstructionAction(t.Context(), fixture.store, fixture.env, degraded, pending, matches); !got.Indeterminate {
		t.Fatalf("pending done = %+v", got)
	}
}

func instructionLifecycleJSON(data []byte) (instruction.Lifecycle, error) {
	var report map[string]json.RawMessage
	if err := json.Unmarshal(data, &report); err != nil {
		return instruction.Lifecycle{}, err
	}
	var lifecycle instruction.Lifecycle
	err := json.Unmarshal(report["lifecycle"], &lifecycle)
	return lifecycle, err
}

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
	result := submitAnswer(t.Context(), fixture.store, fixture.env, state, q, func(context.Context) bool { return true })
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
	spec := ownerInstructionAcceptSpec()
	result := runOwnerActionWithExec(t.Context(), fixture.store, fixture.env, state, q, spec, fakeExec, func(context.Context) bool { return true })
	if !result.OK || result.ID != "accept-action-1" || result.Item != q.Item || result.DeviationID != q.Expect || result.Channel != instruction.ChannelOwnerTerminal {
		t.Fatalf("accept result = %+v", result)
	}
	replay := runOwnerActionWithExec(t.Context(), fixture.store, fixture.env, state, q, spec, fakeExec, func(context.Context) bool { return true })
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
	recovered := runOwnerActionWithExec(t.Context(), fixture.store, fixture.env, state, pending, spec, recoverExec, func(context.Context) bool { return true })
	if !recovered.OK || recovered.ID != "accept-before-crash" || recoveryCalls != 1 {
		t.Fatalf("recovered = %+v, calls = %d", recovered, recoveryCalls)
	}
	recoveredReplay := runOwnerActionWithExec(t.Context(), fixture.store, fixture.env, state, pending, spec, recoverExec, func(context.Context) bool { return true })
	if !recoveredReplay.OK || !recoveredReplay.Replayed || recoveryCalls != 1 {
		t.Fatalf("recovered replay = %+v, calls = %d", recoveredReplay, recoveryCalls)
	}

	refusedQ := q
	refusedQ.ActionID = ownerSendTestID("A-161616161616")
	refuseExec := func(context.Context, board.Env, string, []string, io.Reader) ([]byte, error) {
		return nil, exitcode.WithExitCode(exitcode.ExitError, errors.New("amq: conflict: refusal=repeat_accept"))
	}
	for _, wantReplay := range []bool{false, true} {
		refused := runOwnerActionWithExec(t.Context(), fixture.store, fixture.env, state, refusedQ, spec, refuseExec, func(context.Context) bool { return true })
		if refused.OK || refused.Indeterminate || refused.Replayed != wantReplay || !strings.HasSuffix(refused.Reason, "refusal=repeat_accept") {
			t.Fatalf("refused accept (replay=%v) = %+v", wantReplay, refused)
		}
	}

	unaccepted := q
	unaccepted.ActionID = ownerSendTestID("A-151515151515")
	if _, found, err := fixture.store.ReserveOwnerAction(unaccepted, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve unaccepted pending action: found=%v err=%v", found, err)
	}
	notAccepted := runOwnerActionWithExec(t.Context(), fixture.store, fixture.env, state, unaccepted, spec,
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

func TestOwnerInstructionSourceViewGateRealCLI(t *testing.T) {
	fixture := newAnswerFixture(t, buildAnswerCLI(t), "")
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
	result := submitAnswer(t.Context(), fixture.store, fixture.env, state, q, func(context.Context) bool { return true })
	if result.OK || result.Indeterminate || result.Reason != instruction.AcceptWritesDisabledMessage {
		t.Fatalf("gated real board acceptance = %+v", result)
	}
	if _, found, err := fixture.store.LookupOwnerAction(q); err != nil || found {
		t.Fatalf("gated real board acceptance wrote owner action: found=%v err=%v", found, err)
	}
	shownRaw := fixture.run("instruction", "show", id, "--root", root, "--me", "user", "--json")
	var shown mutation
	if err := json.Unmarshal(shownRaw, &shown); err != nil || shown.Lifecycle.AcceptedID != "" ||
		shown.Lifecycle.ResolutionID != deviated.Lifecycle.CurrentID || shown.Lifecycle.Reason != "Verified subset" {
		t.Fatalf("unchanged show = %#v, %v", shown, err)
	}
	// The copied command establishes owner identity and route, then stops at
	// the writer gate without changing the lifecycle.
	copyOut, copyErr := runPrintedCommand(t, acceptCopy, fixture.projectDir, filepath.Join(fixture.projectDir, "wrong-queue"), "", fixture.home)
	if copyErr == nil || !strings.Contains(string(copyOut), instruction.AcceptWritesDisabledMessage) || strings.Contains(string(copyOut), "--me is required") {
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
				!strings.Contains(outcome.result.Reason, "refusal="+tc.refusal) || strings.Contains(outcome.result.Reason, "amq:") {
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
