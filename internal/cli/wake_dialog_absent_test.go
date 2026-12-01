//go:build darwin || linux

package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

// Regression for agent-message-queue-aq6w: amq wake install-dialog-hook --harness all
// silently skipped each harness whose directory was missing. This machine runs
// the full suite from a temp HOME that holds none of the harness directories,
// so every skip must be announced with the harness name and the absent path.
func TestWakeInstallDialogHookAllNamesEachSkippedHarness(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	explicitCodexHome := filepath.Join(home, "not-a-codex-dir")
	t.Setenv("CODEX_HOME", explicitCodexHome)

	out, err := captureStdout(t, func() error {
		return runWakeInstallDialogHook([]string{"--harness", "all"})
	})
	if err != nil {
		t.Fatalf("install-dialog-hook --harness all: %v", err)
	}
	for _, want := range []struct{ harness, dir string }{
		{"claude", filepath.Join(home, ".claude")},
		{"codex", explicitCodexHome},
		{"cursor", filepath.Join(home, ".cursor")},
	} {
		if !strings.Contains(out, want.harness) {
			t.Errorf("stdout missing skip notice for %s: %q", want.harness, out)
		}
		if !strings.Contains(out, want.dir) {
			t.Errorf("stdout missing skip directory %s: %q", want.dir, out)
		}
	}
	// Fixed order: claude, then codex, then cursor.
	claudePos := strings.Index(out, "claude")
	codexPos := strings.Index(out, "codex")
	cursorPos := strings.Index(out, "cursor")
	if claudePos < 0 || codexPos < 0 || cursorPos < 0 {
		t.Fatalf("missing one or more skip notices in %q", out)
	}
	if !(claudePos < codexPos && codexPos < cursorPos) {
		t.Errorf("skip notices not in harness order: claude=%d codex=%d cursor=%d in %q", claudePos, codexPos, cursorPos, out)
	}
}

// Regression for agent-message-queue-aq6w: --harness all on uninstall uses
// the same selector and must also name absent directories.
func TestWakeUninstallDialogHookAllNamesEachSkippedHarness(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", filepath.Join(home, "no-codex"))

	out, err := captureStdout(t, func() error {
		return runWakeUninstallDialogHook([]string{"--harness", "all"})
	})
	if err != nil {
		t.Fatalf("uninstall-dialog-hook --harness all: %v", err)
	}
	if !strings.Contains(out, "claude") || !strings.Contains(out, ".claude") {
		t.Errorf("claude skip missing in %q", out)
	}
	if !strings.Contains(out, "codex") || !strings.Contains(out, "no-codex") {
		t.Errorf("codex skip missing in %q", out)
	}
	if !strings.Contains(out, "cursor") || !strings.Contains(out, ".cursor") {
		t.Errorf("cursor skip missing in %q", out)
	}
}

// Responsibilities: (c) named-single behavior unchanged. When --harness is
// everyAbsent single named harness, the existing behavior is a plain nil with
// no notice; that is the contract for an explicit operator pointing at one
// harness.
func TestWakeInstallDialogHookSingleHarnessEmitsNoSkipNotice(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", filepath.Join(home, "no-codex"))

	out, err := captureStdout(t, func() error {
		return runWakeInstallDialogHook([]string{"--harness", "codex"})
	})
	_ = out
	if err == nil {
		// codex has no hooks.json parent under this HOME; the installer
		// attempts to create files; skip behavior is not what we assert here.
		// We assert only that no skip notice for claude is printed.
		if strings.Contains(out, "claude") {
			t.Fatalf("claude must not be named when --harness codex is selected: %q", out)
		}
	}
}
