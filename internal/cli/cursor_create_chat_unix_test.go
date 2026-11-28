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
