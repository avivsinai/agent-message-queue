package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const publicationInterruptedMessage = "board publication interrupted; run amq-board recover"

const (
	RecoveryJournalKeep     = "keep"
	RecoveryJournalTruncate = "truncate_partial_tail"
	RecoveryJournalRemove   = "remove"
)

// RecoveryRefusal identifies why the verified recovery cannot proceed.
type RecoveryRefusal struct {
	Reason string
	Err    error
}

func (e *RecoveryRefusal) Error() string {
	if e.Err == nil {
		return "board recovery refused: " + e.Reason
	}
	return fmt.Sprintf("board recovery refused: %s: %v", e.Reason, e.Err)
}
func (e *RecoveryRefusal) Unwrap() error { return e.Err }

func refuseRecovery(reason string, err error) error {
	return &RecoveryRefusal{Reason: reason, Err: err}
}

// Recovery describes the verified operation, without exposing board data.
type Recovery struct {
	Marker        string `json:"marker"`
	Apply         bool   `json:"apply"`
	JournalAction string `json:"journal_action"`
}

type recoveryPlan struct {
	journalAction string
	journal       []byte
}

// RecoverPublication completes the documented, interrupted-publication steps.
// The plan and all validation run under writer.lock. A refused plan changes
// no file; a failed write leaves write-pending for another recovery.
func (s Store) RecoverPublication(ctx context.Context, apply bool) (Recovery, error) {
	var result Recovery
	if err := s.safeDirectory(); err != nil {
		return result, refuseRecovery("unsafe_directory", err)
	}
	err := s.withPublishSwap(ctx, func() error {
		if err := s.validateIdentity(ctx); err != nil {
			return refuseRecovery("identity_mismatch", err)
		}
		marker, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, "write-pending"), 128)
		if err != nil {
			if os.IsNotExist(err) {
				return refuseRecovery("not_interrupted", nil)
			}
			return refuseRecovery("marker_unreadable", err)
		}
		result = Recovery{Marker: strings.TrimSpace(string(marker)), Apply: apply}
		plan, err := s.recoveryPlan(ctx, marker)
		if err != nil {
			return err
		}
		result.JournalAction = plan.journalAction
		if !apply {
			return nil
		}
		if err := s.applyRecovery(plan); err != nil {
			return fmt.Errorf("board recovery incomplete; run amq-board recover again: %w", err)
		}
		if err := fsq.SyncDir(s.Dir); err != nil {
			if _, statErr := os.Lstat(filepath.Join(s.Dir, "write-pending")); os.IsNotExist(statErr) {
				// Restore the fence without another directory sync: this is the same
				// best-effort fallback as an ordinary publication's final sync.
				if _, restoreErr := s.writeFile("write-pending", []byte("durability uncertain\n"), 0o600); restoreErr != nil {
					return fmt.Errorf("board durability uncertain; restore recovery marker: %v; run amq-board recover again: %w", restoreErr, err)
				}
			}
			return fmt.Errorf("board durability uncertain; run amq-board recover again: %w", err)
		}
		return nil
	})
	if err != nil {
		return Recovery{}, err
	}
	return result, nil
}

