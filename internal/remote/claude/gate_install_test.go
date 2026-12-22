package claude

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/hookfile"
)

func TestGateInstallOwnsCompletionEventsTogether(t *testing.T) {
	home, settings := t.TempDir(), ""
	t.Setenv("HOME", home)
	settings = SettingsPath(home)
	original := []byte(`{"hooks":{"PostToolUse":[{"hooks":[{"type":"command","command":"echo keep"}]}]}}` + "\n")
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, original, 0o600); err != nil {
		t.Fatal(err)
	}
	bin := "/opt/amq-test/amq-remote"
	if changed, err := OptInGateHook(home, settings, bin); err != nil || !changed {
		t.Fatalf("install = %t, %v", changed, err)
	}
	for _, spec := range gateSpecs() {
		groups, err := hookfile.MarkedGroups(settings, spec)
		if err != nil || len(groups) != 1 {
			t.Fatalf("%s gate group = %d, %v", spec.Event, len(groups), err)
		}
	}
	if form, err := kindForm(home, settings, HookGate); err != nil || form != HookFormCurrent {
		t.Fatalf("installed form = %q, %v", form, err)
	}
	if err := OptOutHook(settings, HookGate); err != nil {
		t.Fatal(err)
	}
	for _, spec := range gateSpecs() {
		groups, err := hookfile.MarkedGroups(settings, spec)
		if err != nil || len(groups) != 0 {
			t.Fatalf("uninstalled %s groups = %d, %v", spec.Event, len(groups), err)
		}
		cmds, err := hookfile.InstalledCommands(settings, hookfile.Spec{Event: spec.Event, Match: func(string) bool { return true }})
		if err != nil {
			t.Fatal(err)
		}
		if spec.Event == gatePostHookType && (len(cmds) != 1 || cmds[0] != "echo keep") {
			t.Fatalf("foreign completion hook was removed: %q", cmds)
		}
	}
}

func TestGateReinstallRestoresMissingCompletionEvents(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	settings := SettingsPath(home)
	bin := "/opt/amq-test/amq-remote"
	if _, err := OptInGateHook(home, settings, bin); err != nil {
		t.Fatal(err)
	}
	if _, err := hookfile.Edit(settings, nil, func(raw []byte) ([]byte, error) {
		for _, spec := range gateSpecs()[1:] {
			cut, err := hookfile.RemoveEdit(spec)(raw)
			if err != nil {
				return nil, err
			}
			if cut != nil {
				raw = cut
			}
		}
		return raw, nil
	}); err != nil {
		t.Fatal(err)
	}
	if form, err := kindForm(home, settings, HookGate); err != nil || form != HookFormStale {
		t.Fatalf("legacy gate form = %q, %v", form, err)
	}
	if changed, err := OptInGateHook(home, settings, bin); err != nil || !changed {
		t.Fatalf("reinstall = %t, %v", changed, err)
	}
	if form, err := kindForm(home, settings, HookGate); err != nil || form != HookFormCurrent {
		t.Fatalf("reinstalled gate form = %q, %v", form, err)
	}
	for _, spec := range gateSpecs() {
		if groups, err := hookfile.MarkedGroups(settings, spec); err != nil || len(groups) != 1 {
			t.Fatalf("reinstalled %s groups = %d, %v", spec.Event, len(groups), err)
		}
	}
}

func TestMissingGateBinaryFailsCompletionHook(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AM_ROOT", "")
	enableGateForTest(t, home)
	settings := SettingsPath(home)
	if _, err := OptInGateHook(home, settings, "/definitely-missing/amq-remote"); err != nil {
		t.Fatal(err)
	}
	cmds, err := hookfile.InstalledCommands(settings, gateFailureHook)
	if err != nil || len(cmds) != 1 {
		t.Fatalf("failure hook = %q, %v", cmds, err)
	}
	var stdout, stderr bytes.Buffer
	command := exec.Command("/bin/sh", "-c", cmds[0])
	command.Stdout, command.Stderr = &stdout, &stderr
	err = command.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || stdout.Len() != 0 {
		t.Fatalf("missing completion executable = %v, stdout %q, stderr %q", err, stdout.String(), stderr.String())
	}
}
