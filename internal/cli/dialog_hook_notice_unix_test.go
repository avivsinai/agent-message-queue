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
			want := fmt.Sprintf("%s dialog hook could not be checked: %s. Fix %s, then run amq setup again.", harness, reason, path)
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
			want := fmt.Sprintf("%s dialog hook could not be checked: permission denied. Fix %s, then run amq setup again.", harness, path)
			if len(notices) != 1 || notices[0].Message != want || strings.Count(notices[0].Message, path) != 1 {
				t.Fatalf("read-error notices = %+v, want %q with one path", notices, want)
			}
			if err := os.Chmod(path, 0o600); err != nil {
				t.Fatal(err)
			}
			assertDialogHookHomeUnchanged(t, before)
		})
	}
	t.Run("cursor rejected settings", func(t *testing.T) {
		// Review finding: Cursor settings the installer also rejects offered an install instead of a file repair.
		isolateDialogHookNotice(t)
		path := dialogHookNoticeSettingsPath(t, "cursor")
		if err := os.WriteFile(path, []byte(`{"hooks":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		check, present := checkCursorDialogHook()
		wantDoctor := fmt.Sprintf("Cursor ignores %s: hooks file needs a numeric positive integer \"version\"; remedy: amq wake install-dialog-hook --harness cursor", path)
		if !present || check.Message != wantDoctor {
			t.Fatalf("Cursor doctor = %+v, present=%t, want %q", check, present, wantDoctor)
		}
		notices := dialogHookNotices(dialogHookNoticeAgents("cursor"))
		want := fmt.Sprintf("cursor dialog hook could not be checked: hooks file needs a numeric positive integer \"version\". Fix %s, then run amq setup again.", path)
		if len(notices) != 1 || notices[0].Message != want {
			t.Fatalf("Cursor validation notices = %+v, want %q", notices, want)
		}
	})
	t.Run("cursor missing settings keeps install notice", func(t *testing.T) {
		// Review finding: moving Cursor validation before the missing-file check turned a normal install into a read error.
		isolateDialogHookNotice(t)
		if err := os.MkdirAll(filepath.Join(os.Getenv("HOME"), ".cursor"), 0o700); err != nil {
			t.Fatal(err)
		}
		check, present := checkCursorDialogHook()
		wantDoctor := "not installed: a wake doorbell can answer a Cursor approval prompt; remedy: amq wake install-dialog-hook --harness cursor"
		if !present || check.Message != wantDoctor || !check.dialogHookNeedsInstall {
			t.Fatalf("Cursor doctor = %+v, present=%t", check, present)
		}
		notices := dialogHookNotices(dialogHookNoticeAgents("cursor"))
		want := "cursor dialog hook is missing or stale, so a wake doorbell can answer an open approval dialog. Install: amq wake install-dialog-hook --harness cursor"
		if len(notices) != 1 || notices[0].Message != want {
			t.Fatalf("Cursor missing-file notices = %+v", notices)
		}
	})
	t.Run("cursor comment markers in string", func(t *testing.T) {
		// Review finding: a Cursor comment marker inside a string needs the repair remedy rather than an install remedy.
		isolateDialogHookNotice(t)
		path := dialogHookNoticeSettingsPath(t, "cursor")
		contents := `{"version":1,"hooks":{"preToolUse":[{"command":"printf '//'"}]}}`
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		check, present := checkCursorDialogHook()
		wantDoctor := fmt.Sprintf("Cursor ignores %s: comment markers inside strings change the hooks file; escape / as \\/ and * as \\u002a; remedy: amq wake install-dialog-hook --harness cursor", path)
		if !present || check.Message != wantDoctor {
			t.Fatalf("Cursor doctor = %+v, present=%t, want %q", check, present, wantDoctor)
		}
		notices := dialogHookNotices(dialogHookNoticeAgents("cursor"))
		want := fmt.Sprintf("cursor dialog hook could not be checked: comment markers inside strings change the hooks file; escape / as \\/ and * as \\u002a. Fix %s, then run amq setup again.", path)
		if len(notices) != 1 || notices[0].Message != want {
			t.Fatalf("Cursor comment notices = %+v, want %q", notices, want)
		}
	})
	t.Run("codex nested type error", func(t *testing.T) {
		// Review finding: a nested JSON type error exposed a Go struct type instead of its JSON field path.
		isolateDialogHookNotice(t)
		path := dialogHookNoticeSettingsPath(t, "codex")
		if err := os.WriteFile(path, []byte(`{"hooks":{"PreToolUse":"x"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		notices := dialogHookNotices(dialogHookNoticeAgents("codex"))
		want := fmt.Sprintf("codex dialog hook could not be checked: hooks.PreToolUse has the wrong type. Fix %s, then run amq setup again.", path)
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
		want := fmt.Sprintf("claude dialog hook could not be checked: not a directory. Fix the permissions or type of %s, then run amq setup again.", dir)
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
		want := fmt.Sprintf("claude dialog hook could not be checked: permission denied. Fix the permissions or type of %s, then run amq setup again.", dir)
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
		notices := dialogHookNotices(dialogHookNoticeAgents("codex"))
		want := fmt.Sprintf("codex dialog hook could not be checked: settings is not valid TOML. Fix %s, then run amq setup again.", codexRequirementsPath)
		if len(notices) != 1 || notices[0].Message != want {
			t.Fatalf("requirements notices = %+v, want %q", notices, want)
		}
		assertDialogHookHomeUnchanged(t, before)
	})
	t.Run("unreadable codex config names file without guard change", func(t *testing.T) {
		// Review finding: a Codex config read error named hooks.json and changed the guard instead of only reporting config.toml.
		if os.Geteuid() == 0 {
			t.Skip("root ignores filesystem permission denials")
		}
		isolateDialogHookNotice(t)
		installDialogHookForNoticeTest(t, "codex")
		path := filepath.Join(os.Getenv("CODEX_HOME"), "config.toml")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		before := snapshotLaunchTree(t, os.Getenv("HOME"))
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
		check, present := checkCodexDialogHook()
		if !present || check.Status != "warn" || !strings.Contains(check.Message, "untrusted") || dialogGuardEnabled("codex") {
			t.Fatalf("Codex guard changed: check=%+v present=%t enabled=%t", check, present, dialogGuardEnabled("codex"))
		}
		notices := dialogHookNotices(dialogHookNoticeAgents("codex"))
		want := fmt.Sprintf("codex dialog hook could not be checked: permission denied. Fix %s, then run amq setup again.", path)
		if len(notices) != 1 || notices[0].Message != want {
			t.Fatalf("config notices = %+v, want %q", notices, want)
		}
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
		assertDialogHookHomeUnchanged(t, before)
	})
	t.Run("codex requirements type error", func(t *testing.T) {
		// Review finding: a TOML type error exposed the Go struct instead of a plain parse reason.
		isolateDialogHookNotice(t)
		installDialogHookForNoticeTest(t, "codex")
		writeCodexDialogTrustForNoticeTest(t, "")
		if err := os.WriteFile(codexRequirementsPath, []byte("allow_managed_hooks_only = \"yes\""), 0o600); err != nil {
			t.Fatal(err)
		}
		notices := dialogHookNotices(dialogHookNoticeAgents("codex"))
		want := fmt.Sprintf("codex dialog hook could not be checked: settings has a value of the wrong type. Fix %s, then run amq setup again.", codexRequirementsPath)
		if len(notices) != 1 || notices[0].Message != want {
			t.Fatalf("requirements type notices = %+v, want %q", notices, want)
		}
	})
	for name, contents := range map[string]string{
		"codex config type error": "features = 5\n",
		// Review finding: valid TOML with a list of tables was reported as invalid TOML.
		"codex config table list": "[[features]]\nhooks = true\n",
	} {
		t.Run(name, func(t *testing.T) {
			// Review finding: a Codex features type error exposed Go implementation details.
			isolateDialogHookNotice(t)
			installDialogHookForNoticeTest(t, "codex")
			writeCodexDialogTrustForNoticeTest(t, "")
			path := filepath.Join(os.Getenv("CODEX_HOME"), "config.toml")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append([]byte(contents), raw...), 0o600); err != nil {
				t.Fatal(err)
			}
			notices := dialogHookNotices(dialogHookNoticeAgents("codex"))
			want := fmt.Sprintf("codex dialog hook could not be checked: settings has a value of the wrong type. Fix %s, then run amq setup again.", path)
			if len(notices) != 1 || notices[0].Message != want {
				t.Fatalf("config type notices = %+v, want %q", notices, want)
			}
		})
	}
	t.Run("codex config parse error", func(t *testing.T) {
		// Review finding: a Codex config parse error needs a plain reason and must not advise deleting all Codex settings.
		isolateDialogHookNotice(t)
		installDialogHookForNoticeTest(t, "codex")
		path := filepath.Join(os.Getenv("CODEX_HOME"), "config.toml")
		if err := os.WriteFile(path, []byte("features = ["), 0o600); err != nil {
			t.Fatal(err)
		}
		notices := dialogHookNotices(dialogHookNoticeAgents("codex"))
		want := fmt.Sprintf("codex dialog hook could not be checked: settings is not valid TOML. Fix %s, then run amq setup again.", path)
		if len(notices) != 1 || notices[0].Message != want {
			t.Fatalf("config parse notices = %+v, want %q", notices, want)
		}
	})
	t.Run("unreadable codex requirements", func(t *testing.T) {
		// Review finding: an unreadable admin requirements file needs its own path and must not advise removal.
		if os.Geteuid() == 0 {
			t.Skip("root ignores filesystem permission denials")
		}
		isolateDialogHookNotice(t)
		installDialogHookForNoticeTest(t, "codex")
		if err := os.WriteFile(codexRequirementsPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		before := snapshotLaunchTree(t, os.Getenv("HOME"))
		if err := os.Chmod(codexRequirementsPath, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(codexRequirementsPath, 0o600) })
		notices := dialogHookNotices(dialogHookNoticeAgents("codex"))
		want := fmt.Sprintf("codex dialog hook could not be checked: permission denied. Fix %s, then run amq setup again.", codexRequirementsPath)
		if len(notices) != 1 || notices[0].Message != want {
			t.Fatalf("requirements read notices = %+v, want %q", notices, want)
		}
		if err := os.Chmod(codexRequirementsPath, 0o600); err != nil {
			t.Fatal(err)
		}
		assertDialogHookHomeUnchanged(t, before)
	})
	t.Run("missing codex config files stay quiet", func(t *testing.T) {
		// Review finding: missing Codex config files must stay quiet when notice-only errors are added.
		isolateDialogHookNotice(t)
		installDialogHookForNoticeTest(t, "codex")
		before := snapshotLaunchTree(t, os.Getenv("HOME"))
		if notices := dialogHookNotices(dialogHookNoticeAgents("codex")); len(notices) != 0 {
			t.Fatalf("missing-config notices = %+v", notices)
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

func TestDialogHookNoticeHomeUnset(t *testing.T) {
	// Review finding: the real unset-HOME path produced an empty file remedy.
	isolateDialogHookNotice(t)
	t.Setenv("HOME", "")
	notices := dialogHookNotices(dialogHookNoticeAgents("claude"))
	want := "claude dialog hook could not be checked: home folder is not set. Set HOME, then run amq setup again."
	if len(notices) != 1 || notices[0].Message != want {
		t.Fatalf("home-unset notices = %+v, want %q", notices, want)
	}
}

func TestDialogHookNoticeRemediesAvoidRemove(t *testing.T) {
	// Review finding: every notice kind must preserve existing settings and hooks instead of advising removal.
	for _, test := range []struct {
		name   string
		notice dialogHookNotice
	}{
		{name: "missing", notice: dialogHookNoticeFor("claude", "/fixture/settings.json", nil)},
		{name: "file", notice: dialogHookNoticeFor("claude", "/fixture/settings.json", errors.New("invalid JSON"))},
		{name: "config", notice: dialogHookNoticeFor("codex", "/fixture/config.toml", &dialogHookConfigError{errors.New("invalid TOML")})},
		{name: "home", notice: dialogHookNoticeFor("claude", "/fixture/claude", &dialogHookHomeError{errors.New("not a directory")})},
		{name: "home unset", notice: dialogHookNoticeFor("claude", "", errors.New("$HOME is not defined"))},
	} {
		t.Run(test.name, func(t *testing.T) {
			if strings.Contains(test.notice.Message, "remove") {
				t.Fatalf("notice advises removal: %q", test.notice.Message)
			}
		})
	}
}

func TestDialogHookNoticeStatusError(t *testing.T) {
	// Review finding: a read error offered an install command that would fail on the same file.
	const settings = "/fixture/claude/settings.json"
	notice := dialogHookNoticeFor("claude", settings, errors.New("invalid JSON"))
	want := "claude dialog hook could not be checked: invalid JSON. Fix " + settings + ", then run amq setup again."
	if notice.Message != want || strings.Contains(notice.Message, "Install:") {
		t.Fatalf("status error message = %q, want %q", notice.Message, want)
	}
}
