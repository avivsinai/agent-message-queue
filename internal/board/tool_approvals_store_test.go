package board

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestToolApprovalStoreReaderSeparatesRealEmptyAndUnavailableState(t *testing.T) {
	now := time.Date(2026, time.January, 2, 15, 0, 0, 0, time.UTC)
	base := t.TempDir()
	identity, err := fsq.SnapshotDeliveryRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(base, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	empty := readToolApprovals(toolApprovalStoreReader(openScopedToolApprovalStore(t, "")), now)
	if empty.State != "empty" || empty.Records == nil || len(empty.Records) != 0 {
		t.Fatalf("missing valid state = %#v, want an allocated empty list", empty)
	}
	unavailable := readToolApprovals(toolApprovalStoreReader(actiongate.NewStore(nil, actiongate.RootScope{})), now)
	if unavailable.State != "unavailable" || unavailable.Records == nil || len(unavailable.Records) != 0 {
		t.Fatalf("missing root = %#v, want an explicit unavailable state", unavailable)
	}
}
