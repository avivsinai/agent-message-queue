package permlearn

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

func openSettingsRegistryForTest(t *testing.T) *SettingsRuleRegistry {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(amqhome.Under(home), 0o700); err != nil {
		t.Fatal(err)
	}
	registry, err := OpenSettingsRuleRegistry(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	return registry
}

func TestSettingsRuleRegistrySharesAcrossQueueRoots(t *testing.T) {
	registry := openSettingsRegistryForTest(t)
	path := filepath.Join(t.TempDir(), "settings.json")
	rule := "Running Bash with exactly `go test` in project `/work/api` is allowed: the owner approved this exact action."
	firstRoot, secondRoot := openRecordRoot(t), openRecordRoot(t)
	first := SettingsRuleReference(firstRoot, "pattern")
	second := SettingsRuleReference(secondRoot, "pattern")
	if first == second {
		t.Fatal("queue roots share a reference")
	}
	if err := registry.BeginSettingsRuleWrite(path, rule, first); err != nil {
		t.Fatal(err)
	}
	state, err := registry.read()
	if err != nil || state.Rules[settingsRuleKey(path, rule)].Added {
		t.Fatalf("write intent became ownership: %+v, %v", state.Rules, err)
	}
	if err := registry.FinishSettingsRuleWrite(path, rule, first, true); err != nil {
		t.Fatal(err)
	}
	if err := registry.BeginSettingsRuleWrite(path, rule, second); err != nil {
		t.Fatal(err)
	}
	if err := registry.FinishSettingsRuleWrite(path, rule, second, false); err != nil {
		t.Fatal(err)
	}
	remove, reason, err := registry.SettingsRuleForgetAction(path, rule, first)
	if err != nil || remove || reason != AutoAllowForgetShared {
		t.Fatalf("first shared forget = %v %q %v", remove, reason, err)
	}
	if err := registry.CommitSettingsRuleForget(path, rule, first); err != nil {
		t.Fatal(err)
	}
	remove, reason, err = registry.SettingsRuleForgetAction(path, rule, second)
	if err != nil || !remove || reason != AutoAllowForgetNone {
		t.Fatalf("last shared forget = %v %q %v", remove, reason, err)
	}
}

func TestSettingsRuleRegistryPreservesPendingAndPreexisting(t *testing.T) {
	registry := openSettingsRegistryForTest(t)
	path := filepath.Join(t.TempDir(), "settings.json")
	rule := "Running Bash with exactly `go test` in project `/work/api` is allowed: the owner approved this exact action."
	root := openRecordRoot(t)
	pending := SettingsRuleReference(root, "pending")
	if err := registry.BeginSettingsRuleWrite(path, rule, pending); err != nil {
		t.Fatal(err)
	}
	remove, _, err := registry.SettingsRuleForgetAction(path, rule, pending)
	if err != nil || remove {
		t.Fatalf("pending write authorized removal: %v %v", remove, err)
	}
	preexisting := SettingsRuleReference(root, "preexisting")
	preexistingPath := filepath.Join(t.TempDir(), "settings.json")
	if err := registry.BeginSettingsRuleWrite(preexistingPath, rule, preexisting); err != nil {
		t.Fatal(err)
	}
	if err := registry.FinishSettingsRuleWrite(preexistingPath, rule, preexisting, false); err != nil {
		t.Fatal(err)
	}
	remove, _, err = registry.SettingsRuleForgetAction(preexistingPath, rule, preexisting)
	if err != nil || remove {
		t.Fatalf("pre-existing rule authorized removal: %v %v", remove, err)
	}
}

func TestSettingsRuleRegistryFailsClosedOnCorruptionAndLock(t *testing.T) {
	registry := openSettingsRegistryForTest(t)
	path := filepath.Join(t.TempDir(), "settings.json")
	rule := "Running Bash with exactly `go test` in project `/work/api` is allowed: the owner approved this exact action."
	if _, err := registry.root.WriteFileAtomic("extensions/permlearn", "settings-rules.json", []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.SettingsRuleForgetAction(path, rule, "reference"); err == nil {
		t.Fatal("corrupt registry authorized a decision")
	}
	if err := os.Remove(filepath.Join(registry.root.Base(), "extensions/permlearn/settings-rules.json")); err != nil {
		t.Fatal(err)
	}
	held, err := registry.root.OpenLockFile("extensions/permlearn", "settings-rules.lock", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	locked, err := lock.TryLock(held)
	if err != nil || !locked {
		t.Fatalf("registry lock = %v %v", locked, err)
	}
	defer func() { _ = lock.Unlock(held) }()
	if err := registry.BeginSettingsRuleWrite(path, rule, "reference"); !errors.Is(err, ErrRecordLockBusy) {
		t.Fatalf("busy registry write = %v", err)
	}
}
