package board

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/budget"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Quiet board passes can carry newer provider clocks without changing the
// board generation. Publish from the acquisition, never the held spend view.
func (s Store) publishBudget(generation uint64, a Acquisition) error {
	if _, err := os.Lstat(filepath.Join(s.BaseRoot, "meta", "dispatch-budget.json")); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	identity, err := fsq.SnapshotDeliveryRoot(s.BaseRoot)
	if err != nil {
		return err
	}
	live, err := fsq.StableTreeIdentityInfo(identity.FileInfo())
	if err != nil || !fsq.SamePersistedTreeIdentity(s.BaseRootID, live) {
		return errors.New("budget base root changed")
	}
	fs, err := fsq.OpenDeliveryRoot(s.BaseRoot, identity)
	if err != nil {
		return err
	}
	defer func() { _ = fs.Close() }()
	limits := make(map[string]map[string]budget.Limit)
	if a.Usage != nil {
		for _, acct := range a.Usage.Accounts {
			if !activeAccount(acct) || acct.RemoteKey == "" || acct.Unattributed || (acct.Harness != usage.Claude && acct.Harness != usage.Codex) {
				continue
			}
			if _, duplicate := limits[acct.RemoteKey]; duplicate {
				limits[acct.RemoteKey] = nil
				continue
			}
			rows := make(map[string]budget.Limit)
			for _, l := range acct.Limits {
				if l.Kind != "window" || l.Bucket != "" && l.Bucket != acct.Harness {
					continue
				}
				var name string
				switch l.WindowMinutes {
				case 300:
					name = usage.Window5h
				case 10080:
					name = usage.Window7d
				default:
					continue
				}
				if prev, ok := rows[name]; ok && !l.AsOf.After(prev.AsOf) {
					continue
				}
				row := budget.Limit{Used: l.UsedPercent, AsOf: l.AsOf}
				if l.Status == "stale" {
					row.Used = nil
				}
				if l.ResetsAt != nil {
					row.Reset = *l.ResetsAt
				}
				rows[name] = row
			}
			limits[acct.RemoteKey] = rows
		}
	}
	return budget.Publish(fs, generation, a.Input.Now, limits)
}
