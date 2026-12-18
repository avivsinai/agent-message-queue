//go:build darwin || linux

package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// Another terminal's Claude trust record is shared state, not evidence that
// this terminal's startup screen closed. The hold has no hook or age limit.
func TestClaudeStartupRecordDoesNotReleaseNoHookHold(t *testing.T) {
	h, _, real, marker := newCodexTrustDialogHarness(t)
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	raw := []byte(`{"schema":1,"event":"Startup","harness":"claude","cwd":"` + real + `","opened_at":"x"}` + "\n")
	if err := os.WriteFile(marker, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	opened := h.now.Add(-wakeDialogQuietHold - time.Minute)
	if err := os.Chtimes(marker, opened, opened); err != nil {
		t.Fatal(err)
	}
	trusted := `{"projects":{"` + real + `":{"hasTrustDialogAccepted":true}}}`
	if err := os.WriteFile(filepath.Join(configDir, ".claude.json"), []byte(trusted), 0o600); err != nil {
		t.Fatal(err)
	}
	h.send("a", format.PriorityUrgent)
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed %q after another terminal recorded trust", h.injected)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != string(raw) {
		t.Fatalf("Startup marker = %q, %v; want the original hold", got, err)
	}
	hold := inspectWakeHolds(h.root, "codex", h.now, recipientHoldView).startup
	if hold == nil || !strings.Contains(hold.Remedy, "close-startup") || strings.Contains(hold.Remedy, "install-dialog-hook") {
		t.Fatalf("legacy hold remedy = %#v, want the explicit close command without hook installation", hold)
	}
}

// marker.Launch is the coop launcher, not the harness. Its death cannot prove
// that a child no longer owns the terminal's startup screen.
func TestStartupLauncherExitDoesNotReleaseNoHookHold(t *testing.T) {
	h, _, real, marker := newCodexTrustDialogHarness(t)
	raw := []byte(`{"schema":1,"event":"Startup","harness":"codex","cwd":"` + real + `","opened_at":"x","launch":{"pid":99999999,"process_start":"1"}}` + "\n")
	if err := os.WriteFile(marker, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	opened := h.now.Add(-wakeDialogQuietHold - time.Minute)
	if err := os.Chtimes(marker, opened, opened); err != nil {
		t.Fatal(err)
	}
	h.send("a", format.PriorityUrgent)
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed %q after the launcher exited while its child could still own the screen", h.injected)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != string(raw) {
		t.Fatalf("Startup marker = %q, %v; want the original hold", got, err)
	}
}

func readStartupMarkerForTest(t *testing.T, path string) wakeDialogMarker {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read Startup marker: %v", err)
	}
	var marker wakeDialogMarker
	if err := json.Unmarshal(raw, &marker); err != nil {
		t.Fatalf("decode Startup marker: %v", err)
	}
	if marker.Schema != 1 || marker.Event != wakeDialogStartupEvent || marker.OpenedAt == "" {
		t.Fatalf("invalid Startup marker: %#v", marker)
	}
	return marker
}

func TestManagedClaudeUnknownTrustStartsWithHold(t *testing.T) {
	h, _, _, marker := newCodexTrustDialogHarness(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	_, stderr, err := captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", "/usr/local/bin/claude", nil, false)
	})
	if err != nil {
		t.Fatalf("managed Claude unknown-trust start: %v", err)
	}
	held := readStartupMarkerForTest(t, marker)
	if held.Harness != "claude" {
		t.Fatalf("Startup marker = %#v", held)
	}
	if !strings.Contains(stderr, "close-startup") || !strings.Contains(stderr, held.OpenedAt) || !strings.Contains(stderr, "--root") {
		t.Fatalf("managed startup remedy = %q, marker = %#v", stderr, held)
	}
}

func TestManagedPiUnknownTrustStartsWithHold(t *testing.T) {
	h, _, _, marker := newCodexTrustDialogHarness(t)
	_, stderr, err := captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", "/usr/local/bin/pi", nil, false)
	})
	if err != nil {
		t.Fatalf("managed Pi unknown-trust start: %v", err)
	}
	held := readStartupMarkerForTest(t, marker)
	if held.Harness != "pi" || !strings.Contains(stderr, "close-startup") {
		t.Fatalf("Pi Startup marker = %#v, remedy = %q", held, stderr)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := syncManagedStartupDialogMarker(h.root, "codex", "/usr/local/bin/pi", []string{"--approve"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("approved Pi start kept a Startup hold: %v", err)
	}
}

func TestManagedCodexUnknownTrustStartsWithHold(t *testing.T) {
	h, config, _, marker := newCodexTrustDialogHarness(t)
	bin := fakeCodexForTest(t, filepath.Dir(config), "0.163.0", nil, `{"id":3,"result":{"requirements":null}}`, "")
	cache := fmt.Sprintf(`{"latest_version":"0.163.0","last_checked_at":%q,"dismissed_version":null}`, time.Now().UTC().Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(filepath.Dir(config), codexVersionFile), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("invalid = [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", bin, []string{"-c", "check_for_update_on_startup=false"}, false)
	})
	if err != nil {
		t.Fatalf("managed Codex unknown-trust start: %v", err)
	}
	held := readStartupMarkerForTest(t, marker)
	if held.Harness != "codex" {
		t.Fatalf("Codex unknown-trust Startup marker = %#v", held)
	}
}

