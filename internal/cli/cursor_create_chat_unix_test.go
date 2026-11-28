//go:build darwin || linux

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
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

// Regression (review of the first umee round, 2026-11-28, run.sh log): with
// naming off the chat was still created and a --resume added. At the exec
// boundary: a failed create-chat attempt leaves the exec'd command line
// byte-equal to the caller's and the sidecar on today's scan path.
func TestCoopExecCursorCreateChatFailureLeavesTheCallerArgv(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	putBareCommandOnPATH(t, "cursor-agent")

	sentinel := errors.New("exec sentinel")
	var gotArgv []string
	oldExec := coopExecProcess
	coopExecProcess = func(_ string, argv []string, _ []string) error {
		gotArgv = append([]string{}, argv...)
		return sentinel
	}
	t.Cleanup(func() { coopExecProcess = oldExec })

	var createChatCalls int
	oldRun := cursorCreateChatRun
	t.Cleanup(func() { cursorCreateChatRun = oldRun })
	cursorCreateChatRun = func(string, []string, string, time.Duration) (string, error) {
		createChatCalls++
		return "", errors.New("exit status 1")
	}
	var injectCalls int
	oldInjector := startCoopNamedTUIInjector
	t.Cleanup(func() { startCoopNamedTUIInjector = oldInjector })
	startCoopNamedTUIInjector = func(string, string, string, string, string, time.Time, string) error {
		injectCalls++
		return nil
	}

	stdout, _, err := captureEnvOutput(t, func() error {
		return runCoopExec([]string{
			"--root", root,
			"--me", "cursor1",
			"--no-wake",
			"cursor-agent",
		})
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("coop exec error = %v, want sentinel", err)
	}
	_ = stdout
	if len(gotArgv) != 1 || gotArgv[0] != "cursor-agent" {
		t.Fatalf("exec'd argv = %#v, want byte-equal [cursor-agent]", gotArgv)
	}
	if createChatCalls != 1 {
		t.Fatalf("create-chat calls = %d, want 1 attempt", createChatCalls)
	}
	if injectCalls != 1 {
		t.Fatalf("sidecar starts = %d, want 1 on the scan path", injectCalls)
	}
}

// The GO path at the exec boundary: the created id reaches the sidecar and
// the exec'd command line opens that chat first.
func TestCoopExecCreatedChatNamesThroughTheSidecar(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	putBareCommandOnPATH(t, "cursor-agent")

	sentinel := errors.New("exec sentinel")
	var gotArgv []string
	oldExec := coopExecProcess
	coopExecProcess = func(_ string, argv []string, _ []string) error {
		gotArgv = append([]string{}, argv...)
		return sentinel
	}
	t.Cleanup(func() { coopExecProcess = oldExec })

	const createdID = "6c1e8a58-2b3d-4f5a-9c1e-7d0b4a2f8e61"
	oldRun := cursorCreateChatRun
	t.Cleanup(func() { cursorCreateChatRun = oldRun })
	cursorCreateChatRun = func(string, []string, string, time.Duration) (string, error) {
		return createdID, nil
	}
	var injectCalls int
	var gotCreatedChatID string
	oldInjector := startCoopNamedTUIInjector
	t.Cleanup(func() { startCoopNamedTUIInjector = oldInjector })
	startCoopNamedTUIInjector = func(_, _, _, _, _ string, _ time.Time, createdChatID string) error {
		injectCalls++
		gotCreatedChatID = createdChatID
		return nil
	}

	_, _, err := captureEnvOutput(t, func() error {
		return runCoopExec([]string{
			"--root", root,
			"--me", "cursor1",
			"--no-wake",
			"cursor-agent",
			"--model", "gpt-5",
		})
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("coop exec error = %v, want sentinel", err)
	}
	wantArgv := []string{"cursor-agent", "--resume", createdID, "--model", "gpt-5"}
	if !reflect.DeepEqual(gotArgv, wantArgv) {
		t.Fatalf("exec'd argv = %#v, want %#v", gotArgv, wantArgv)
	}
	if injectCalls != 1 || gotCreatedChatID != createdID {
		t.Fatalf("sidecar starts = %d with createdChatID %q, want 1 with %q", injectCalls, gotCreatedChatID, createdID)
	}
}

// Regression (review of the first umee round, 2026-11-28, run.sh log): with
// naming off the chat was still created and a --resume added; at the exec
// boundary, with naming off, nothing is created and the command line the
// exec receives is byte-equal to the caller's.
func TestCoopExecNamingOffCreatesNoCursorChat(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	putBareCommandOnPATH(t, "cursor-agent")

	sentinel := errors.New("exec sentinel")
	var gotArgv []string
	oldExec := coopExecProcess
	coopExecProcess = func(_ string, argv []string, _ []string) error {
		gotArgv = append([]string{}, argv...)
		return sentinel
	}
	t.Cleanup(func() { coopExecProcess = oldExec })

	var createChatCalls int
	oldRun := cursorCreateChatRun
	t.Cleanup(func() { cursorCreateChatRun = oldRun })
	cursorCreateChatRun = func(string, []string, string, time.Duration) (string, error) {
		createChatCalls++
		return "6c1e8a58-2b3d-4f5a-9c1e-7d0b4a2f8e61", nil
	}
	var injectCalls int
	oldInjector := startCoopNamedTUIInjector
	t.Cleanup(func() { startCoopNamedTUIInjector = oldInjector })
	startCoopNamedTUIInjector = func(string, string, string, string, string, time.Time, string) error {
		injectCalls++
		return nil
	}

	_, _, err := captureEnvOutput(t, func() error {
		return runCoopExec([]string{
			"--root", root,
			"--me", "cursor1",
			"--no-wake",
			"--named=false",
			"cursor-agent",
		})
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("coop exec error = %v, want sentinel", err)
	}
	if len(gotArgv) != 1 || gotArgv[0] != "cursor-agent" {
		t.Fatalf("exec'd argv = %#v, want byte-equal [cursor-agent]", gotArgv)
	}
	if createChatCalls != 0 {
		t.Fatalf("create-chat calls = %d, want 0 with naming off", createChatCalls)
	}
	if injectCalls != 0 {
		t.Fatalf("sidecar starts = %d, want 0 with naming off", injectCalls)
	}
}

// Regression (review of the first umee round, 2026-11-28, run.sh log): a
// create-chat child that forked a grandchild holding stdout stretched the
// 5 s bound to 14 s. The child runs in its own process group and the pipes
// close at the bound, so the run ends at the bound.
func TestCursorCreateChatBoundEndsAHoldingGrandchild(t *testing.T) {
	dir := t.TempDir()
	binaryPath := filepath.Join(dir, "cursor-agent")
	script := "#!/bin/sh\nsleep 30 &\nsleep 30\n"
	if err := os.WriteFile(binaryPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	oldWaitDelay := cursorCreateChatWaitDelay
	t.Cleanup(func() { cursorCreateChatWaitDelay = oldWaitDelay })
	cursorCreateChatWaitDelay = 100 * time.Millisecond

	start := time.Now()
	_, err := cursorCreateChatRun(binaryPath, nil, dir, 200*time.Millisecond)
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v, want timeout", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("create-chat took %s, want the 200 ms bound", elapsed)
	}
}

// A user alias that renames a program is no proof that the program has
// create-chat: chat creation is keyed on the real Cursor CLI basename,
// never on an alias that maps to the cursor harness.
func TestCursorCreatedChatForNamingSkipsAnAliasedCursor(t *testing.T) {
	oldRun := cursorCreateChatRun
	t.Cleanup(func() { cursorCreateChatRun = oldRun })
	cursorCreateChatRun = func(string, []string, string, time.Duration) (string, error) {
		t.Fatal("create-chat ran for an aliased cursor")
		return "", nil
	}
	id, created, reason := cursorCreateChatForNaming("my-cursor-alias", nil, t.TempDir(), []string{})
	if created || id != "" || reason != "" {
		t.Fatalf("aliased cursor: id=%q created=%v reason=%q; want no chat and no line", id, created, reason)
	}
}
