//go:build darwin || linux

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// Trust D3 S1: another terminal's Claude trust record is shared state, not
// evidence that this terminal's startup screen closed. The hold also has no
// hook or freshness limit that can turn it into a plain doorbell.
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
	// A second terminal accepts trust after this terminal's marker opened.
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
	if hold == nil || !strings.Contains(hold.Remedy, "amq wake dialog --me codex --harness claude close") ||
		strings.Contains(hold.Remedy, "install-dialog-hook") {
		t.Fatalf("legacy hold remedy = %#v, want the explicit close command without hook installation", hold)
	}
}

// Trust D3 S1: marker.Launch is the coop launcher, not the harness. Its death
// cannot prove that a child no longer owns the terminal's startup screen.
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

// Trust D3 S1: a managed no-hook launch with an unclear startup refuses
// before exec. It leaves the old marker byte-for-byte intact for an old wake,
// and its aged no-hook hold still types nothing.
func TestManagedClaudeUnknownTrustRefusesWithoutHook(t *testing.T) {
	h, _, _, marker := newCodexTrustDialogHarness(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	_, stderr, err := captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", "/usr/local/bin/claude", nil, false)
	})
	if err == nil || GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "managed_startup_unclear") {
		t.Fatalf("managed Claude unknown-trust error = %v, want action-required managed_startup_unclear", err)
	}
	if !strings.Contains(stderr, "remedy: start Claude directly in this folder and accept workspace trust") {
		t.Fatalf("managed Claude refusal remedy = %q", stderr)
	}
	if _, readErr := os.Stat(marker); !os.IsNotExist(readErr) {
		t.Fatalf("Startup marker after refused Claude launch = %v, want none", readErr)
	}
}

func TestManagedClaudeBypassPermissionsRefusesWithoutHook(t *testing.T) {
	h, _, real, marker := newCodexTrustDialogHarness(t)
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	trusted := `{"projects":{"` + real + `":{"hasTrustDialogAccepted":true}}}`
	if err := os.WriteFile(filepath.Join(configDir, ".claude.json"), []byte(trusted), 0o600); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"schema":1,"event":"Startup","harness":"claude","cwd":"` + real + `","opened_at":"x"}` + "\n")
	if err := os.WriteFile(marker, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, err := captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", "/usr/local/bin/claude", []string{"--dangerously-skip-permissions"}, false)
	})
	if err == nil || GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "managed_startup_bypass") {
		t.Fatalf("managed Claude bypass error = %v, want action-required managed_startup_bypass", err)
	}
	if !strings.Contains(stderr, "answer its one-time bypass-permission screen") || !strings.Contains(stderr, "remove the flag") {
		t.Fatalf("managed Claude bypass remedy = %q", stderr)
	}
	if got, readErr := os.ReadFile(marker); readErr != nil || string(got) != string(raw) {
		t.Fatalf("Startup marker after bypass refusal = %q, %v; want unchanged", got, readErr)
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

func TestManagedUnclearStartupRefusesWithoutHook(t *testing.T) {
	h, _, real, marker := newCodexTrustDialogHarness(t)
	if err := os.Remove(filepath.Join(real, ".git")); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"schema":1,"event":"Startup","harness":"claude","cwd":"` + real + `","opened_at":"x"}` + "\n")
	if err := os.WriteFile(marker, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	opened := h.now.Add(-wakeDialogQuietHold - time.Minute)
	if err := os.Chtimes(marker, opened, opened); err != nil {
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
	if err == nil || GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "managed_startup_unclear") {
		t.Fatalf("managed unclear startup error = %v, want action-required managed_startup_unclear", err)
	}
	if execCalls != 0 || cleanupCalls != 1 {
		t.Fatalf("exec calls = %d, wake cleanup calls = %d; want 0 and 1", execCalls, cleanupCalls)
	}
	if !strings.Contains(stderr, "remedy: ") || !strings.Contains(stderr, "retry the managed launch") ||
		!strings.Contains(stderr, "amq wake dialog --me codex --harness codex close") {
		t.Fatalf("managed refusal remedy = %q", stderr)
	}
	if got, readErr := os.ReadFile(marker); readErr != nil || string(got) != string(raw) {
		t.Fatalf("Startup marker after refusal = %q, %v; want no new marker form", got, readErr)
	}
	h.send("a", format.PriorityUrgent)
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed %q after the managed launch refused", h.injected)
	}
}
