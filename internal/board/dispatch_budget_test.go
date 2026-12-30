package board

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/budget"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestBoardPublishesSharedLoginLimits(t *testing.T) {
	for _, harness := range []string{usage.Claude, usage.Codex} {
		root := t.TempDir()
		key := usage.RemoteKey(harness, "account")
		config := fmt.Sprintf(`{"%s":{"seats":["seat"],"5h":{"target":60,"reserve":1},"7d":{"target":50,"reserve":1}}}`, key)
		if _, err := fsq.WriteStateFile(root, "meta/dispatch-budget.json", []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
		identity, err := fsq.SnapshotDeliveryRoot(root)
		if err != nil {
			t.Fatal(err)
		}
		fs, err := fsq.OpenDeliveryRoot(root, identity)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = fs.Close() })
		id, err := fsq.StableTreeIdentity(root)
		if err != nil {
			t.Fatal(err)
		}
		store := Store{BaseRoot: root, BaseRootID: id}
		now := time.Now().UTC()
		account := AccountUsage{Harness: harness, RemoteKey: key, Active: true}
		for _, minutes := range []int64{300, 10080} {
			account.Limits = append(account.Limits, usage.Limit{Kind: "window", Bucket: bucketName(harness), WindowMinutes: minutes, UsedPercent: new(50.0), AsOf: now, ResetsAt: new(now.Add(time.Duration(minutes) * time.Minute))})
		}
		if err := store.publishBudget(1, Acquisition{Input: Input{Now: now}, Usage: &UsageView{Accounts: []AccountUsage{account}}}); err != nil {
			t.Fatal(err)
		}
		if _, err := budget.Reserve(fs, "seat", false, func() map[string]time.Time { return nil }); err == nil || !strings.Contains(err.Error(), "7d target=50 used=50") {
			t.Fatalf("%s: %v", harness, err)
		}
	}
}
