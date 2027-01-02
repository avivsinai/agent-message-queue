//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

func isolateDialogHookNotice(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
	previousRequirements := codexRequirementsPath
	codexRequirementsPath = filepath.Join(home, "requirements.toml")
	t.Cleanup(func() { codexRequirementsPath = previousRequirements })
	fakeClaudeOnPath(t, "2.1.310")
}

func dialogHookNoticeAgents(harness string) []launch.ProjectAgentConfig {
	adapter := harness
	if harness == "cursor" {
		adapter = launch.CursorProvider
	}
	return []launch.ProjectAgentConfig{{Handle: "owner", Adapter: adapter}}
}

func installDialogHookForNoticeTest(t *testing.T, harness string) {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	installDialogHookAtForNoticeTest(t, harness, bin)
}

func installDialogHookAtForNoticeTest(t *testing.T, harness, bin string) {
	t.Helper()
	_, _, err := captureEnvOutput(t, func() error {
		switch harness {
		case "claude":
			hooks := dialogguard.ClaudeHooks(bin, dialogguard.ClaudeEventsFor(dialogguard.ClaudeVersion{}, false))
			return claude.InstallCommandHooks(os.Getenv("HOME"), hooks)
		case "codex":
			return installCodexDialogHook(bin, false)
		case "cursor":
			return installCursorDialogHook(bin, false)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func writeCodexDialogTrustForNoticeTest(t *testing.T, disabledEvent string) {
	t.Helper()
	path := filepath.Join(os.Getenv("CODEX_HOME"), "hooks.json")
	entries, err := readCodexHookEntries(path)
	if err != nil {
		t.Fatal(err)
	}
	var config strings.Builder
	for event, handlers := range entries {
		entry := handlers[0]
		fmt.Fprintf(&config, "[hooks.state.%q]\ntrusted_hash = %q\n", entry.key(path, event), entry.hash(event))
		if event == disabledEvent {
			config.WriteString("enabled = false\n")
		}
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("CODEX_HOME"), "config.toml"), []byte(config.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func dialogHookNoticeSettingsPath(t *testing.T, harness string) string {
	t.Helper()
	dir, err := dialogHarnessHomeDir(harness)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	name := "hooks.json"
	if harness == "claude" {
		name = "settings.json"
	}
	return filepath.Join(dir, name)
}

func TestDialogHookNoticeRealStatus(t *testing.T) {
	for _, harness := range []string{"claude", "codex", "cursor"} {
		t.Run(harness+" missing", func(t *testing.T) {
			isolateDialogHookNotice(t)
			notices := dialogHookNotices(dialogHookNoticeAgents(harness))
			if len(notices) != 1 || notices[0].Harness != harness {
				t.Fatalf("notices = %+v", notices)
			}
		})
		t.Run(harness+" installed", func(t *testing.T) {
			// Review finding: the real installed-hook check could write settings without failing a test.
			isolateDialogHookNotice(t)
			installDialogHookForNoticeTest(t, harness)
			before := snapshotLaunchTree(t, os.Getenv("HOME"))
			if notices := dialogHookNotices(dialogHookNoticeAgents(harness)); len(notices) != 0 {
				t.Fatalf("installed hook notices = %+v", notices)
			}
			assertDialogHookHomeUnchanged(t, before)
		})
		t.Run(harness+" stale", func(t *testing.T) {
			// Review finding: stale Claude commands and missing Codex or Cursor binaries had no notice coverage.
			isolateDialogHookNotice(t)
			bin := filepath.Join(os.Getenv("HOME"), "amq-stale-test")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			installDialogHookAtForNoticeTest(t, harness, bin)
			if harness == "claude" {
				path := claude.SettingsPath(os.Getenv("HOME"))
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				changed := strings.Replace(string(raw), "wake dialog close", "wake dialog submit", 1)
				if changed == string(raw) {
					t.Fatal("installed Claude hook has no command to make stale")
				}
				if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
					t.Fatal(err)
				}
				check := dialogguard.CheckClaudeAt(path, dialogguard.ClaudeVersion{}, false)
				if check.State != dialogguard.Stale {
					t.Fatalf("Claude fixture state = %q (%s), want %q", check.State, check.Message, dialogguard.Stale)
				}
			} else if err := os.Remove(bin); err != nil {
				t.Fatal(err)
			}
			// Review finding: the real stale-hook check could write settings without failing a test.
			before := snapshotLaunchTree(t, os.Getenv("HOME"))
			if notices := dialogHookNotices(dialogHookNoticeAgents(harness)); len(notices) != 1 || notices[0].Harness != harness {
				t.Fatalf("stale hook notices = %+v", notices)
			}
			assertDialogHookHomeUnchanged(t, before)
		})
	}
	t.Run("untrusted codex stays quiet", func(t *testing.T) {
		isolateDialogHookNotice(t)
		installDialogHookForNoticeTest(t, "codex")
		check, present := checkCodexDialogHook()
		if !present || check.Status == "ok" {
			t.Fatalf("Codex fixture is not untrusted: %+v, %t", check, present)
		}
		// Review finding: the real untrusted-Codex check could write settings without failing a test.
		before := snapshotLaunchTree(t, os.Getenv("HOME"))
		if notices := dialogHookNotices(dialogHookNoticeAgents("codex")); len(notices) != 0 {
			t.Fatalf("untrusted Codex notices = %+v", notices)
		}
		assertDialogHookHomeUnchanged(t, before)
	})
}

func TestDialogHookNoticeReadErrors(t *testing.T) {
	for _, harness := range []string{"claude", "codex", "cursor"} {
		t.Run(harness+" malformed settings", func(t *testing.T) {
			// Review finding: malformed settings looked verified and the notice repeated paths or exposed Go types.
			isolateDialogHookNotice(t)
			path := dialogHookNoticeSettingsPath(t, harness)
			contents, reason := "{", "settings is not a complete JSON object; refusing"
			if harness == "codex" {
				contents, reason = `{"hooks":"x"}`, "hooks is not an object"
			}
			if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
				t.Fatal(err)
			}
			before := snapshotLaunchTree(t, os.Getenv("HOME"))
			notices := dialogHookNotices(dialogHookNoticeAgents(harness))
			want := fmt.Sprintf("%s dialog hook could not be checked: %s. Fix or remove %s, then run amq setup again.", harness, reason, path)
			if len(notices) != 1 || notices[0].Message != want || strings.Count(notices[0].Message, path) != 1 {
				t.Fatalf("read-error notices = %+v, want %q with one path", notices, want)
			}
			assertDialogHookHomeUnchanged(t, before)
		})
		t.Run(harness+" unreadable settings", func(t *testing.T) {
			// Review finding: a settings read failure produced no notice.
			if os.Geteuid() == 0 {
				t.Skip("root ignores filesystem permission denials")
			}
			isolateDialogHookNotice(t)
			path := dialogHookNoticeSettingsPath(t, harness)
			if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := snapshotLaunchTree(t, os.Getenv("HOME"))
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
			notices := dialogHookNotices(dialogHookNoticeAgents(harness))
			want := fmt.Sprintf("%s dialog hook could not be checked: permission denied. Fix or remove %s, then run amq setup again.", harness, path)
			if len(notices) != 1 || notices[0].Message != want || strings.Count(notices[0].Message, path) != 1 {
				t.Fatalf("read-error notices = %+v, want %q with one path", notices, want)
			}
			if err := os.Chmod(path, 0o600); err != nil {
				t.Fatal(err)
			}
			assertDialogHookHomeUnchanged(t, before)
		})
	}
	t.Run("codex nested type error", func(t *testing.T) {
		// Review finding: a nested JSON type error exposed a Go struct type instead of its JSON field path.
		isolateDialogHookNotice(t)
		path := dialogHookNoticeSettingsPath(t, "codex")
		if err := os.WriteFile(path, []byte(`{"hooks":{"PreToolUse":"x"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		notices := dialogHookNotices(dialogHookNoticeAgents("codex"))
		want := fmt.Sprintf("codex dialog hook could not be checked: hooks.PreToolUse has the wrong type. Fix or remove %s, then run amq setup again.", path)
		if len(notices) != 1 || notices[0].Message != want {
			t.Fatalf("nested-type notices = %+v, want %q", notices, want)
		}
	})
	t.Run("harness home is not a directory", func(t *testing.T) {
		// Review finding: a harness home that cannot be checked was reported as a missing hook.
		isolateDialogHookNotice(t)
		dir, err := dialogHarnessHomeDir("claude")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir, []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
		before := snapshotLaunchTree(t, os.Getenv("HOME"))
		notices := dialogHookNotices(dialogHookNoticeAgents("claude"))
		want := fmt.Sprintf("claude dialog hook could not be checked: not a directory. Fix or remove %s, then run amq setup again.", dir)
		if len(notices) != 1 || notices[0].Message != want {
			t.Fatalf("home-error notices = %+v, want %q", notices, want)
		}
		assertDialogHookHomeUnchanged(t, before)
	})
	t.Run("harness home stat error", func(t *testing.T) {
		// Review finding: the home stat error had a doubled prefix and named the settings file instead of the folder.
		isolateDialogHookNotice(t)
		dir, err := dialogHarnessHomeDir("claude")
		if err != nil {
			t.Fatal(err)
		}
		if os.Geteuid() == 0 {
			t.Skip("root ignores filesystem permission denials")
		}
		home := os.Getenv("HOME")
		if err := os.Chmod(home, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(home, 0o700) })
		_, statErr := os.Stat(dir)
		if statErr == nil {
			t.Fatal("symlink loop unexpectedly resolved")
		}
		notices := dialogHookNotices(dialogHookNoticeAgents("claude"))
		want := fmt.Sprintf("claude dialog hook could not be checked: %s. Fix or remove %s, then run amq setup again.", statErr, dir)
		if len(notices) != 1 || notices[0].Message != want {
			t.Fatalf("home-stat notices = %+v, want %q", notices, want)
		}
	})
	t.Run("malformed codex requirements keeps main guard", func(t *testing.T) {
		// Review finding: reporting malformed requirements changed the Codex doctor result and disabled the guard.
		isolateDialogHookNotice(t)
		installDialogHookForNoticeTest(t, "codex")
		writeCodexDialogTrustForNoticeTest(t, "")
		if err := os.WriteFile(codexRequirementsPath, []byte("["), 0o600); err != nil {
			t.Fatal(err)
		}
		before := snapshotLaunchTree(t, os.Getenv("HOME"))
		check, present := checkCodexDialogHook()
		if !present || check.Status != "ok" || check.Message != "installed" || !dialogGuardEnabled("codex") {
			t.Fatalf("Codex guard changed: check=%+v present=%t enabled=%t", check, present, dialogGuardEnabled("codex"))
		}
		if notices := dialogHookNotices(dialogHookNoticeAgents("codex")); len(notices) != 0 {
			t.Fatalf("requirements notices = %+v", notices)
		}
		assertDialogHookHomeUnchanged(t, before)
	})
	t.Run("disabled claude stays quiet", func(t *testing.T) {
		// Review finding: read-error reporting must not turn an intentionally disabled Claude hook into an error.
		isolateDialogHookNotice(t)
		installDialogHookForNoticeTest(t, "claude")
		path := claude.SettingsPath(os.Getenv("HOME"))
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var settings map[string]any
		if err := json.Unmarshal(raw, &settings); err != nil {
			t.Fatal(err)
		}
		settings["disableAllHooks"] = true
		raw, err = json.Marshal(settings)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if check := dialogguard.CheckClaudeAt(path, dialogguard.ClaudeVersion{}, false); check.State != dialogguard.Disabled {
			t.Fatalf("Claude fixture state = %q, want %q", check.State, dialogguard.Disabled)
		}
		before := snapshotLaunchTree(t, os.Getenv("HOME"))
		if notices := dialogHookNotices(dialogHookNoticeAgents("claude")); len(notices) != 0 {
			t.Fatalf("disabled Claude notices = %+v", notices)
		}
		assertDialogHookHomeUnchanged(t, before)
	})
	t.Run("disabled codex stays quiet", func(t *testing.T) {
		// Review finding: read-error reporting must not turn a Codex hook disabled in /hooks into an error.
		isolateDialogHookNotice(t)
		installDialogHookForNoticeTest(t, "codex")
		writeCodexDialogTrustForNoticeTest(t, "Stop")
		if check, present := checkCodexDialogHook(); !present || !strings.Contains(check.Message, "disabled") {
			t.Fatalf("Codex fixture is not disabled: %+v, %t", check, present)
		}
		before := snapshotLaunchTree(t, os.Getenv("HOME"))
		if notices := dialogHookNotices(dialogHookNoticeAgents("codex")); len(notices) != 0 {
			t.Fatalf("disabled Codex notices = %+v", notices)
		}
		assertDialogHookHomeUnchanged(t, before)
	})
}

func TestDialogHookNoticeClaudeDoesNotProbeVersion(t *testing.T) {
	isolateDialogHookNotice(t)
	if err := os.MkdirAll(os.Getenv("CLAUDE_CONFIG_DIR"), 0o700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(os.Getenv("HOME"), "claude-calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> '" + log + "'\necho '2.1.310 (Claude Code)'\n"
	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "claude"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if notices := dialogHookNotices(dialogHookNoticeAgents("claude")); len(notices) != 1 {
		t.Fatalf("notices = %+v", notices)
	}
	if raw, err := os.ReadFile(log); err == nil && len(raw) != 0 {
		t.Fatalf("status probed claude: %s", raw)
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func assertDialogHookHomeUnchanged(t *testing.T, before map[string]string) {
	t.Helper()
	after := snapshotLaunchTree(t, os.Getenv("HOME"))
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("notice check changed HOME: before=%v after=%v", before, after)
	}
}

func TestDialogHookNoticeSetupAndLaunchJSON(t *testing.T) {
	t.Run("notice call writes nothing", func(t *testing.T) {
		// Review finding: a notice implementation that wrote settings kept every row green.
		isolateDialogHookNotice(t)
		before := snapshotLaunchTree(t, os.Getenv("HOME"))
		if notices := dialogHookNotices(dialogHookNoticeAgents("claude")); len(notices) != 1 {
			t.Fatalf("notices = %+v", notices)
		}
		assertDialogHookHomeUnchanged(t, before)
	})
	t.Run("setup preview", func(t *testing.T) {
		// Review finding: setup preview had no whole-HOME read-only assertion.
		setupProjectFixture(t, "claude")
		isolateDialogHookNotice(t)
		before := snapshotLaunchTree(t, os.Getenv("HOME"))
		stdout, _, err := captureEnvOutput(t, func() error {
			return runSetup([]string{"--agents", "claude", "--default-session", "collab", "--launcher-preference", "commands", "--preview", "--json"})
		})
		var result struct {
			DialogHooks []dialogHookNotice `json:"dialog_hooks"`
		}
		if err != nil || json.Unmarshal([]byte(stdout), &result) != nil || len(result.DialogHooks) != 1 || result.DialogHooks[0].Harness != "claude" {
			t.Fatalf("setup result = %s, err=%v", stdout, err)
		}
		assertDialogHookHomeUnchanged(t, before)
	})
	t.Run("launch dry run", func(t *testing.T) {
		// Review finding: launch dry-run had no whole-HOME read-only assertion.
		launchCLIFixture(t, "collab")
		isolateDialogHookNotice(t)
		before := snapshotLaunchTree(t, os.Getenv("HOME"))
		stdout, _, runErr := captureEnvOutput(t, func() error {
			return runLaunch([]string{"--session", "collab", "--dry-run", "--json"})
		})
		var result struct {
			DialogHooks []dialogHookNotice `json:"dialog_hooks"`
		}
		if GetExitCode(runErr) != ExitActionRequired || json.Unmarshal([]byte(stdout), &result) != nil || len(result.DialogHooks) != 1 || result.DialogHooks[0].Harness != "claude" {
			t.Fatalf("launch result = %s, err=%v", stdout, runErr)
		}
		assertDialogHookHomeUnchanged(t, before)
	})
}

func TestDialogHookNoticeText(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
	}{
		{name: "setup preview", args: []string{"--preview"}},
		{name: "setup apply", args: []string{"-y"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Review finding: setup text paths could drop the notice without failing a test.
			setupProjectFixture(t, "claude")
			isolateDialogHookNotice(t)
			args := append([]string{"--agents", "claude", "--default-session", "collab", "--launcher-preference", "commands"}, test.args...)
			stdout, _, err := captureEnvOutput(t, func() error { return runSetup(args) })
			if err != nil || !strings.Contains(stdout, "claude dialog hook is missing or stale") {
				t.Fatalf("setup text = %q, err=%v", stdout, err)
			}
		})
	}
	t.Run("launch dry run", func(t *testing.T) {
		// Review finding: launch text could drop the notice without failing a test.
		launchCLIFixture(t, "collab")
		isolateDialogHookNotice(t)
		stdout, _, runErr := captureEnvOutput(t, func() error {
			return runLaunch([]string{"--session", "collab", "--dry-run"})
		})
		if GetExitCode(runErr) != ExitActionRequired || !strings.Contains(stdout, "claude dialog hook is missing or stale") {
			t.Fatalf("launch text = %q, err=%v", stdout, runErr)
		}
	})
}

func TestDialogHookNoticeStatusError(t *testing.T) {
	// Review finding: a read error offered an install command that would fail on the same file.
	const settings = "/fixture/claude/settings.json"
	notice := dialogHookNoticeFor("claude", settings, errors.New("invalid JSON"))
	want := "claude dialog hook could not be checked: invalid JSON. Fix or remove " + settings + ", then run amq setup again."
	if notice.Message != want || strings.Contains(notice.Message, "Install:") {
		t.Fatalf("status error message = %q, want %q", notice.Message, want)
	}
}
