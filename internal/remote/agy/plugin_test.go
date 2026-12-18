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
	other := filepath.Join(home, ".agents", "plugins", "other", "keep.txt")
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
	changed, err = InstallPromptPlugin(home, "/stable/amq-remote")
	if err != nil || changed {
		t.Fatalf("idempotent install changed = %v, %v", changed, err)
	}
	if err := UninstallPromptPlugin(home); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "plugins", pluginDirName)); !os.IsNotExist(err) {
		t.Fatalf("AMQ plugin remains: %v", err)
	}
	if raw, err := os.ReadFile(other); err != nil || string(raw) != "keep" {
		t.Fatalf("other plugin changed: %q, %v", raw, err)
	}
}

func TestPromptPluginUsesAbsoluteExecWrapper(t *testing.T) {
	home := t.TempDir()
	if _, err := InstallPromptPlugin(home, "/stable/amq-remote"); err != nil {
		t.Fatal(err)
	}
	plugin, err := InspectPromptPlugin(home)
	if err != nil {
		t.Fatal(err)
	}
	hooks, err := os.ReadFile(filepath.Join(plugin.Dir, "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := `"command": "exec ` + shellQuote(plugin.Command) + `"`
	if !strings.Contains(string(hooks), want) {
		t.Fatalf("hooks command does not exec the absolute wrapper: %s", hooks)
	}
}

func TestPromptPluginWrapperExecsStableBinary(t *testing.T) {
	home := t.TempDir()
	if _, err := InstallPromptPlugin(home, "/stable/amq-remote"); err != nil {
		t.Fatal(err)
	}
	plugin, err := InspectPromptPlugin(home)
	if err != nil {
		t.Fatal(err)
	}
	wrapper, err := os.ReadFile(plugin.Command)
	if err != nil {
		t.Fatal(err)
	}
	wantLastLine := "exec '/stable/amq-remote' agy prompt-hook \"$@\"\n"
	if !strings.HasSuffix(string(wrapper), wantLastLine) {
		t.Fatalf("wrapper does not exec the stable receiver: %q", wrapper)
	}
}

func TestPromptPluginRefusesForeignDirectory(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".agents", "plugins", pluginDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(dir, "plugin.json")
	if err := os.WriteFile(foreign, []byte("foreign"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallPromptPlugin(home, "/stable/amq-remote"); err == nil {
		t.Fatal("install replaced a foreign plugin directory")
	}
	if raw, err := os.ReadFile(foreign); err != nil || string(raw) != "foreign" {
		t.Fatalf("foreign plugin changed: %q, %v", raw, err)
	}
}

func TestPromptPluginMissingBinaryFailsOpen(t *testing.T) {
	home := t.TempDir()
	if _, err := InstallPromptPlugin(home, filepath.Join(home, "absent-amq-remote")); err != nil {
		t.Fatal(err)
	}
	plugin, err := InspectPromptPlugin(home)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(plugin.Command)
	cmd.Stdin = strings.NewReader(`{"conversationId":"01a165af-5f6d-7270-bb60-671490b46ea1","lastUserInput":"private words","hookEventName":"UserPromptSubmit"}`)
	output, err := cmd.CombinedOutput()
	if err != nil || string(output) != "{}\n" || strings.Contains(string(output), "private words") {
		t.Fatalf("missing-binary hook output = %q, %v", output, err)
	}
}
