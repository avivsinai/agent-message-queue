//go:build unix

package agy

import (
	"fmt"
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

// Review finding: a killed install left a staging file that made a later
// install, uninstall, or both refuse the folder as not AMQ's.
func TestPromptPluginRecoversFromKilledInstall(t *testing.T) {
	for _, tc := range []struct {
		killedAt string
		marked   bool
	}{{pluginMarker, false}, {pluginCommand, true}, {"plugin.json", true}, {"hooks.json", true}} {
		for _, reinstall := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s reinstall %v", tc.killedAt, reinstall), func(t *testing.T) {
				home := t.TempDir()
				dir := filepath.Join(home, ".gemini", "config", "plugins", pluginDirName)
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				files := map[string]string{"." + tc.killedAt + ".tmp-1": "part"}
				if tc.marked {
					files[pluginMarker] = pluginMarkerV1
				}
				for name, data := range files {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if reinstall {
					if _, err := InstallPromptPlugin(home, "/stable/amq-remote"); err != nil {
						t.Fatalf("install: %v", err)
					}
				}
				if err := UninstallPromptPlugin(home); err != nil {
					t.Fatalf("uninstall: %v", err)
				}
				if _, err := os.Lstat(dir); !os.IsNotExist(err) {
					t.Fatalf("plugin folder remains: %v", err)
				}
			})
		}
	}
}

// Review finding: a stopped install or uninstall could leave hooks.json, which
// makes agy run the plugin, without the plugin's other files.
func TestPromptPluginStoppedChangeLeavesNoActiveHook(t *testing.T) {
	// blockedPlugin installs the plugin, then puts a non-empty directory in
	// place of one file so that the next change stops there.
	blockedPlugin := func(t *testing.T, name string) (home, hooks string) {
		t.Helper()
		home = t.TempDir()
		if _, err := InstallPromptPlugin(home, "/stable/amq-remote"); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(home, ".gemini", "config", "plugins", pluginDirName)
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, name, "child"), 0o700); err != nil {
			t.Fatal(err)
		}
		return home, filepath.Join(dir, "hooks.json")
	}
	t.Run("install", func(t *testing.T) {
		home, hooks := blockedPlugin(t, "plugin.json")
		if err := os.Remove(hooks); err != nil {
			t.Fatal(err)
		}
		// The defect wrote the files in a random order, so one attempt could
		// miss it. A stopped attempt writes nothing, so the attempts are cheap.
		for range 200 {
			if _, err := InstallPromptPlugin(home, "/stable/amq-remote"); err == nil {
				t.Fatal("install replaced a directory")
			}
			if _, err := os.Lstat(hooks); !os.IsNotExist(err) {
				t.Fatalf("stopped install left hooks.json: %v", err)
			}
		}
	})
	t.Run("uninstall", func(t *testing.T) {
		home, hooks := blockedPlugin(t, pluginCommand)
		if err := UninstallPromptPlugin(home); err == nil {
			t.Fatal("uninstall removed a non-empty directory")
		}
		if _, err := os.Lstat(hooks); !os.IsNotExist(err) {
			t.Fatalf("stopped uninstall left hooks.json: %v", err)
		}
	})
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
