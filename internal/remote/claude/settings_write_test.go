package claude

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/hookfile"
)

// Regression: on 2026-11-05 the approval hook left a settings.json because
// another writer replaced the file with its own copy while an edit was in
// flight. An install that another writer finishes first keeps both
// entries: the writer reads the file again before its rename and applies
// its edit to what it finds.
func TestConcurrentInstallsKeepBothEntries(t *testing.T) {
	home := t.TempDir()
	path := SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"model":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, "bin", "amq-remote")
	approval := hookfile.ReplaceEdit(permissionSpec, permissionHookEntry(home, bin, permissionHookType))
	other := true
	_, err := hookfile.Edit(path, permissionSpec.Seed(), func(raw []byte) ([]byte, error) {
		if other {
			// The other install renames its file between this read and
			// this rename.
			other = false
			theirs, err := hookfile.ReplaceEdit(stopHook, stopHookEntry(home, bin, stopHookType))(raw)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, theirs, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return approval(raw)
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, state := range map[string]func(string) (string, error){"approval": PermissionHookState, "stop": StopHookStateAt} {
		if got, err := state(path); err != nil || got != HookPresent {
			t.Errorf("%s hook = %q, %v; want both installs kept", name, got, err)
		}
	}
}

// The opt-in record gained the prompt hook's fields; a record an earlier
// release wrote, with none of them, reads the same for its own hooks, and
// the prompt install keeps them.
func TestEarlierOptInRecordReadsTheSame(t *testing.T) {
	home := t.TempDir()
	path := SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := optInPath(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	earlier := `{"settings":"` + hookfile.Canonical(path) + `","approval":{"bin":"/opt/amq-remote"},"stop_removed":true}` + "\n"
	if err := os.WriteFile(file, []byte(earlier), 0o600); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		in, err := ReadHookOptIn(path)
		if err != nil || !in.Has(HookApproval) || in.Approval.Bin != "/opt/amq-remote" || in.Removed(HookApproval) ||
			in.Has(HookStop) || !in.Removed(HookStop) {
			t.Fatalf("%s: opt-in = %+v, %v; want the approval opt-in and the Stop removal", when, in, err)
		}
	}
	check("earlier record")
	if in, _ := ReadHookOptIn(path); in.Has(HookPrompt) || in.Removed(HookPrompt) {
		t.Fatalf("earlier record has a prompt opt-in: %+v", in)
	}
	if _, err := OptInPromptHook(home, path, filepath.Join(home, "amq-remote")); err != nil {
		t.Fatal(err)
	}
	check("after the prompt install")
}

// Review of the hook installers: an edit made a 0644 settings file 0600.
func TestHookInstallKeepsTheSettingsFileMode(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OptInPermissionHook(home, path, "/opt/amq-remote"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("mode after install = %v, %v; want 0644", info.Mode().Perm(), err)
	}
}

// Review of the kept hook binary: whether a repair kept the installed
// binary depended on the process PATH, so a machine agent started without
// it replaced a working stable install.
func TestEnsureKeepsAnInstalledBinaryOffPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", filepath.Join(home, "empty"))
	path := SettingsPath(home)
	installed, other := filepath.Join(home, "opt", "amq-remote"), filepath.Join(home, "bin", "amq-remote")
	for _, bin := range []string{installed, other} {
		if err := os.MkdirAll(filepath.Dir(bin), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bin, nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := OptInPermissionHook(home, path, installed); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if err := os.WriteFile(path, bytes.Replace(raw, []byte(`claude permission-hook"`), []byte(`claude permission-hook --wait 600"`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsurePermissionHook(home, path, other); err != nil {
		t.Fatal(err)
	}
	if cmd, _ := PermissionHookCommand(path); !strings.HasSuffix(cmd, "'"+installed+"' claude permission-hook") {
		t.Fatalf("repaired hook %q; want it to keep %s", cmd, installed)
	}
}
