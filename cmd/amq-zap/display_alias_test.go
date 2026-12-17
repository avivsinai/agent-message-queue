//go:build darwin || linux

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
)

func displayAliasBytes() []byte {
	return []byte(`{"schema":1,"import_pending":false,"next":{"owner_record":13,"question":1,"standing_order":1},"aliases":{"owner_record":{},"question":{},"standing_order":{}}}`)
}

func TestOfflineExportImportDisplayAlias(t *testing.T) {
	base, _ := slot(t, func(root string) {
		put(t, filepath.Join(root, "meta", "display-aliases.json"), displayAliasBytes())
		put(t, filepath.Join(root, "meta", "display-aliases.lock"), nil)
	})
	archive := filepath.Join(t.TempDir(), "root.tar")
	if _, err := offline("export", base, archive, ""); err != nil {
		t.Fatalf("export: %v", err)
	}
	input, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	manifest, _, err := zapstate.Read(input, nil, archiveClassify)
	_ = input.Close()
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	found := false
	for _, entry := range manifest.Entries {
		if entry.Path == "meta/display-aliases.json" && entry.Class == "display_alias" {
			found = true
		}
		if entry.Path == "meta/display-aliases.lock" {
			t.Fatal("local alias lock entered archive")
		}
	}
	if !found || len(manifest.Roots) != 1 || len(manifest.Roots[0].Mailboxes) != 0 {
		t.Fatalf("alias archive membership = %#v", manifest.Roots)
	}

	destination, control := slot(t, nil)
	if _, err := offline("import", destination, archive, ""); err != nil {
		t.Fatalf("import: %v", err)
	}
	staged, err := os.Open(filepath.Join(control, "offline.tar"))
	if err != nil {
		t.Fatal(err)
	}
	var got []byte
	_, _, err = zapstate.Read(staged, func(entry zapstate.Entry, data []byte) error {
		if entry.Path == "meta/display-aliases.json" {
			got = data
		}
		return nil
	}, archiveClassify)
	_ = staged.Close()
	if err != nil || !bytes.Equal(got, displayAliasBytes()) {
		t.Fatalf("imported aliases = %q, %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(destination, "meta", "display-aliases.lock")); !os.IsNotExist(err) {
		t.Fatalf("local alias lock moved: %v", err)
	}
}

func TestOfflineImportRefusesOccupiedDisplayAlias(t *testing.T) {
	base, _ := slot(t, func(root string) {
		put(t, filepath.Join(root, "meta", "display-aliases.json"), displayAliasBytes())
	})
	archive := filepath.Join(t.TempDir(), "root.tar")
	if _, err := offline("export", base, archive, ""); err != nil {
		t.Fatal(err)
	}
	destination, _ := slot(t, func(root string) {
		put(t, filepath.Join(root, "meta", "display-aliases.json"), displayAliasBytes())
	})
	if _, err := offline("import", destination, archive, ""); err == nil {
		t.Fatal("import replaced an existing alias sidecar")
	}
}

func TestBuildRootPlanPlacesDisplayAlias(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	b, err := fsq.OpenDeliveryRoot(root, mustSnapshot(t, root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	archive := buildRootArchive(t, "work", "aabbccddeeff00112233445566778899", map[string][]byte{"meta/display-aliases.json": displayAliasBytes()})
	incoming, _, err := zapstate.Read(bytes.NewReader(archive), nil, zapstate.Classify)
	if err != nil {
		t.Fatal(err)
	}
	parked := &zapstate.Manifest{Schema: zapstate.Schema, Env: "work", Incarnation: "aabbccddeeff00112233445566778899", Roots: incoming.Roots}
	id := prepareIdentity{Tx: "00112233445566778899aabbccddeeff", Digest: strings.Repeat("1", 64), Nonce: strings.Repeat("2", 32), Epoch: 1}
	archivePath := filepath.Join(t.TempDir(), "root.tar")
	put(t, archivePath, archive)
	plan, err := buildRootPlan(b, b, id, parked, incoming, archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Entries) != 1 || plan.Entries[0].Op != "place" || plan.Entries[0].Target != "meta/display-aliases.json" {
		t.Fatalf("alias plan = %+v", plan.Entries)
	}
	staged, err := os.ReadFile(filepath.Join(root, stageRel(id.Tx, "stage", "meta/display-aliases.json")))
	if err != nil || !bytes.Equal(staged, displayAliasBytes()) {
		t.Fatalf("staged aliases = %q, %v", staged, err)
	}
}

func TestOfflineExportRefusesFutureDisplayAlias(t *testing.T) {
	base, _ := slot(t, func(root string) {
		put(t, filepath.Join(root, "meta", "display-aliases.json"), []byte(`{"schema":2}`))
	})
	archive := filepath.Join(t.TempDir(), "root.tar")
	if _, err := offline("export", base, archive, ""); err == nil || !strings.Contains(err.Error(), "meta/display-aliases.json") {
		t.Fatalf("future sidecar export error = %v", err)
	}
	if _, err := os.Lstat(archive); !os.IsNotExist(err) {
		t.Fatalf("future sidecar created archive: %v", err)
	}
}

func TestOfflineExportRefusesSessionDisplayAliasLock(t *testing.T) {
	base, _ := slot(t, func(root string) {
		if err := fsq.EnsureRootDirs(filepath.Join(root, "work")); err != nil {
			t.Fatal(err)
		}
		put(t, filepath.Join(root, "work", "meta", "display-aliases.lock"), nil)
	})
	archive := filepath.Join(t.TempDir(), "root.tar")
	if _, err := offline("export", base, archive, ""); err == nil || !strings.Contains(err.Error(), "display-aliases.lock") {
		t.Fatalf("session lock export error = %v", err)
	}
}

func TestDisplayAliasLeavesSourceDuringRetirement(t *testing.T) {
	root := zapstate.Root{Key: "base", Namespace: "source"}
	entry, err := zapstate.Classify(root, "meta/display-aliases.json", displayAliasBytes())
	if err != nil {
		t.Fatal(err)
	}
	live := &zapstate.Manifest{Schema: zapstate.Schema, Env: "work", Incarnation: "one", Roots: []zapstate.Root{root}, Entries: []zapstate.Entry{entry}}
	saved := &zapstate.Manifest{Schema: zapstate.Schema, Env: "work", Incarnation: "one", Roots: []zapstate.Root{root}, Entries: []zapstate.Entry{entry}}
	remove, err := retirementPlan(live, saved)
	if err != nil || len(remove) != 1 || remove[0].Path != "meta/display-aliases.json" {
		t.Fatalf("retirement removal = %#v, %v", remove, err)
	}
}