func (s Store) recoveryPlan(ctx context.Context, marker []byte) (recoveryPlan, error) {
	const newBasePrefix = "new base pending: generation "
	plan := recoveryPlan{journalAction: RecoveryJournalKeep}
	base, journal, err := s.recoveryPublication()
	if err != nil {
		return recoveryPlan{}, err
	}
	generation := uint64(0)
	newBasePending := false
	switch {
	case string(marker) == "journal append pending\n":
		if len(journal) > 0 && journal[len(journal)-1] != '\n' {
			// A newline makes a record complete and published. Only bytes after
			// the last newline are an unpublished append and may be discarded.
			journal = journal[:bytes.LastIndexByte(journal, '\n')+1]
			if len(journal) == 0 {
				plan.journalAction = RecoveryJournalRemove
			} else {
				plan.journalAction = RecoveryJournalTruncate
			}
		}
	case strings.HasPrefix(string(marker), newBasePrefix) && strings.HasSuffix(string(marker), "\n"):
		newBasePending = true
		number := strings.TrimSuffix(strings.TrimPrefix(string(marker), newBasePrefix), "\n")
		generation, err = strconv.ParseUint(number, 10, 64)
		if err != nil || generation == 0 || strconv.FormatUint(generation, 10) != number {
			return recoveryPlan{}, refuseRecovery("unknown_marker", nil)
		}
	case string(marker) != "durability uncertain\n":
		return recoveryPlan{}, refuseRecovery("unknown_marker", nil)
	}

	var head publicationHeader
	if err := json.Unmarshal(base, &head); err != nil {
		return recoveryPlan{}, refuseRecovery("snapshot_unreadable", err)
	}
	if err := s.validatePublicationBase(head); err != nil {
		return recoveryPlan{}, refuseRecovery("publication_identity", err)
	}
	// The CLI resolves a store with no project pin, so root and host checks
	// alone would accept a same-root backup or replay from a reinitialized
	// project. Honor an existing pin first, then pin the primary header's
	// project for every predecessor and replayed document below.
	if s.ProjectID == "" {
		if head.ProjectID == "" {
			return recoveryPlan{}, refuseRecovery("publication_identity", errors.New("primary snapshot has no project ID"))
		}
		s.ProjectID = head.ProjectID
	}
	if newBasePending && head.Generation == generation {
		if len(journal) > 0 {
			if err := s.validateObsoleteJournal(ctx, journal, head.Generation); err != nil {
				return recoveryPlan{}, err
			}
		}
		plan.journalAction = RecoveryJournalRemove
		plan.journal = nil
		if err := s.validateRecoveredPublication(ctx, rawPublication{base: base}); err != nil {
			return recoveryPlan{}, err
		}
		return plan, nil
	}
	doc, err := s.validatedRecoveryDocument(ctx, rawPublication{base: base, journal: journal})
	if err != nil {
		return recoveryPlan{}, err
	}
	if newBasePending {
		// The marker precedes keepBackup and installation, so a missing or
		// stale backup in this crash window is normal. The retained primary
		// pair itself must replay to exactly N-1: that is the predecessor the
		// pending compaction advances, while a newer or unrelated stream
		// refuses unchanged.
		if err := requirePredecessorGeneration(doc, generation); err != nil {
			return recoveryPlan{}, err
		}
	}
	plan.journal = journal
	return plan, nil
}

// requirePredecessorGeneration proves a validated publication is the
// predecessor of the publication the interrupted compaction meant to install,
// so clearing the fence cannot expose a newer or unrelated publication.
func requirePredecessorGeneration(doc document, generation uint64) error {
	if generation == 0 || doc.generation != generation-1 {
		return refuseRecovery("retained_publication_invalid", fmt.Errorf("retained pair generation %d does not precede pending base generation %d", doc.generation, generation))
	}
	return nil
}

// validateObsoleteJournal proves that a retained journal belongs to the
// predecessor whose compaction installed the new base. The ordinary journal
// reader validates every operation during the single replay.
func (s Store) validateObsoleteJournal(ctx context.Context, journal []byte, generation uint64) error {
	backupBase, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, "snapshot.backup.json"), snapshotLimit)
	if err != nil {
		return refuseRecovery("retained_publication_invalid", fmt.Errorf("read predecessor snapshot: %w", err))
	}
	backupJournal, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, backupJournalName), snapshotLimit)
	if err != nil {
		return refuseRecovery("retained_publication_invalid", fmt.Errorf("read predecessor journal: %w", err))
	}
	if !bytes.Equal(journal, backupJournal) {
		return refuseRecovery("retained_publication_invalid", errors.New("retained journal differs from predecessor journal"))
	}
	doc, err := s.validatedRecoveryDocument(ctx, rawPublication{base: backupBase, journal: backupJournal})
	if err != nil {
		return err
	}
	return requirePredecessorGeneration(doc, generation)
}

