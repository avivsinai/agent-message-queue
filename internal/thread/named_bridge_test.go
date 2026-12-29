package thread

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Regression for bead agent-message-queue-pjyi: a bridge files a message under
// its transfer name. A native name is its own identity and is never scanned.
func TestCollectNamedFindsTransferNamedDelivery(t *testing.T) {
	const native = "2026-01-02T03-04-05.000Z_pid7_0a1b2c3d"
	const other = "2026-01-02T03-04-06.000Z_pid7_4e5f6a7b"
	for _, tc := range []struct {
		filename string
		found    bool
	}{
		{"xfer-pod-abcdefgh.md", true},
		{other + ".md", false},
	} {
		root := t.TempDir()
		if err := fsq.EnsureAgentDirs(root, "lead"); err != nil {
			t.Fatal(err)
		}
		data, err := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: native, From: "pod/seat", To: []string{"lead"}, Thread: "work/demo", Created: time.Now().UTC().Format(time.RFC3339Nano)}, Body: "hi"}.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fsq.DeliverToInbox(opened(t, root), "lead", tc.filename, data); err != nil {
			t.Fatal(err)
		}
		got, err := CollectNamed(root, "work/demo", []string{"lead"}, []string{native}, false)
		if found := err == nil && len(got) == 1 && got[0].ID == native; found != tc.found {
			t.Errorf("%s: found=%v, want %v (%v)", tc.filename, found, tc.found, err)
		}
	}
}

func opened(t *testing.T, root string) *fsq.DeliveryRoot {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	delivery, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = delivery.Close() })
	return delivery
}
