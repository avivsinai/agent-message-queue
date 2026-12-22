package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/claudeidentity"
	"github.com/avivsinai/agent-message-queue/internal/codexidentity"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/seatstatus"
)

func TestDoctorCoopHookChecks(t *testing.T) {
	clearSendMailboxTestEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	root := filepath.Join(home, "queue")
	if err := runInit([]string{"--root", root, "--agents", "seat"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envRoot, root)
	seat := agentidentity.New("seat", "claude", "", time.Now())
	if err := agentidentity.Publish(openDeliveryRootForCLITest(t, root), seat); err != nil {
		t.Fatal(err)
	}
	bin := mustExecutable(t)
	claudeHooks := coopHooks(bin, claudeidentity.SessionsDir(home))
	oldCodex := codexCoopHooks("/previous/amq", codexidentity.ThreadsDir(home))
	foreign := []hookfile.CommandHook{{Event: "SessionStart", Marker: "OTHER ", Command: "OTHER run"}}
	for _, tt := range []struct {
		name, label, handle string
		hooks               []hookfile.CommandHook
		invalid             bool
		status, message     string
	}{
		{name: "current installation", label: "Claude", hooks: claudeHooks, status: "ok", message: "the co-op hook commands at %PATH% are the ones this amq installs"},
		// An older Claude installation lacks prompt and wait commands (piqj.3).
		{name: "Claude reports missing prompt and wait hooks", label: "Claude", hooks: []hookfile.CommandHook{claudeHooks[1]}, status: "warn",
			message: "missing PreCompact (pre-compact); missing Stop (stop); missing UserPromptSubmit (prompt); missing SessionStart (wait); missing Stop (wait); remedy: amq coop install-hooks"},
		// The piqj.3 review found that a Codex repair pointed to the Claude installer.
		{name: "older Codex commands and missing entries", label: "Codex", hooks: oldCodex[:2], status: "warn",
			message: "SessionStart (codex-wait) is not the entry this amq installs; Stop (codex-wait) is not the entry this amq installs; missing UserPromptSubmit (codex-prompt); missing Stop (codex-stop); remedy: amq coop install-hooks --harness codex, approve the entries in Codex, then start a new chat"},
		{name: "foreign hook with a recorded seat", label: "Claude", hooks: foreign, handle: "seat", status: "warn",
			message: "seat is recorded as a claude seat; %PATH% holds no co-op hook entry; install: amq coop install-hooks"},
		{name: "foreign hook without a seat", label: "Claude", hooks: foreign},
		{name: "invalid settings", label: "Claude", invalid: true, status: "warn", message: "the state of the co-op hooks is unknown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "claude"))
			t.Setenv("CODEX_HOME", filepath.Join(dir, "codex"))
			t.Setenv(envMe, tt.handle)
			path := filepath.Join(dir, "claude", "settings.json")
			if tt.label == "Codex" {
				path = filepath.Join(dir, "codex", "hooks.json")
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if tt.invalid {
				if err := os.WriteFile(path, []byte("{}{}"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else if _, err := hookfile.InstallCommandHooksAt(path, tt.hooks); err != nil {
				t.Fatal(err)
			}
			checks := runDoctorMailboxJSON(t, root).Checks
			if tt.status == "" {
				if doctorCheckStatus(checks, tt.label+" co-op hooks") != "" {
					t.Fatalf("unexpected checks: %+v", checks)
				}
				return
			}
			check := findDoctorCheck(t, checks, tt.label+" co-op hooks")
			want := strings.ReplaceAll(tt.message, "%PATH%", path)
			if check.Status != tt.status || !strings.Contains(check.Message, want) {
				t.Fatalf("got %+v, want %s containing %q", check, tt.status, want)
			}
		})
	}
}

func TestDoctorReportsUnknownClaudeVersionWithoutRemovingOptionalHooks(t *testing.T) {
	clearSendMailboxTestEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(t.TempDir())
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := seatstatus.ClaudeSettingsJSON(bin, seatstatus.ClaudeOptionalEventFloor, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".claude", "settings.json")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(home, "claude")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho 'not a version'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", home)
	check := findDoctorCheck(t, doctorCoopHooksChecks("", ""), "Claude co-op hooks")
	if check.Status != "ok" || !strings.Contains(check.Message, "Claude version is unknown") || !strings.Contains(check.Message, "unreadable Claude version") {
		t.Fatalf("doctor did not explain unknown Claude version: %+v", check)
	}
	current, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(current) != raw {
		t.Fatal("doctor changed installed hooks")
	}
}

func TestDoctorWarnsWhenSeatStatusHookLacksHostProof(t *testing.T) {
	clearSendMailboxTestEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(t.TempDir())
	fakeClaudeSeatStatusVersion(t, "2.1.339")
	if _, err := captureStdout(t, func() error { return runCoopInstallHooks([]string{"--seat-status"}) }); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".claude", "settings.json")
	current, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	check := findDoctorCheck(t, doctorCoopHooksChecks("", ""), "Claude co-op hooks")
	if check.Status != "ok" {
		t.Fatalf("current host-proof hooks are not clean: %+v", check)
	}

	old := bytes.ReplaceAll(current, []byte(` --host-pid \"$PPID\"`), nil)
	if bytes.Equal(old, current) {
		t.Fatal("fixture did not remove host proof")
	}
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	check = findDoctorCheck(t, doctorCoopHooksChecks("", ""), "Claude co-op hooks")
	if check.Status != "warn" || !strings.Contains(check.Message, "lacks --host-pid") || !strings.Contains(check.Message, "remedy: amq coop install-hooks") {
		t.Fatalf("doctor did not explain the missing host proof: %+v", check)
	}
}

func TestDoctorChecksInstalledSeatStatusHooks(t *testing.T) {
	clearSendMailboxTestEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(t.TempDir())
	fakeClaudeSeatStatusVersion(t, "2.1.339")
	if _, err := captureStdout(t, func() error { return runCoopInstallHooks([]string{"--seat-status"}) }); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".claude", "settings.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.ReplaceAll(raw, []byte("coop hook seat-status"), []byte("coop hook old-status"))
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	check := findDoctorCheck(t, doctorCoopHooksChecks("", ""), "Claude co-op hooks")
	if check.Status != "warn" || !strings.Contains(check.Message, "seat-status") || !strings.Contains(check.Message, "not the entry") {
		t.Fatalf("doctor ignored broken status hooks: %+v", check)
	}
}
