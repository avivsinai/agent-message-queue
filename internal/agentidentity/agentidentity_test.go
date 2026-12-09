package agentidentity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

func TestParseDropsWrongTypeLaunchFacts(t *testing.T) {
	for _, launch := range []string{`"text"`, `{"role":1}`} {
		t.Run(launch, func(t *testing.T) {
			data := []byte(`{"schema":1,"handle":"reviewer","harness":"pi","launch":` + launch + `,"observed_at":"2026-12-08T21:00:00Z"}`)
			record, err := Parse(data, "reviewer")
			if err != nil || record.Harness != "pi" || record.Launch != nil {
				t.Fatalf("record = %+v, err = %v; optional launch must not reject identity", record, err)
			}
		})
	}
}

// Bead agent-message-queue-t97.4 (Pro findings 6 and 7): two starts must
// leave one coherent record, and a publication must never recreate a
// mailbox that cleanup removed.
func TestPublishReplacesAndNeverCreatesAMailbox(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "reviewer"); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()

	start := time.Date(2026, 10, 23, 6, 0, 0, 0, time.UTC)
	second := New("reviewer", "agy", "amq-acp", start.Add(time.Minute))
	second.Launch = &LaunchFacts{Role: "coder", Cwd: "/work/team", Model: "provider/model:high"}
	for _, rec := range []Record{New("reviewer", "claude", "", start), second} {
		if err := Publish(deliveryRoot, rec); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Read(root, "reviewer")
	if err != nil || !reflect.DeepEqual(got, second) {
		t.Fatalf("record = %+v err=%v, want the second start", got, err)
	}

	if err := Publish(deliveryRoot, New("cleaned", "claude", "", start)); err == nil {
		t.Fatal("publish into a missing mailbox succeeded")
	}
	if _, err := os.Lstat(filepath.Join(root, "agents", "cleaned")); !os.IsNotExist(err) {
		t.Fatalf("publish created the missing mailbox: %v", err)
	}

	// Display-only facts must not cost the mailbox its identity.
	second.Launch = &LaunchFacts{Role: "coder", Cwd: "/work/team", Model: strings.Repeat("m", 257)}
	encoded, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	got, err = Parse(encoded, "reviewer")
	if err != nil || got.Harness != second.Harness || got.Launch == nil || got.Launch.Model != "" || got.Launch.Role != "coder" {
		t.Fatalf("invalid display facts changed the identity: %+v, err=%v", got, err)
	}
}

