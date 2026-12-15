package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	items, err := board.OpenDialogs(dir, time.Now().UTC())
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
	items, err = board.OpenDialogs(dir, time.Now().UTC())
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
