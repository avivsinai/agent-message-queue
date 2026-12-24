//go:build unix

package agy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPromptPluginInstallAndRemoveOnlyAMQFiles(t *testing.T) {
	home := t.TempDir()
	other := filepath.Join(home, ".gemini", "config", "plugins", "other", "keep.txt")
	if err := os.MkdirAll(filepath.Dir(other), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := InstallPromptPlugin(home, "/stable/amq-remote")
	if err != nil || !changed {
		t.Fatalf("install changed = %v, %v", changed, err)
	}
	plugin, err := InspectPromptPlugin(home)
	if err != nil || plugin.State != PluginCurrent {
		t.Fatalf("plugin = %+v, %v", plugin, err)
	}
	wrapper, err := os.ReadFile(plugin.Command)
	if err != nil || !strings.Contains(string(wrapper), "'/stable/amq-remote' agy prompt-hook") {
		t.Fatalf("wrapper = %q, %v", wrapper, err)
	}
	if want := "exec '/stable/amq-remote' agy prompt-hook \"$@\"\n"; !strings.HasSuffix(string(wrapper), want) {
		t.Fatalf("wrapper does not exec the stable receiver: %q", wrapper)
	}
	hooks, err := os.ReadFile(filepath.Join(plugin.Dir, "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `"command": "./amq-owner-hook"`; !strings.Contains(string(hooks), want) {
		t.Fatalf("hooks command does not name the portable wrapper: %s", hooks)
	}
	changed, err = InstallPromptPlugin(home, "/stable/amq-remote")
	if err != nil || changed {
		t.Fatalf("idempotent install changed = %v, %v", changed, err)
	}
	if err := UninstallPromptPlugin(home); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "config", "plugins", pluginDirName)); !os.IsNotExist(err) {
		t.Fatalf("AMQ plugin remains: %v", err)
	}
	if raw, err := os.ReadFile(other); err != nil || string(raw) != "keep" {
		t.Fatalf("other plugin changed: %q, %v", raw, err)
	}
}

// Review finding: an empty plugin folder, left by a stopped uninstall, refused
// a new install.
func TestPromptPluginInstallsIntoEmptyFolder(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "config", "plugins", pluginDirName), 0o700); err != nil {
		t.Fatal(err)
	}
	if plugin, err := InspectPromptPlugin(home); err != nil || plugin.State != PluginMissing {
		t.Fatalf("empty folder = %+v, %v", plugin, err)
	}
	if changed, err := InstallPromptPlugin(home, "/stable/amq-remote"); err != nil || !changed {
		t.Fatalf("install changed = %v, %v", changed, err)
	}
}

// Review finding: a stopped install or uninstall could leave hooks.json, which
// makes agy run the plugin, without the plugin's other files.
func TestPromptPluginStoppedChangeLeavesNoActiveHook(t *testing.T) {
	for _, tc := range []struct {
		name, blocked string
		change        func(home, dir string) error
	}{
		{"install", "plugin.json", func(home, dir string) error {
			if err := os.Remove(filepath.Join(dir, "hooks.json")); err != nil {
				t.Fatal(err)
			}
			_, err := InstallPromptPlugin(home, "/stable/amq-remote")
			return err
		}},
		{"uninstall", pluginCommand, func(home, _ string) error { return UninstallPromptPlugin(home) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The defect wrote the files in a random order, so one attempt
			// could miss it.
			for range 5 {
				home := t.TempDir()
				if _, err := InstallPromptPlugin(home, "/stable/amq-remote"); err != nil {
					t.Fatal(err)
				}
				dir := filepath.Join(home, ".gemini", "config", "plugins", pluginDirName)
				blocked := filepath.Join(dir, tc.blocked)
				if err := os.Remove(blocked); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(blocked, "child"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := tc.change(home, dir); err == nil {
					t.Fatal("change passed a non-empty directory in place of a plugin file")
				}
				if _, err := os.Lstat(filepath.Join(dir, "hooks.json")); !os.IsNotExist(err) {
					t.Fatalf("stopped change left hooks.json: %v", err)
				}
			}
		})
	}
}

// Review finding: removing the ownership marker first made a failed
// uninstall unretryable, and a completely removed payload left an empty folder
// that the retry refused.
func TestPromptPluginUninstallKeepsMarkerUntilRetry(t *testing.T) {
	home := t.TempDir()
	if _, err := InstallPromptPlugin(home, "/stable/amq-remote"); err != nil {
		t.Fatal(err)
	}
	plugin, err := InspectPromptPlugin(home)
	if err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(plugin.Dir, "plugin.json")
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(manifest, 0o700); err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(manifest, "child")
	if err := os.WriteFile(blocked, []byte("block removal"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UninstallPromptPlugin(home); err == nil {
		t.Fatal("uninstall unexpectedly removed a non-empty manifest directory")
	}
	if _, err := os.Stat(filepath.Join(plugin.Dir, pluginMarker)); err != nil {
		t.Fatalf("failed uninstall removed its ownership marker: %v", err)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	if err := UninstallPromptPlugin(home); err != nil {
		t.Fatalf("retry with the marker preserved: %v", err)
	}
	if err := os.MkdirAll(plugin.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := UninstallPromptPlugin(home); err != nil {
		t.Fatalf("empty plugin folder was not accepted: %v", err)
	}
}

func TestPromptPluginMissingBinaryFailsOpen(t *testing.T) {
	for _, oldBinary := range []bool{false, true} {
		home := t.TempDir()
		executable := filepath.Join(home, "absent-amq-remote")
		if oldBinary {
			executable = filepath.Join(home, "old-amq-remote")
			if err := os.WriteFile(executable, []byte("#!/bin/sh\nexit 2\n"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := InstallPromptPlugin(home, executable); err != nil {
			t.Fatal(err)
		}
		plugin, err := InspectPromptPlugin(home)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(plugin.Command)
		cmd.Stdin = strings.NewReader(`{"session_id":"01a165af-5f6d-7270-bb60-671490b46ea1","prompt":"private words","hook_event_name":"UserPromptSubmit"}`)
		output, err := cmd.CombinedOutput()
		if err != nil || len(output) != 0 || strings.Contains(string(output), "private words") {
			t.Fatalf("unsupported receiver hook output = %q, %v (old binary %v)", output, err, oldBinary)
		}
	}
}
