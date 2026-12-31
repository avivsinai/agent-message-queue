package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// A real Claude hook request accepts one ordinary board answer end to end.
func TestPermissionHookAppliesOrdinaryBoardAnswer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	store, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(binding.EnvPath, filepath.Join(store, "binding.json"))
	root := t.TempDir()
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_ME", "agent")
	if err := binding.WriteNamed(binding.Binding{Name: "proj", Root: root, Target: "claude:proj", Harness: "claude", NativeSession: "s-1", BoundAt: "2026-12-15T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	dir, err := dialog.DirFor("proj")
	if err != nil {
		t.Fatal(err)
	}
	input := map[string]any{"questions": []any{map[string]any{
		"question": "Which database?", "multiSelect": false,
		"options": []any{map[string]any{"label": "Postgres", "description": "relational"}, map[string]any{"label": "SQLite"}},
	}}}
	stdin, _ := json.Marshal(map[string]any{
		"session_id": "s-1", "hook_event_name": "PermissionRequest",
		"tool_name": "AskUserQuestion", "tool_input": input,
	})
	var out bytes.Buffer
	ended := make(chan struct{})
	go func() {
		claude.RunPermissionHook(strings.NewReader(string(stdin)), &out, make(chan struct{}), nil)
		close(ended)
	}()
	var req dialog.Request
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		open, err := dialog.Requests(dir)
		if err == nil && len(open) == 1 {
			req = open[0]
			break
		}
	}
	if req.ID == "" {
		t.Fatal("the hook opened no request")
	}
	items, _, err := board.OpenDialogs(dir, time.Now().UTC())
	if err != nil || len(items) != 1 || items[0].Digest == "" {
		t.Fatalf("OpenDialogs = %+v, %v; want one digest-bound request", items, err)
	}
	proof, _, err := dialog.ReadBoardBinding("proj")
	if err != nil {
		t.Fatal(err)
	}
	if err := dialog.WriteBoardAnswer(dir, dialog.BoardActionDigest(items[0].Digest, proof), dialog.Answer{ID: req.ID, Option: 2}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(4 * time.Second):
		t.Fatal("the hook did not end")
	}
	var got struct {
		HookSpecificOutput struct {
			Decision struct {
				Behavior     string         `json:"behavior"`
				Message      string         `json:"message"`
				UpdatedInput map[string]any `json:"updatedInput"`
			} `json:"decision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("hook output %q: %v", out.String(), err)
	}
	answers, _ := got.HookSpecificOutput.Decision.UpdatedInput["answers"].(map[string]any)
	if got.HookSpecificOutput.Decision.Behavior != "allow" || answers["Which database?"] != "SQLite" {
		t.Fatalf("decision = %s; want ordinary board choice SQLite", out.String())
	}
	resolved, ok, err := dialog.ReadResolved(dir, req.ID)
	if err != nil || !ok || resolved.Outcome != dialog.OutcomeAnswered || resolved.Label != "SQLite" || resolved.By != dialog.ByBoard {
		t.Fatalf("resolved = %+v, %t, %v; want SQLite by board", resolved, ok, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "answers", req.ID+".json")); err != nil {
		t.Fatalf("ordinary answer file missing: %v", err)
	}

	stdin, _ = json.Marshal(map[string]any{
		"session_id": "s-1", "hook_event_name": "PermissionRequest",
		"tool_name": "Bash", "tool_input": map[string]any{"command": "rm -rf node_modules"},
	})
	out.Reset()
	ended = make(chan struct{})
	go func() {
		claude.RunPermissionHook(strings.NewReader(string(stdin)), &out, make(chan struct{}), nil)
		close(ended)
	}()
	req = dialog.Request{}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		open, err := dialog.Requests(dir)
		if err == nil && len(open) == 1 {
			req = open[0]
			break
		}
	}
	if req.ID == "" || req.Kind != dialog.HistoryKindPermission {
		t.Fatal("the hook opened no permission request")
	}
	items, _, err = board.OpenDialogs(dir, time.Now().UTC())
	if err != nil || len(items) != 1 {
		t.Fatalf("OpenDialogs = %+v, %v; want one permission request", items, err)
	}
	proof, _, err = dialog.ReadBoardBinding("proj")
	if err != nil {
		t.Fatal(err)
	}
	if err := dialog.WriteBoardAnswer(dir, dialog.BoardActionDigest(items[0].Digest, proof), dialog.Answer{ID: req.ID, Option: 2}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(4 * time.Second):
		t.Fatal("the permission hook did not end")
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("permission hook output %q: %v", out.String(), err)
	}
	if got.HookSpecificOutput.Decision.Behavior != "deny" || got.HookSpecificOutput.Decision.Message != "Denied from owner board" {
		t.Fatalf("decision = %s; want denial named after the owner board", out.String())
	}
}

// The ordinary permission prompt of a launched Claude seat is one card from
// that seat. Its Deny is accepted once and reaches the hook, its Allow never.
func TestPermissionHookAppliesBoardDenyOfLaunchedSeat(t *testing.T) {
	for _, tc := range []struct {
		name, session string
		native        bool
	}{
		{name: "mailbox binding", session: "s-1"},
		{name: "mailbox and native bindings", session: "s-1", native: true},
		{name: "after clear", session: "s-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			base, bound := launchedSeat(t)
			t.Setenv("AM_ROOT", bound.Root)
			t.Setenv("AM_ME", bound.Handle)
			if err := binding.WriteNamed(bound); err != nil {
				t.Fatal(err)
			}
			if tc.native {
				if err := binding.WriteNamed(binding.Binding{Name: "alice-native", Root: bound.Root, Target: "claude:alice", Harness: "claude", NativeSession: tc.session, BoundAt: bound.BoundAt}); err != nil {
					t.Fatal(err)
				}
			}
			dir, err := dialog.DirFor(bound.Name)
			if err != nil {
				t.Fatal(err)
			}
			stdin, _ := json.Marshal(map[string]any{
				"session_id": tc.session, "hook_event_name": "PermissionRequest",
				"tool_name": "Bash", "tool_input": map[string]any{"command": "rm -rf node_modules"},
			})
			var out bytes.Buffer
			ended := make(chan struct{})
			go func() {
				claude.RunPermissionHook(strings.NewReader(string(stdin)), &out, make(chan struct{}), nil)
				close(ended)
			}()
			var req dialog.Request
			for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
				if open, err := dialog.Requests(dir); err == nil && len(open) == 1 {
					req = open[0]
					break
				}
			}
			if req.ID == "" {
				t.Fatal("the hook opened no request")
			}
			// A gated request of the same seat has its approval card only.
			gated := req
			gated.ID, gated.ApprovalRequest, gated.ToolCallID = dialog.NewID(), "g-0123456789abcdef0123456789abcdef", "call-2"
			if err := dialog.Open(dir, gated); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Add(10 * time.Minute)
			approvals := board.CanonicalToolApprovals([]actiongate.Request{{ID: gated.ApprovalRequest, ToolCallID: gated.ToolCallID, Actor: bound.Handle, Status: actiongate.Pending}})
			approvals[0].Route = &board.ToolApprovalRoute{}
			draw := func(markerOpened time.Time) board.Model {
				t.Helper()
				model := launchedSeatModel(base, &board.RosterDialog{State: "open", What: "Bash", OpenedAt: markerOpened.Format(time.RFC3339)}, now)
				board.AttachToolApprovals(&model, board.ReadToolApprovals(func(time.Time) ([]board.ToolApproval, error) { return approvals, nil }, now))
				if err := dialogCards(t.Context(), &model, now); err != nil {
					t.Fatal(err)
				}
				return model
			}
			model := draw(req.OpenedAt)
			cards := agentDialogs(model)
			if len(cards) != 1 || len(model.Inbox.Items) != 2 || cards[0].ID != "agent-dialog/"+req.ID || cards[0].From != "alice" || len(cards[0].Options) != 1 || cards[0].Options[0].Label != "Deny" {
				t.Fatalf("items = %+v; want one approval card and one Deny card from alice", model.Inbox.Items)
			}
			selected, ok := board.SelectDialog(model, cards[0].ID)
			if !ok || selected.ApprovalOption != "" {
				t.Fatalf("selected = %+v, %t; want an ordinary route without Allow", selected, ok)
			}
			if err := dialog.WriteBoardAnswer(dir, selected.Digest, dialog.Answer{ID: req.ID, Option: 1}, now); !errors.Is(err, dialog.ErrBoardApprovalRequired) {
				t.Fatalf("Allow = %v; want signed approval required", err)
			}
			// A binding file that changed after the draw refuses the press.
			changed := bound
			changed.BoundAt = "2027-01-01T00:00:00Z"
			if err := binding.WriteNamed(changed); err != nil {
				t.Fatal(err)
			}
			deny := dialog.Answer{ID: req.ID, Option: 2}
			if err := dialog.WriteBoardAnswer(dir, selected.Digest, deny, now); !errors.Is(err, dialog.ErrBoardDialogChanged) {
				t.Fatalf("Deny after a binding change = %v; want changed", err)
			}
			if err := binding.WriteNamed(bound); err != nil {
				t.Fatal(err)
			}
			if err := dialog.WriteBoardAnswer(dir, selected.Digest, deny, now); err != nil {
				t.Fatal(err)
			}
			if err := dialog.WriteBoardAnswer(dir, selected.Digest, deny, now); err == nil {
				t.Fatal("a second Deny was accepted")
			}
			select {
			case <-ended:
			case <-time.After(4 * time.Second):
				t.Fatal("the hook did not end")
			}
			if !strings.Contains(out.String(), `"behavior":"deny"`) || !strings.Contains(out.String(), "Denied from owner board") {
				t.Fatalf("decision = %s; want the owner board's denial", out.String())
			}
			// Review finding: the denied prompt came back as "waits on a
			// prompt" until its marker closed. A newer prompt still shows.
			if model := draw(req.OpenedAt); len(model.Inbox.Items) != 1 || model.Inbox.Items[0].Kind != "tool_approval" {
				t.Fatalf("items after Deny = %+v; want the approval card only", model.Inbox.Items)
			}
			if model := draw(req.OpenedAt.Add(time.Minute)); len(model.Inbox.Items) != 2 {
				t.Fatalf("items with a newer prompt = %+v; want the approval card and the seat's prompt", model.Inbox.Items)
			}
		})
	}
}