func TestManagedClaudeBypassStartsWithHold(t *testing.T) {
	h, _, real, marker := newCodexTrustDialogHarness(t)
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	trusted := `{"projects":{"` + real + `":{"hasTrustDialogAccepted":true}}}`
	if err := os.WriteFile(filepath.Join(configDir, ".claude.json"), []byte(trusted), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, err := captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", "/usr/local/bin/claude", []string{"--dangerously-skip-permissions"}, false)
	})
	if err != nil {
		t.Fatalf("managed Claude bypass start: %v", err)
	}
	held := readStartupMarkerForTest(t, marker)
	if held.Kind != "bypass" {
		t.Fatalf("bypass Startup marker = %#v, want kind bypass", held)
	}
	if !strings.Contains(stderr, "close-startup") || strings.Contains(stderr, "managed_startup_bypass") {
		t.Fatalf("managed bypass remedy = %q", stderr)
	}
}

func TestManagedClaudeLinkedWorktreeStartsWithHold(t *testing.T) {
	h, _, real, marker := newCodexTrustDialogHarness(t)
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	trusted := `{"projects":{"` + real + `":{"hasTrustDialogAccepted":true}}}`
	if err := os.WriteFile(filepath.Join(configDir, ".claude.json"), []byte(trusted), 0o600); err != nil {
		t.Fatal(err)
	}
	worktree := filepath.Join(real, ".worktrees", "coder")
	if err := os.MkdirAll(worktree, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: "+filepath.Join(real, ".git", "worktrees", "coder")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(worktree); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
	_, _, err = captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", "/usr/local/bin/claude", nil, false)
	})
	if err != nil {
		t.Fatalf("managed linked-worktree start: %v", err)
	}
	held := readStartupMarkerForTest(t, marker)
	if held.Cwd != worktree {
		t.Fatalf("linked-worktree Startup marker = %#v", held)
	}
}

func TestManagedCodexEmbeddedResumeStartsWithHold(t *testing.T) {
	h, _, _, marker := newCodexTrustDialogHarness(t)
	_, _, err := captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", "/usr/local/bin/codex", []string{"resume", "01999999-9999-7999-8999-999999999999"}, false)
	})
	if err != nil {
		t.Fatalf("managed embedded Codex resume: %v", err)
	}
	held := readStartupMarkerForTest(t, marker)
	if held.Kind != wakeStartupKindResumeDir {
		t.Fatalf("resume Startup marker = %#v", held)
	}
}

func TestManagedCursorStartsWithHold(t *testing.T) {
	h, _, _, marker := newCodexTrustDialogHarness(t)
	_, _, err := captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", "/usr/local/bin/cursor-agent", nil, false)
	})
	if err != nil {
		t.Fatalf("managed Cursor start: %v", err)
	}
	held := readStartupMarkerForTest(t, marker)
	if held.Harness != "cursor" {
		t.Fatalf("Cursor Startup marker = %#v", held)
	}
}

func TestManagedClaudeTrustedStartupClearsOldHold(t *testing.T) {
	h, _, real, marker := newCodexTrustDialogHarness(t)
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	trusted := `{"projects":{"` + real + `":{"hasTrustDialogAccepted":true}}}`
	if err := os.WriteFile(filepath.Join(configDir, ".claude.json"), []byte(trusted), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte(`{"schema":1,"event":"Startup","harness":"claude","cwd":"`+real+`","opened_at":"x"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, err := captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", "/usr/local/bin/claude", nil, false)
	})
	if err != nil {
		t.Fatalf("managed Claude trusted start: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("old Startup marker after trusted start = %v, want none", err)
	}
	if !strings.Contains(stderr, "dialog guard: plain\n") {
		t.Fatalf("trusted managed start stderr = %q, want plain delivery", stderr)
	}
}

func TestManagedUnclearStartupExecsWithHold(t *testing.T) {
	h, _, real, marker := newCodexTrustDialogHarness(t)
	if err := os.Remove(filepath.Join(real, ".git")); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf 'codex-cli unknown\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	execCalls := 0
	oldExec := coopExecProcess
	coopExecProcess = func(string, []string, []string) error {
		execCalls++
		return nil
	}
	t.Cleanup(func() { coopExecProcess = oldExec })
	session, rawRoot := "", h.root
	cleanupCalls := 0
	c := &coopExecRun{
		managedLaunchNonce: "72727272-7272-4272-8272-727272727272",
		rootFlag:           &rawRoot, sessionFlag: &session,
		root: h.root, agentHandle: "codex", binaryPath: fake, cmdName: fake,
		agentArgs: []string{"-c", "check_for_update_on_startup=false"},
		baseEnv:   os.Environ(), wakeOwned: true,
		cleanupWakeHelper: func(bool) error { cleanupCalls++; return nil },
	}
	_, stderr, err := captureEnvOutput(t, c.execAgent)
	if err == nil || !strings.Contains(err.Error(), "exec returned without replacing process") {
		t.Fatalf("managed start error = %v, want the fake exec boundary", err)
	}
	if execCalls != 1 || cleanupCalls != 1 {
		t.Fatalf("exec calls = %d, wake cleanup calls = %d; want 1 and 1", execCalls, cleanupCalls)
	}
	held := readStartupMarkerForTest(t, marker)
	if !strings.Contains(stderr, "close-startup") || !strings.Contains(stderr, held.OpenedAt) {
		t.Fatalf("managed startup remedy = %q, marker = %#v", stderr, held)
	}
	h.send("a", format.PriorityUrgent)
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed %q into the held startup screen", h.injected)
	}
}

func TestManualCodexNoHookKeepsPlainStartupDecision(t *testing.T) {
	decision, err := decideCodexLaunch("/usr/local/bin/codex", nil, nil, t.TempDir(), coopNamedChoice{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !decision.decided || decision.hold || decision.embeddedOnly || decision.marker != (wakeDialogMarker{}) {
		t.Fatalf("manual no-hook decision = %#v, want decided with no hold or marker", decision)
	}
}
