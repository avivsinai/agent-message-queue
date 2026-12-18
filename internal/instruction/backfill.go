package instruction

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// backfillLockedRecheckHook is a test-only fault-injection point. Production
// code never sets it.
var backfillLockedRecheckHook func()

// Backfill numbers existing native records in one stable base-root batch.
func Backfill(base *fsq.DeliveryRoot, confirmDigest string) (displayid.BackfillPlan, error) {
	revision := ""
	snapshot := func() ([]displayid.BackfillRecord, error) {
		current, err := backfillRevision(base)
		if err != nil {
			return nil, err
		}
		records, err := backfillRecords(base)
		if err != nil {
			return nil, err
		}
		revision = current
		return records, nil
	}
	unchanged := func() (bool, error) {
		if backfillLockedRecheckHook != nil {
			backfillLockedRecheckHook()
		}
		current, err := backfillRevision(base)
		return current == revision, err
	}
	return displayid.Backfill(base, confirmDigest, snapshot, unchanged)
}

// backfillRevision changes for every new or removed owner-history filename.
// Records and lifecycle actions are immutable, so names are the cheap recheck.
func backfillRevision(base *fsq.DeliveryRoot) (string, error) {
	var names strings.Builder
	err := visitBackfillRoots(base, func(root *fsq.DeliveryRoot, targetRoot string) error {
		for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent} {
			dir := fsq.MailboxRootRelativePath(thread.HumanHandle, leaf)
			entries, err := root.ReadDir(dir)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			for _, entry := range entries {
				name := entry.Name()
				if entry.IsDir() || filepath.Ext(name) != ".md" || strings.HasPrefix(name, ".") {
					continue
				}
				names.WriteString(targetRoot)
				names.WriteByte(0)
				names.WriteString(string(leaf))
				names.WriteByte(0)
				names.WriteString(name)
				names.WriteByte(0)
			}
		}
		return nil
	}, nil)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(names.String()))
	return hex.EncodeToString(sum[:]), nil
}

func backfillRecords(base *fsq.DeliveryRoot) ([]displayid.BackfillRecord, error) {
	var records []displayid.BackfillRecord
	err := visitBackfillRoots(base, func(root *fsq.DeliveryRoot, targetRoot string) error {
		rootRecords, err := backfillRootRecords(root, targetRoot)
		if err != nil {
			return err
		}
		records = append(records, rootRecords...)
		return nil
	}, func(targetRoot string, err error) {
		records = append(records, displayid.BackfillRecord{Target: displayid.Target{Root: targetRoot}, SkipReason: fmt.Sprintf("read session root: %v", err)})
	})
	return records, err
}

func visitBackfillRoots(base *fsq.DeliveryRoot, visit func(*fsq.DeliveryRoot, string) error, skipped func(string, error)) error {
	if err := visit(base, "base"); err != nil {
		return err
	}
	entries, err := base.ReadDir(".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == "threads" || fsq.BaseOwnsDirName(entry.Name()) {
			continue
		}
		session, err := base.OpenDirectChild(entry.Name())
		if err != nil {
			if skipped != nil {
				skipped("session/"+entry.Name(), err)
			}
			continue
		}
		outbox := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
		_, statErr := session.Stat(outbox)
		if errors.Is(statErr, os.ErrNotExist) {
			_ = session.Close()
			continue
		}
		if statErr != nil {
			_ = session.Close()
			if skipped != nil {
				skipped("session/"+entry.Name(), statErr)
			}
			continue
		}
		err = visit(session, "session/"+entry.Name())
		_ = session.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func backfillRootRecords(root *fsq.DeliveryRoot, targetRoot string) ([]displayid.BackfillRecord, error) {
	projections, err := ProjectAll(root)
	if err != nil {
		return nil, err
	}
	records := make([]displayid.BackfillRecord, 0, len(projections))
	for _, projection := range projections {
		if projection.recordErr != nil {
			records = append(records, displayid.BackfillRecord{
				Target:     displayid.Target{Root: targetRoot, ID: projection.Record.MessageID},
				SkipReason: fmt.Sprintf("project owner record: %v", projection.recordErr),
			})
			continue
		}
		created, err := time.Parse(time.RFC3339Nano, projection.Record.Created)
		if err != nil {
			records = append(records, displayid.BackfillRecord{
				Target:     displayid.Target{Root: targetRoot, ID: projection.Record.MessageID},
				SkipReason: fmt.Sprintf("parse owner record created time: %v", err),
			})
			continue
		}
		kind := displayid.KindOwnerRecord
		if projection.Record.Type == TypeStandingOrder {
			kind = displayid.KindStandingOrder
		}
		records = append(records, displayid.BackfillRecord{
			Kind: kind, Target: displayid.Target{Root: targetRoot, ID: projection.Record.MessageID},
			Created: created, Imported: projection.Record.Import != nil,
		})
	}
	return records, nil
}
