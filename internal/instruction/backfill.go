package instruction

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Backfill numbers existing native records in one stable base-root batch.
func Backfill(base *fsq.DeliveryRoot, confirmDigest string) (displayid.BackfillPlan, error) {
	return displayid.Backfill(base, confirmDigest, func() ([]displayid.BackfillRecord, error) {
		return backfillRecords(base)
	})
}

func backfillRecords(base *fsq.DeliveryRoot) ([]displayid.BackfillRecord, error) {
	records, err := backfillRootRecords(base, "base")
	if err != nil {
		return nil, err
	}
	entries, err := base.ReadDir(".")
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || fsq.BaseOwnsDirName(entry.Name()) {
			continue
		}
		session, err := base.OpenDirectChild(entry.Name())
		if err != nil {
			return nil, err
		}
		outbox := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
		_, statErr := session.Stat(outbox)
		if errors.Is(statErr, os.ErrNotExist) {
			_ = session.Close()
			continue
		}
		if statErr != nil {
			_ = session.Close()
			return nil, statErr
		}
		sessionRecords, err := backfillRootRecords(session, "session/"+entry.Name())
		_ = session.Close()
		if err != nil {
			return nil, err
		}
		records = append(records, sessionRecords...)
	}
	return records, nil
}

func backfillRootRecords(root *fsq.DeliveryRoot, targetRoot string) ([]displayid.BackfillRecord, error) {
	projections, err := ProjectAll(root)
	if err != nil {
		return nil, err
	}
	records := make([]displayid.BackfillRecord, 0, len(projections))
	for _, projection := range projections {
		if projection.Err != nil {
			return nil, fmt.Errorf("project owner record %s: %w", projection.Record.MessageID, projection.Err)
		}
		created, err := time.Parse(time.RFC3339Nano, projection.Record.Created)
		if err != nil {
			return nil, fmt.Errorf("owner record %s created time: %w", projection.Record.MessageID, err)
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
