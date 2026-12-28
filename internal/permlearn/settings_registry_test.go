package permlearn

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

func openSettingsRegistryForTest(t *testing.T, settingsPath string) *SettingsRuleRegistry {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	registry, err := OpenSettingsRuleRegistry(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	return registry
}

func TestSettingsRuleRegistrySharesAcrossQueueRoots(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	registry := openSettingsRegistryForTest(t, path)
	rule := "Running Bash with exactly `go test` in project `/work/api` is allowed: the owner approved this exact action."
	firstRoot, secondRoot := openRecordRoot(t), openRecordRoot(t)
	first := SettingsRuleReference(firstRoot, "pattern")
	second := SettingsRuleReference(secondRoot, "pattern")
	if first == second {
		t.Fatal("queue roots share a reference")
	}
	if err := registry.BeginSettingsRuleWrite(path, rule, first, false); err != nil {
		t.Fatal(err)
	}
	state, err := registry.read()
	if err != nil || state.Rules[settingsRuleKey(path, rule)].Added {
		t.Fatalf("write intent became ownership: %+v, %v", state.Rules, err)
	}
	if err := registry.FinishSettingsRuleWrite(path, rule, first, true); err != nil {
		t.Fatal(err)
	}
	if err := registry.BeginSettingsRuleWrite(path, rule, second, false); err != nil {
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

// Bead agent-message-queue-e4lw.1 review finding: registry intent and finalization must recheck authorization after lock waits.
func TestSettingsRuleRegistryPostLockRefusalWritesNoIntent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	registry := openSettingsRegistryForTest(t, path)
	rule := "Running Bash with exactly `go test` in project `/work/api` is allowed: the owner approved this exact action."
	root := openRecordRoot(t)
	expired := errors.New("expired after lock wait")
	err := registry.BeginSettingsRuleWrite(path, rule, SettingsRuleReference(root, "pattern"), false, func() (time.Time, error) {
		return time.Time{}, expired
	})
	if !errors.Is(err, expired) {
		t.Fatalf("post-lock registry refusal = %v", err)
	}
	state, err := registry.read()
	if err != nil || len(state.Rules) != 0 {
		t.Fatalf("post-lock refusal wrote registry intent: %+v, %v", state.Rules, err)
	}
	reference := SettingsRuleReference(root, "pattern")
	if err := registry.BeginSettingsRuleWrite(path, rule, reference, false); err != nil {
		t.Fatal(err)
	}
	if err := registry.FinishSettingsRuleWrite(path, rule, reference, false, func() (time.Time, error) {
		return time.Time{}, expired
	}); !errors.Is(err, expired) {
		t.Fatalf("post-lock registry finish = %v", err)
	}
	state, err = registry.read()
	entry := state.Rules[settingsRuleKey(path, rule)]
	if err != nil || entry == nil || !entry.Pending[reference] || entry.References[reference] {
		t.Fatalf("post-lock finish changed recovery evidence: %+v, %v", entry, err)
	}
}

func TestSettingsRuleRegistryPreservesPendingAndPreexisting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	registry := openSettingsRegistryForTest(t, path)
	rule := "Running Bash with exactly `go test` in project `/work/api` is allowed: the owner approved this exact action."
	root := openRecordRoot(t)
	pending := SettingsRuleReference(root, "pending")
	if err := registry.BeginSettingsRuleWrite(path, rule, pending, false); err != nil {
		t.Fatal(err)
	}
	remove, _, err := registry.SettingsRuleForgetAction(path, rule, pending)
	if err != nil || remove {
		t.Fatalf("pending write authorized removal: %v %v", remove, err)
	}
	preexisting := SettingsRuleReference(root, "preexisting")
	preexistingPath := filepath.Join(t.TempDir(), "settings.json")
	preexistingRegistry := openSettingsRegistryForTest(t, preexistingPath)
	if err := preexistingRegistry.BeginSettingsRuleWrite(preexistingPath, rule, preexisting, false); err != nil {
		t.Fatal(err)
	}
	if err := preexistingRegistry.FinishSettingsRuleWrite(preexistingPath, rule, preexisting, false); err != nil {
		t.Fatal(err)
	}
	remove, _, err = preexistingRegistry.SettingsRuleForgetAction(preexistingPath, rule, preexisting)
	if err != nil || remove {
		t.Fatalf("pre-existing rule authorized removal: %v %v", remove, err)
	}
}

func TestSettingsIdentityReplacementsSurviveRulesAndStayBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	registry := openSettingsRegistryForTest(t, path)
	rule := "Running Bash with exactly `go test` in project `/work/api` is allowed: the owner approved this exact action."
	root := openRecordRoot(t)
	reference := SettingsRuleReference(root, "pattern")
	if err := registry.BeginSettingsRuleWrite(path, rule, reference, true); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 80; i++ {
		from := AutoAllowFileIdentity{Exists: true, Device: 1, Inode: uint64(2*i + 1)}
		to := AutoAllowFileIdentity{Exists: true, Device: 1, Inode: uint64(2*i + 2)}
		if err := RecordSettingsIdentityReplacement(path, from, to); err != nil {
			t.Fatal(err)
		}
	}
	state, err := registry.read()
	if err != nil || len(state.Replacements) != maxSettingsIdentityTransitions {
		t.Fatalf("replacement count = %d, %v", len(state.Replacements), err)
	}
	if state.Replacements[0].From.Inode != 33 {
		t.Fatalf("oldest retained transition = %+v", state.Replacements[0])
	}
	if err := registry.CommitSettingsRuleForget(path, rule, reference); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(SettingsRuleRegistryPath(path)); err != nil {
		t.Fatalf("sidecar was deleted with live identity transitions: %v", err)
	}
	accepted, err := SettingsIdentityReplacementAccepted(path,
		AutoAllowFileIdentity{Exists: true, Device: 1, Inode: 33}, AutoAllowFileIdentity{Exists: true, Device: 1, Inode: 34})
	if err != nil || !accepted {
		t.Fatalf("retained transition was not accepted: %t, %v", accepted, err)
	}
	dropped, err := SettingsIdentityReplacementAccepted(path,
		AutoAllowFileIdentity{Exists: true, Device: 1, Inode: 1}, AutoAllowFileIdentity{Exists: true, Device: 1, Inode: 2})
	if err != nil || dropped {
		t.Fatalf("dropped transition was accepted: %t, %v", dropped, err)
	}
}

