package execidentity

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// A current marker written by an AMQ before markers were keyed by the
// persisted root key still marks its process current (audit 2026-11-10).
func TestListCurrentReadsOnlyMarkerReferencedRecords(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	base := Record{
		Harness: launch.CodexProvider, StartUnix: 1,
		Root: filepath.Join(home, "root"), BaseRoot: filepath.Join(home, "root"), Me: "alpha",
		RootID: "v1:abc:1:2", BaseRootID: "v1:abc:1:2",
	}
	old := base
	old.Holder = launch.HolderIdentity{PID: 4242, ProcessStart: "old", BootID: "boot"}
	current := base
	current.Holder = launch.HolderIdentity{PID: 4243, ProcessStart: "current", BootID: "boot"}
	other := base
	other.Me = "beta"
	other.Holder = launch.HolderIdentity{PID: 4244, ProcessStart: "other", BootID: "boot"}
	for _, record := range []Record{old, current, other} {
		if err := Publish(record); err != nil {
			t.Fatal(err)
		}
	}
	// Damage to a historical record cannot affect the current-only read.
	if err := os.WriteFile(filepath.Join(home, ".amq", storeName, "records", processKey(old)+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := ListCurrent()
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if !entry.Current {
			t.Fatalf("historical entry returned: %+v", entry)
		}
		got[processKey(entry.Record)] = true
	}
	if len(entries) != 2 || !got[processKey(current)] || !got[processKey(other)] || got[processKey(old)] {
		t.Fatalf("current entries = %+v", entries)
	}
}

func TestListReadsCurrentMarkerUnderLegacyKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	r := Record{
		Harness: launch.ClaudeProvider, Holder: launch.HolderIdentity{PID: 4242, ProcessStart: "start", BootID: "boot"},
		StartUnix: 1, Root: filepath.Join(home, "root"), BaseRoot: filepath.Join(home, "root"), Me: "alpha",
		RootID: "v1:abc:1:2", BaseRootID: "v1:abc:1:2",
	}
	if err := Publish(r); err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(home, ".amq", storeName, "current")
	sum := sha256.Sum256([]byte(r.RootID + "\x00" + r.Me))
	if err := os.Rename(filepath.Join(current, currentKey(r)+".json"), filepath.Join(current, hex.EncodeToString(sum[:16])+".json")); err != nil {
		t.Fatal(err)
	}
	entries, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || !entries[0].Current {
		t.Fatalf("entries = %+v, want one current entry", entries)
	}
	currentEntries, err := ListCurrent()
	if err != nil || len(currentEntries) != 1 || !currentEntries[0].Current {
		t.Fatalf("current-only entries = %+v, err %v", currentEntries, err)
	}
}
