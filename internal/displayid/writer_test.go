package displayid

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestAllocateKeepsExistingAliasesStable(t *testing.T) {
	root := writerRoot(t)
	writeWriterDocument(t, root, `{"schema":1,"aliases":{}}`)
	firstTarget := Target{Root: "base", ID: testMessageID}
	first := allocateForTest(t, root, KindOwnerRecord, firstTarget)
	if first != fmt.Sprintf("OR-%04d", 1) {
		t.Fatalf("first alias = %q", first)
	}
	second := allocateForTest(t, root, KindOwnerRecord, Target{Root: "session/work", ID: testMessageID})
	if second != fmt.Sprintf("OR-%04d", 2) {
		t.Fatalf("second alias = %q", second)
	}
	standing := allocateForTest(t, root, KindStandingOrder, Target{Root: "base", ID: "standing"})
	if standing != "S1" {
		t.Fatalf("standing alias = %q", standing)
	}
	if again := allocateForTest(t, root, KindOwnerRecord, firstTarget); again != first {
		t.Fatalf("existing alias changed from %q to %q", first, again)
	}
	index, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if alias, found := index.Lookup(KindOwnerRecord, firstTarget); !found || alias != first {
		t.Fatalf("first target = %q, %v", alias, found)
	}
	if alias, found := index.Lookup(KindOwnerRecord, Target{Root: "session/work", ID: testMessageID}); !found || alias != second {
		t.Fatalf("second target = %q, %v", alias, found)
	}
	var doc struct {
		Next map[string]uint64 `json:"next"`
	}
	readWriterDocument(t, root, &doc)
	if doc.Next[string(KindOwnerRecord)] != 3 || doc.Next[string(KindStandingOrder)] != 2 {
		t.Fatalf("next = %#v", doc.Next)
	}
}

func TestAllocatePreservesWriterAndUnknownFields(t *testing.T) {
	root := writerRoot(t)
	data := []byte(`{"schema":1,"import_pending":false,"last_import_abort":{"sha256":"abc","reason":"owner stop", "aborted_at":"2026-01-02T03:04:05Z"},"next":{"owner_record":8,"standing_order":4,"question":99},"aliases":{},"future": { "nested" : [ 1, 2 ] }}`)
	writeWriterDocument(t, root, string(data))
	if alias := allocateForTest(t, root, KindOwnerRecord, Target{Root: "base", ID: testMessageID}); alias != fmt.Sprintf("OR-%04d", 8) {
		t.Fatalf("alias = %q", alias)
	}
	var before, after map[string]json.RawMessage
	if err := json.Unmarshal(data, &before); err != nil {
		t.Fatal(err)
	}
	readWriterDocument(t, root, &after)
	for _, key := range []string{"import_pending", "last_import_abort", "future"} {
		if !bytes.Equal(before[key], after[key]) {
			t.Errorf("%s changed:\nbefore %s\nafter  %s", key, before[key], after[key])
		}
	}
	if after["next"] == nil || after["aliases"] == nil {
		t.Fatalf("writer fields missing: %s", readWriterBytes(t, root))
	}
	if _, err := Load(root); err != nil {
		t.Fatalf("released reader refuses writer output: %v", err)
	}
}

func TestAllocateDefersDuringImportWithoutRewriting(t *testing.T) {
	root := writerRoot(t)
	data := `{"schema":1,"import_pending":true,"import_batch":{"sha256":"abc","max":{"owner_record":7}, "reserved_at":"2026-01-02T03:04:05Z"},"next":{"owner_record":8},"aliases":{},"future": { "raw" : true }}`
	writeWriterDocument(t, root, data)
	_, err := Allocate(root, KindOwnerRecord, Target{Root: "base", ID: testMessageID})
	if ErrorCode(err) != "unavailable" || ErrorReason(err) != "import_pending" {
		t.Fatalf("allocation error = %v", err)
	}
	if got := string(readWriterBytes(t, root)); got != data {
		t.Fatalf("pending document changed:\nbefore %s\nafter  %s", data, got)
	}
	if _, err := Load(root); err != nil {
		t.Fatalf("reader refuses pending writer fields: %v", err)
	}
}