func TestSettingsRuleRegistryDropsRetiredAddIntent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	registry := openSettingsRegistryForTest(t, path)
	rule := "Running Bash with exactly `go test` in project `/work/api` is allowed: the owner approved this exact action."
	root := openRecordRoot(t)
	owner := SettingsRuleReference(root, "owner")
	readded := SettingsRuleReference(root, "readded")
	if err := registry.BeginSettingsRuleWrite(path, rule, owner, false); err != nil {
		t.Fatal(err)
	}
	if err := registry.FinishSettingsRuleWrite(path, rule, owner, false); err != nil {
		t.Fatal(err)
	}
	if err := registry.BeginSettingsRuleWrite(path, rule, readded, true); err != nil {
		t.Fatal(err)
	}
	if err := registry.CommitSettingsRuleForget(path, rule, readded); err != nil {
		t.Fatal(err)
	}
	// The owner re-added the rule before this queue's replay found it present.
	if err := registry.BeginSettingsRuleWrite(path, rule, readded, false); err != nil {
		t.Fatal(err)
	}
	if err := registry.FinishSettingsRuleWrite(path, rule, readded, false); err != nil {
		t.Fatal(err)
	}
	if err := registry.CommitSettingsRuleForget(path, rule, owner); err != nil {
		t.Fatal(err)
	}
	remove, reason, err := registry.SettingsRuleForgetAction(path, rule, readded)
	if err != nil || remove || reason != AutoAllowForgetPreexisting {
		t.Fatalf("owner re-added rule became removable AMQ ownership: %t, %q, %v", remove, reason, err)
	}
}

func TestSettingsRuleRegistryFailsClosedOnCorruptionAndLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	registry := openSettingsRegistryForTest(t, path)
	rule := "Running Bash with exactly `go test` in project `/work/api` is allowed: the owner approved this exact action."
	if _, err := registry.root.WriteFileAtomic(".", settingsRegistryFilename, []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.SettingsRuleForgetAction(path, rule, "reference"); err == nil {
		t.Fatal("corrupt registry authorized a decision")
	}
	if err := os.Remove(SettingsRuleRegistryPath(path)); err != nil {
		t.Fatal(err)
	}
	held, err := registry.root.OpenLockFile(".", settingsRegistryLockname, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	locked, err := lock.TryLock(held)
	if err != nil || !locked {
		t.Fatalf("registry lock = %v %v", locked, err)
	}
	defer func() { _ = lock.Unlock(held) }()
	if err := registry.BeginSettingsRuleWrite(path, rule, "reference", false); !errors.Is(err, ErrRecordLockBusy) {
		t.Fatalf("busy registry write = %v", err)
	}
}
