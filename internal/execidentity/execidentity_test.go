package execidentity

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// A current marker written by an AMQ before markers were keyed by the
// persisted root key still marks its process current (audit 2026-11-10).
func TestListCurrentForReadsOnlyMarkerReferencedRecords(t *testing.T) {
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
	entries, err := ListCurrentFor([]CurrentRoot{{Root: base.Root, RootID: base.RootID, Handles: []string{"alpha", "beta"}}})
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

func TestListCurrentForReturnsUnreadableCurrentRecord(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	record := Record{
		Harness: launch.CodexProvider, Holder: launch.HolderIdentity{PID: 4242, ProcessStart: "current", BootID: "boot"}, StartUnix: 1,
		Root: filepath.Join(home, "root"), BaseRoot: home, Me: "alpha", RootID: "v1:root:1:2", BaseRootID: "v1:home:1:2",
	}
	valid := record
	valid.Me = "beta"
	valid.Holder = launch.HolderIdentity{PID: 4243, ProcessStart: "valid", BootID: "boot"}
	for _, current := range []Record{record, valid} {
		if err := Publish(current); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", storeName, "records", processKey(record)+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := ListCurrentFor([]CurrentRoot{{Root: record.Root, RootID: record.RootID, Handles: []string{record.Me, valid.Me}}})
	var readErr *ReadError
	if !errors.As(err, &readErr) || readErr.Kind != "record" {
		t.Fatalf("unreadable current record error = %v", err)
	}
	if len(entries) != 1 || entries[0].Record.Me != valid.Me {
		t.Fatalf("readable entries after record failure = %+v", entries)
	}
}

func TestListCurrentForSelectsPinnedRootBeforeRecords(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	first := Record{
		Harness: launch.CodexProvider, Holder: launch.HolderIdentity{PID: 4242, ProcessStart: "first", BootID: "boot"}, StartUnix: 1,
		Root: filepath.Join(home, "first"), BaseRoot: home, Me: "alpha", RootID: "v1:first:1:2", BaseRootID: "v1:home:1:2",
	}
	second := first
	second.Root = filepath.Join(home, "second")
	second.RootID = "v1:second:1:2"
	second.Holder = launch.HolderIdentity{PID: 4243, ProcessStart: "second", BootID: "boot"}
	for _, record := range []Record{first, second} {
		if err := Publish(record); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := ListCurrentFor([]CurrentRoot{{Root: first.Root, RootID: first.RootID, Handles: []string{"alpha"}}})
	if err != nil || len(entries) != 1 || entries[0].Record.RootID != first.RootID {
		t.Fatalf("pinned current entries = %+v, err %v", entries, err)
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
	currentEntries, err := ListCurrentFor([]CurrentRoot{{Root: r.Root, RootID: r.RootID, Handles: []string{r.Me}}})
	if err != nil || len(currentEntries) != 1 || !currentEntries[0].Current {
		t.Fatalf("current-only entries = %+v, err %v", currentEntries, err)
	}
}