func TestReserveCompletedBatchIsNoOp(t *testing.T) {
	root := writerRoot(t)
	digest := strings.Repeat("a", 64)
	assignments := []Assignment{{Kind: KindOwnerRecord, Number: 1, Target: Target{Root: "base", ID: testMessageID}}}
	reservedAt := time.Now().UTC()
	if err := Reserve(root, digest, assignments, nil, reservedAt); err != nil {
		t.Fatal(err)
	}
	if err := ImportBatch(root, digest, assignments, nil); err != nil {
		t.Fatal(err)
	}
	before := readWriterBytes(t, root)
	if err := Reserve(root, digest, assignments, nil, reservedAt); err != nil {
		t.Fatal(err)
	}
	if after := readWriterBytes(t, root); !bytes.Equal(after, before) {
		t.Fatalf("completed rerun rewrote sidecar at reserve:\nbefore %s\nafter  %s", before, after)
	}
	if err := ImportBatch(root, digest, assignments, nil); err != nil {
		t.Fatal(err)
	}
	if after := readWriterBytes(t, root); !bytes.Equal(after, before) {
		t.Fatalf("completed rerun rewrote sidecar at completion:\nbefore %s\nafter  %s", before, after)
	}
	if alias := allocateForTest(t, root, KindOwnerRecord, Target{Root: "base", ID: "next"}); alias != fmt.Sprintf("OR-%04d", 2) {
		t.Fatalf("allocation after completed rerun = %q", alias)
	}

	t.Run("committed alias with source-only maximum", func(t *testing.T) {
		root := writerRoot(t)
		assignments := []Assignment{{Kind: KindStandingOrder, Number: 1, Target: Target{Root: "base", ID: testMessageID}}}
		if err := Reserve(root, digest, assignments, nil, reservedAt); err != nil {
			t.Fatal(err)
		}
		if err := ImportBatch(root, digest, assignments, nil); err != nil {
			t.Fatal(err)
		}
		// Review finding: PR #2817 review: a later bundle with an imported S1 and source-only S5 left the counter at S2.
		observed := map[Kind]uint64{KindStandingOrder: 5}
		laterDigest := strings.Repeat("b", 64)
		if err := Reserve(root, laterDigest, assignments, observed, reservedAt.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		if err := ImportBatch(root, laterDigest, assignments, observed); err != nil {
			t.Fatal(err)
		}
		if alias := allocateForTest(t, root, KindStandingOrder, Target{Root: "base", ID: "after-source-only"}); alias != "S6" {
			t.Fatalf("allocation after imported S1 and source-only S5 = %q, want S6", alias)
		}
	})
}

func TestAllocateDoesNotStartNumberingWithoutSidecar(t *testing.T) {
	root := writerRoot(t)
	_, err := Allocate(root, KindOwnerRecord, Target{Root: "base", ID: testMessageID})
	if ErrorCode(err) != "unavailable" || ErrorReason(err) != "not_initialized" {
		t.Fatalf("allocation error = %v", err)
	}
	for _, name := range []string{SidecarPath, SidecarLockPath} {
		if _, err := os.Lstat(filepath.Join(root.Base(), name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("allocation created %s: %v", name, err)
		}
	}
}

func TestAllocateRecordUsesBaseForSession(t *testing.T) {
	basePath := filepath.Join(t.TempDir(), ".agent-mail")
	if err := fsq.EnsureRootDirs(basePath); err != nil {
		t.Fatal(err)
	}
	base := openDisplayRoot(t, basePath)
	writeWriterDocument(t, base, `{"schema":1,"aliases":{}}`)
	sessionPath := filepath.Join(base.Base(), "work")
	if err := fsq.EnsureRootDirs(sessionPath); err != nil {
		t.Fatal(err)
	}
	session := openDisplayRoot(t, sessionPath)
	alias, err := AllocateRecord(session, KindOwnerRecord, testMessageID)
	if err != nil || alias != fmt.Sprintf("OR-%04d", 1) {
		t.Fatalf("allocateRecord = %q, %v", alias, err)
	}
	index, err := Load(base)
	if err != nil {
		t.Fatal(err)
	}
	if got, found := index.Lookup(KindOwnerRecord, Target{Root: "session/work", ID: testMessageID}); !found || got != alias {
		t.Fatalf("session target = %q, %v", got, found)
	}
	if _, err := os.Lstat(filepath.Join(sessionPath, SidecarPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("session sidecar created: %v", err)
	}
}

// PR review: a record committed in the start-numbering window lost its alias.
func TestStartNumberingAllocatesRecordInLockedWindow(t *testing.T) {
	root := writerRoot(t)
	target := Target{Root: "base", ID: testMessageID}
	calls := 0
	done := make(chan error, 1)
	started, err := StartNumbering(root, func() (bool, error) {
		calls++
		if calls == 2 {
			go func() {
				_, err := Allocate(root, KindOwnerRecord, target)
				done <- err
			}()
		}
		return false, nil
	})
	if err != nil || !started {
		t.Fatalf("StartNumbering = %v, %v", started, err)
	}
	if calls != 2 {
		t.Fatalf("hasRecords calls = %d, want 2", calls)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	index, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if alias, found := index.Lookup(KindOwnerRecord, target); !found || alias != fmt.Sprintf("OR-%04d", 1) {
		t.Fatalf("alias = %q, %v", alias, found)
	}
}

func TestAllocateSerializesConcurrentWriters(t *testing.T) {
	root := writerRoot(t)
	writeWriterDocument(t, root, `{"schema":1,"aliases":{}}`)
	aliases := make([]string, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range aliases {
		wg.Add(1)
		go func() {
			defer wg.Done()
			aliases[i], errs[i] = Allocate(root, KindOwnerRecord, Target{Root: "base", ID: testMessageID + string(rune('a'+i))})
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if aliases[0] == aliases[1] {
		t.Fatalf("concurrent aliases collide: %q", aliases)
	}
	index, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	for i, alias := range aliases {
		target := Target{Root: "base", ID: testMessageID + string(rune('a'+i))}
		if got, found := index.Lookup(KindOwnerRecord, target); !found || got != alias {
			t.Fatalf("target %d = %q, %v, want %q", i, got, found, alias)
		}
	}
}

// CI macos-test of PR #2942: a send lost its alias because it opened the
// sidecar before it held the lock, while another writer replaced the file.
func TestAllocateOpensSidecarOnlyUnderLock(t *testing.T) {
	root := writerRoot(t)
	// Neither directory can be opened as a file, so the reason names the first
	// one that Allocate opened.
	for _, name := range []string{SidecarPath, SidecarLockPath} {
		if err := os.Mkdir(filepath.Join(root.Base(), name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_, err := Allocate(root, KindOwnerRecord, Target{Root: "base", ID: testMessageID})
	if ErrorReason(err) != "lock" {
		t.Fatalf("allocation error = %v, want the lock to be opened first", err)
	}
}

func allocateForTest(t *testing.T, root *fsq.DeliveryRoot, kind Kind, target Target) string {
	t.Helper()
	alias, err := Allocate(root, kind, target)
	if err != nil {
		t.Fatal(err)
	}
	return alias
}

func writerRoot(t *testing.T) *fsq.DeliveryRoot {
	t.Helper()
	path := t.TempDir()
	if err := fsq.EnsureRootDirs(path); err != nil {
		t.Fatal(err)
	}
	return openDisplayRoot(t, path)
}

func writeWriterDocument(t *testing.T, root *fsq.DeliveryRoot, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root.Base(), SidecarPath), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readWriterBytes(t *testing.T, root *fsq.DeliveryRoot) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root.Base(), SidecarPath))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func readWriterDocument(t *testing.T, root *fsq.DeliveryRoot, out any) {
	t.Helper()
	if err := json.Unmarshal(readWriterBytes(t, root), out); err != nil {
		t.Fatal(err)
	}
}
