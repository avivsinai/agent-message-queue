//go:build darwin || linux

package cli

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// (c) cursorArgsSelectChat: one row per rule, plus a passthrough row.
func TestCursorArgsSelectChat(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{"--model", "gpt-5"}, false},
		{[]string{"--resume"}, true},
		{[]string{"--resume", "abc"}, true},
		{[]string{"--continue"}, true},
		{[]string{"-p", "fix the bug"}, true},
		{[]string{"--list-models"}, true},
		{[]string{"-v"}, true},
		{[]string{"-h"}, true},
		{[]string{"resume"}, true},
		{[]string{"ls"}, true},
		{[]string{"create-chat"}, true},
		{[]string{"whoami"}, true},
		{[]string{"install-shell-integration"}, true},
		{[]string{"--", "--resume"}, false},
	} {
		if got := cursorArgsSelectChat(tc.args); got != tc.want {
			t.Errorf("cursorArgsSelectChat(%q) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

// (b) a failed create-chat leaves the command line unchanged and the
// sidecar on today's scan path.
func TestCoopExecCursorCreateChatFailureFallsBackToTodaysPath(t *testing.T) {
	oldRun := cursorCreateChatRun
	t.Cleanup(func() { cursorCreateChatRun = oldRun })
	cursorCreateChatRun = func(string, []string, string, time.Duration) (string, error) {
		return "", errors.New("exit status 1")
	}
	id, created, reason := cursorCreateChatForNaming("cursor-agent", nil, "/tmp/project", []string{})
	if created || id != "" || !strings.Contains(reason, "exit status 1") {
		t.Fatalf("create failure: id=%q created=%v reason=%q", id, created, reason)
	}
	if line := cursorCreatedChatFallbackLine(reason); !strings.Contains(line, "naming falls back to the chat store scan") {
		t.Fatalf("fallback line = %q", line)
	}
}

// Regression (live coop exec run, 2026-11-28): prepending the created chat's
// --resume before the naming decision made agentArgsPreventAutoNameFor see
// the launch's own resume flag, so the named-inject sidecar never spawned
// and the seat stayed unnamed. The naming decision must read the caller's
// arguments; the id is prepended after it.
func TestCoopExecCreatedChatNamesOnTheCallerArgs(t *testing.T) {
	oldRun := cursorCreateChatRun
	t.Cleanup(func() { cursorCreateChatRun = oldRun })
	cursorCreateChatRun = func(string, []string, string, time.Duration) (string, error) {
		return "6c1e8a58-2b3d-4f5a-9c1e-7d0b4a2f8e61", nil
	}
	// The caller passed no chat-selecting argument; a --resume here would
	// be the launch's own.
	createdChatID, fallback := cursorCreatedChatIDForNaming("cursor-agent", nil, "/tmp/project", []string{"--model", "gpt-5"})
	if createdChatID == "" || fallback != "" {
		t.Fatalf("created id=%q fallback=%q", createdChatID, fallback)
	}
	if cursorArgsSelectChat([]string{"--model", "gpt-5"}) {
		t.Fatal("the caller's args must stay chat-free for the naming decision")
	}
	got := cursorPrependCreatedChatID([]string{"--model", "gpt-5"}, createdChatID)
	want := []string{"--resume", "6c1e8a58-2b3d-4f5a-9c1e-7d0b4a2f8e61", "--model", "gpt-5"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("prepended args = %q, want %q", got, want)
	}
	if args := cursorPrependCreatedChatID([]string{"--model", "gpt-5"}, ""); len(args) != 2 || args[0] != "--model" || args[1] != "gpt-5" {
		t.Fatalf("no-id args = %q, want unchanged", args)
	}
}
