package claude

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInstalledGateHookRecognizesItsBinaryAndCurrentForm(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	settings := SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"model":"fixture"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(home, "legacy-hook")
	current := filepath.Join(home, "current-hook")
	for _, bin := range []string{legacy, current} {
		if err := os.WriteFile(bin, []byte("fixture"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if changed, err := OptInGateHook(home, settings, legacy); err != nil || !changed {
		t.Fatalf("install = %v, %v", changed, err)
	}
	cmds, err := MarkedHookCommands(home, gateHookType, gateHookMarker)
	if err != nil || len(cmds) != 1 {
		t.Fatalf("installed commands = %+v, %v", cmds, err)
	}
	if got := KeptHookBin(cmds, gateHookBinRe, current); got != legacy {
		t.Fatalf("preserved installed binary = %q, want %q", got, legacy)
	}
	if got, err := kindForm(home, settings, HookGate); err != nil || got != HookFormCurrent {
		t.Fatalf("installed gate form = %q, %v", got, err)
	}
}