// PR #2004 maintainer review: prior launch facts must come from the root
// authenticated by the attach writer, not the same path after a root swap.
func TestReadPinnedUsesTheAuthorizedRootAfterSwap(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "session1")
	decoy := t.TempDir()
	for _, dir := range []string{root, decoy} {
		if err := fsq.EnsureAgentDirs(dir, "claude"); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(dir, cwd, model string) {
		t.Helper()
		identity, err := fsq.SnapshotDeliveryRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		deliveryRoot, err := fsq.OpenDeliveryRoot(dir, identity)
		if err != nil {
			t.Fatal(err)
		}
		record := New("claude", "pi", "", time.Date(2026, 12, 9, 1, 0, 0, 0, time.UTC))
		record.Launch = &LaunchFacts{Role: "lead", Cwd: cwd, Model: model}
		if err := Publish(deliveryRoot, record); err != nil {
			_ = deliveryRoot.Close()
			t.Fatal(err)
		}
		if err := deliveryRoot.Close(); err != nil {
			t.Fatal(err)
		}
	}
	publish(root, "/authorized", "provider/model:good")
	publish(decoy, "/unverified", "provider/model:wrong")
	rootID, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	baseID, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(sessionguard.EnvRoot, root)
	t.Setenv(sessionguard.EnvBaseRoot, base)
	t.Setenv(sessionguard.EnvSession, "session1")
	t.Setenv(sessionguard.EnvRootID, rootID)
	t.Setenv(sessionguard.EnvBaseRootID, baseID)
	ambientReads := 0
	previousFault := afterAmbientReadForTest
	restoreFault := func() { afterAmbientReadForTest = previousFault }
	t.Cleanup(restoreFault)
	afterAmbientReadForTest = func() {
		ambientReads++
		if ambientReads != 1 {
			t.Fatalf("ambient identity read after the pin check")
		}
		// Return the authorized root to its path after the old caller has
		// read the decoy but before it verifies the delivery-root capability.
		for _, rename := range [][2]string{{root, decoy}, {root + ".authorized", root}} {
			if err := os.Rename(rename[0], rename[1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.Rename(root, root+".authorized"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(decoy, root); err != nil {
		t.Fatal(err)
	}
	untrusted, err := Read(root, "claude")
	if err != nil || untrusted.Launch == nil || untrusted.Launch.Model != "provider/model:wrong" {
		t.Fatalf("root-swap control = %+v, launch=%+v, err=%v, ambientReads=%d; want the decoy facts", untrusted, untrusted.Launch, err, ambientReads)
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()
	if err := sessionguard.VerifyEnvPinOn(deliveryRoot); err != nil {
		t.Fatal(err)
	}
	pinned, err := ReadPinned(deliveryRoot, "claude")
	if err != nil || pinned.Launch == nil || pinned.Launch.Model != "provider/model:good" || pinned.Launch.Cwd != "/authorized" {
		t.Fatalf("pinned facts = %+v, err=%v; ambient reads=%d", pinned, err, ambientReads)
	}
	restoreFault()
	record := New("claude", "pi", "", time.Date(2026, 12, 9, 1, 1, 0, 0, time.UTC))
	if pinned.Harness == record.Harness {
		record.Launch = pinned.Launch
	}
	if err := Publish(deliveryRoot, record); err != nil {
		t.Fatal(err)
	}
	got, err := Read(root, "claude")
	if err != nil || got.Launch == nil || *got.Launch != *pinned.Launch {
		t.Fatalf("published facts = %+v, err=%v; want the pinned facts", got, err)
	}
}

// PR #2004 review: parse-and-discard sanitized only a copy, so Publish could
// write invalid or unreadably large raw bytes.
func TestPublishSanitizesAndBoundsRecord(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "reviewer"); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()
	record := New("reviewer", "pi", "", time.Date(2026, 12, 9, 1, 0, 0, 0, time.UTC))
	record.Launch = &LaunchFacts{Role: "coder", Cwd: "/work/team", Model: strings.Repeat("m", maxRecordBytes*2)}
	if err := Publish(deliveryRoot, record); err != nil {
		t.Fatal(err)
	}
	got, err := ReadPinned(deliveryRoot, record.Handle)
	if err != nil || got.Launch == nil || got.Launch.Role != "coder" || got.Launch.Cwd != "/work/team" || got.Launch.Model != "" {
		t.Fatalf("published sanitized record = %+v, err=%v", got, err)
	}
	info, err := os.Stat(Path(root, record.Handle))
	if err != nil || info.Size() > maxRecordBytes {
		t.Fatalf("published size = %d, err=%v", info.Size(), err)
	}
	record.Launch = &LaunchFacts{Model: strings.Repeat("m", maxRecordBytes*2)}
	if err := Publish(deliveryRoot, record); err != nil {
		t.Fatal(err)
	}
	got, err = Read(root, record.Handle)
	if err != nil || got.Launch != nil {
		t.Fatalf("empty sanitized launch = %+v, err=%v; want omitted", got.Launch, err)
	}
	before, err := os.ReadFile(Path(root, record.Handle))
	if err != nil {
		t.Fatal(err)
	}
	record.UserAlias = strings.Repeat("a", maxRecordBytes*2)
	if err := Publish(deliveryRoot, record); err == nil || !strings.Contains(err.Error(), FileName) {
		t.Fatalf("oversized record publication error = %v", err)
	}
	after, err := os.ReadFile(Path(root, record.Handle))
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("oversized refused record changed the mailbox: err=%v", err)
	}
}
