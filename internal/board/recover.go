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
	err := s.withPublishSwap(ctx, func() error {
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
	if newBasePending && head.Generation == generation {
		if len(journal) > 0 {
			lastGeneration, err := retainedJournalGeneration(journal)
			if err != nil {
				return recoveryPlan{}, refuseRecovery("retained_publication_invalid", err)
			}
			if lastGeneration > head.Generation {
				return recoveryPlan{}, refuseRecovery("retained_publication_invalid", fmt.Errorf("journal generation %d is newer than installed base generation %d", lastGeneration, head.Generation))
			}
		}
		plan.journalAction = RecoveryJournalRemove
		plan.journal = nil
		if err := s.validateRecoveredPublication(ctx, rawPublication{base: base}); err != nil {
			return recoveryPlan{}, err
		}
		return plan, nil
	}
	if err := s.validateRecoveredPublication(ctx, rawPublication{base: base, journal: journal}); err != nil {
		return recoveryPlan{}, err
	}
	plan.journal = journal
	return plan, nil
}

// retainedJournalGeneration parses a superseded base's journal without
// replaying it onto the newly installed base. Only a journal wholly at or
// below the installed generation is obsolete; newer data must be preserved.
func retainedJournalGeneration(journal []byte) (uint64, error) {
	lastGeneration := uint64(0)
	for rest := journal; len(rest) > 0; {
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			return 0, errors.New("board journal ends in a partial record")
		}
		var record journalRecord
		if err := json.Unmarshal(rest[:i], &record); err != nil {
			return 0, fmt.Errorf("board journal record unreadable: %w", err)
		}
		if record.Generation == 0 || (lastGeneration != 0 && record.Generation != lastGeneration+1) {
			return 0, fmt.Errorf("board journal generation %d does not follow %d", record.Generation, lastGeneration)
		}
		lastGeneration = record.Generation
		rest = rest[i+1:]
	}
	return lastGeneration, nil
}

func (s Store) validateRecoveredPublication(ctx context.Context, publication rawPublication) error {
	doc, err := publication.document(publication.content(), true)
	if err != nil {
		return refuseRecovery("retained_publication_invalid", err)
	}
	if _, err := s.readParsed(ctx, doc, nil, false); err != nil {
		return refuseRecovery("retained_publication_invalid", err)
	}
	return nil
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
