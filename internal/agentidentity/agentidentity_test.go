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
