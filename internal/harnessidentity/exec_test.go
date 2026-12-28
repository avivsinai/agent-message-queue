package harnessidentity

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A current marker written by an AMQ before markers were keyed by the
// persisted root key still marks its process current (audit 2026-11-10).
func TestExecListCurrentForReadsOnlyMarkerReferencedRecords(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	base := ExecRecord{
		Harness: "codex", StartUnix: 1,
		Root: filepath.Join(home, "root"), BaseRoot: filepath.Join(home, "root"), Me: "alpha",
		RootID: "v1:abc:1:2", BaseRootID: "v1:abc:1:2",
	}
	old := base
	old.Holder = HolderIdentity{PID: 4242, ProcessStart: "old", BootID: "boot"}
	current := base
	current.Holder = HolderIdentity{PID: 4243, ProcessStart: "current", BootID: "boot"}
	other := base
	other.Me = "beta"
	other.Holder = HolderIdentity{PID: 4244, ProcessStart: "other", BootID: "boot"}
	for _, record := range []ExecRecord{old, current, other} {
		if err := ExecPublish(record); err != nil {
			t.Fatal(err)
		}
	}
	// Damage to a historical record cannot affect the current-only read.
	if err := os.WriteFile(filepath.Join(home, ".amq", execLayout.name, "records", execProcessKey(old)+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := ExecListCurrentFor([]ExecCurrentRoot{{Root: base.Root, RootID: base.RootID, Handles: []string{"alpha", "beta"}}})
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if !entry.Current {
			t.Fatalf("historical entry returned: %+v", entry)
		}
		got[execProcessKey(entry.Record)] = true
	}
	if len(entries) != 2 || !got[execProcessKey(current)] || !got[execProcessKey(other)] || got[execProcessKey(old)] {
		t.Fatalf("current entries = %+v", entries)
	}
}

func TestExecListCurrentForReturnsUnreadableCurrentRecord(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	record := ExecRecord{
		Harness: "codex", Holder: HolderIdentity{PID: 4242, ProcessStart: "current", BootID: "boot"}, StartUnix: 1,
		Root: filepath.Join(home, "root"), BaseRoot: home, Me: "alpha", RootID: "v1:root:1:2", BaseRootID: "v1:home:1:2",
	}
	valid := record
	valid.Me = "beta"
	valid.Holder = HolderIdentity{PID: 4243, ProcessStart: "valid", BootID: "boot"}
	for _, current := range []ExecRecord{record, valid} {
		if err := ExecPublish(current); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", execLayout.name, "records", execProcessKey(record)+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := ExecListCurrentFor([]ExecCurrentRoot{{Root: record.Root, RootID: record.RootID, Handles: []string{record.Me, valid.Me}}})
	var readErr *ExecReadError
	if !errors.As(err, &readErr) || readErr.Kind != "record" {
		t.Fatalf("unreadable current record error = %v", err)
	}
	if len(entries) != 1 || entries[0].Record.Me != valid.Me {
		t.Fatalf("readable entries after record failure = %+v", entries)
	}
}

func TestExecListCurrentForSelectsPinnedRootBeforeRecords(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	first := ExecRecord{
		Harness: "codex", Holder: HolderIdentity{PID: 4242, ProcessStart: "first", BootID: "boot"}, StartUnix: 1,
		Root: filepath.Join(home, "first"), BaseRoot: home, Me: "alpha", RootID: "v1:first:1:2", BaseRootID: "v1:home:1:2",
	}
	second := first
	second.Root = filepath.Join(home, "second")
	second.RootID = "v1:second:1:2"
	second.Holder = HolderIdentity{PID: 4243, ProcessStart: "second", BootID: "boot"}
	for _, record := range []ExecRecord{first, second} {
		if err := ExecPublish(record); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := ExecListCurrentFor([]ExecCurrentRoot{{Root: first.Root, RootID: first.RootID, Handles: []string{"alpha"}}})
	if err != nil || len(entries) != 1 || entries[0].Record.RootID != first.RootID {
		t.Fatalf("pinned current entries = %+v, err %v", entries, err)
	}
}

func TestExecListReadsCurrentMarkerUnderLegacyKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	r := ExecRecord{
		Harness: "claude", Holder: HolderIdentity{PID: 4242, ProcessStart: "start", BootID: "boot"},
		StartUnix: 1, Root: filepath.Join(home, "root"), BaseRoot: filepath.Join(home, "root"), Me: "alpha",
		RootID: "v1:abc:1:2", BaseRootID: "v1:abc:1:2",
	}
	if err := ExecPublish(r); err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(home, ".amq", execLayout.name, "current")
	sum := sha256.Sum256([]byte(r.RootID + "\x00" + r.Me))
	if err := os.Rename(filepath.Join(current, currentMarkerKey(r.Root, r.RootID, r.Me)+".json"), filepath.Join(current, hex.EncodeToString(sum[:16])+".json")); err != nil {
		t.Fatal(err)
	}
	entries, err := ExecList()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || !entries[0].Current {
		t.Fatalf("entries = %+v, want one current entry", entries)
	}
	entry, isCurrent, err := LookupProcess(r.Holder)
	if err != nil || !isCurrent || entry.Record.Me != r.Me {
		t.Fatalf("direct process lookup = %+v, current = %v, %v", entry, isCurrent, err)
	}
	currentEntries, err := ExecListCurrentFor([]ExecCurrentRoot{{Root: r.Root, RootID: r.RootID, Handles: []string{r.Me}}})
	if err != nil || len(currentEntries) != 1 || !currentEntries[0].Current {
		t.Fatalf("current-only entries = %+v, err %v", currentEntries, err)
	}
}
