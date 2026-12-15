package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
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