func (s Store) validatedRecoveryDocument(ctx context.Context, publication rawPublication) (document, error) {
	// Replay collapses records before validation, so a foreign intermediate
	// generation restored later would vanish. Refuse any project change in
	// any record, and any delete, against the pinned project up front; the
	// ordinary reader then validates the one final document.
	if s.ProjectID != "" {
		if err := requireRecoveryProjectOps(publication.journal, s.ProjectID); err != nil {
			return document{}, err
		}
	}
	doc, err := publication.document(publication.content(), true)
	if err != nil {
		return document{}, refuseRecovery("retained_publication_invalid", err)
	}
	// The base header must carry this store's identity on its own: a journal
	// op that changes the field back must not mask a foreign backup.
	if err := s.validatePublicationBase(doc.base); err != nil {
		return document{}, refuseRecovery("publication_identity", err)
	}
	if _, err := s.readParsed(ctx, doc, nil, false); err != nil {
		if errors.Is(err, ErrProjectChanged) {
			return document{}, refuseRecovery("publication_identity", err)
		}
		return document{}, refuseRecovery("retained_publication_invalid", err)
	}
	return doc, nil
}

// requireRecoveryProjectOps rejects journal records that would move the
// publication to another project at any intermediate generation. Only the
// exact pinned value may be set; a delete or any other value refuses.
func requireRecoveryProjectOps(journal []byte, project string) error {
	for rest := journal; len(rest) > 0; {
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			// A partial tail is the append-pending case handled by the plan.
			return nil
		}
		var record journalRecord
		if err := json.Unmarshal(rest[:i], &record); err != nil {
			// The ordinary reader reports the malformed record.
			return nil
		}
		for _, op := range record.Ops {
			if len(op.Path) != 1 || op.Path[0] != "project_id" {
				continue
			}
			var value string
			if op.Delete || json.Unmarshal(op.Value, &value) != nil || value != project {
				return refuseRecovery("publication_identity", fmt.Errorf("journal generation %d changes the pinned project", record.Generation))
			}
		}
		rest = rest[i+1:]
	}
	return nil
}

func (s Store) validateRecoveredPublication(ctx context.Context, publication rawPublication) error {
	_, err := s.validatedRecoveryDocument(ctx, publication)
	return err
}

func (s Store) recoveryPublication() ([]byte, []byte, error) {
	base, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, "snapshot.json"), snapshotLimit)
	if err != nil {
		return nil, nil, refuseRecovery("snapshot_unreadable", err)
	}
	journal, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, journalName), snapshotLimit)
	if os.IsNotExist(err) {
		return base, nil, nil
	}
	if err != nil {
		return nil, nil, refuseRecovery("journal_unreadable", err)
	}
	return base, journal, nil
}

func (s Store) applyRecovery(plan recoveryPlan) error {
	if plan.journalAction == RecoveryJournalKeep {
		if err := syncRetainedPublication(s.Dir, plan.journal != nil); err != nil {
			return err
		}
	}
	switch plan.journalAction {
	case RecoveryJournalTruncate:
		if _, err := fsq.WriteStateFile(s.Dir, journalName, plan.journal, 0o600); err != nil {
			return err
		}
	case RecoveryJournalRemove:
		if err := os.Remove(filepath.Join(s.Dir, journalName)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := fsq.SyncDir(s.Dir); err != nil {
		return err
	}
	return os.Remove(filepath.Join(s.Dir, "write-pending"))
}

// syncRetainedPublication syncs every retained publication file before
// clearing the durable interruption marker. A complete line can be present
// after an interrupted append before its file sync ran. The snapshot must
// exist and sync. When validation observed a journal its sync propagates
// every error including a later disappearance; an absent journal needs no
// sync (an existing empty journal was still observed and is synced).
func syncRetainedPublication(dir string, hasJournal bool) error {
	identity, err := fsq.SnapshotDeliveryRoot(dir)
	if err != nil {
		return err
	}
	root, err := fsq.OpenDeliveryRoot(dir, identity)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := root.SyncRegularNoFollow("snapshot.json"); err != nil {
		return err
	}
	if hasJournal {
		if err := root.SyncRegularNoFollow(journalName); err != nil {
			return err
		}
	}
	return nil
}
