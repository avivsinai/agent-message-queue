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

// Recovery describes the interrupted publication without exposing its data.
// Dry-run returns the same plan without changing any file.
type Recovery struct {
	Marker string `json:"marker"`
	Apply  bool   `json:"apply"`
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
				return errors.New("board publication is not interrupted")
			}
			return fmt.Errorf("board recovery marker unreadable: %w", err)
		}
		result = Recovery{Marker: strings.TrimSpace(string(marker)), Apply: apply}
		plan, err := s.recoveryPlan(marker)
		if err != nil {
			return err
		}
		if !apply {
			return nil
		}
		if err := plan(); err != nil {
			return fmt.Errorf("board recovery incomplete; run amq-board recover again: %w", err)
		}
		return fsq.SyncDir(s.Dir)
	})
	if err != nil {
		return Recovery{}, err
	}
	return result, nil
}

func (s Store) recoveryPlan(marker []byte) (func() error, error) {
	const newBasePrefix = "new base pending: generation "
	switch {
	case string(marker) == "journal append pending\n":
		base, journal, err := s.recoveryPublication(true)
		if err != nil {
			return nil, err
		}
		if len(journal) == 0 || journal[len(journal)-1] == '\n' {
			return nil, errors.New("board recovery refused: journal append has no trailing partial line")
		}
		// A newline makes a record complete and published. Only the bytes after
		// the last newline are an unpublished append and may be discarded.
		kept := journal[:bytes.LastIndexByte(journal, '\n')+1]
		candidate := rawPublication{base: base, journal: kept}
		if _, err := candidate.document(candidate.content(), true); err != nil {
			return nil, fmt.Errorf("board recovery refused: journal does not continue snapshot: %w", err)
		}
		return func() error {
			if len(kept) == 0 {
				if err := os.Remove(filepath.Join(s.Dir, journalName)); err != nil && !os.IsNotExist(err) {
					return err
				}
			} else if _, err := fsq.WriteStateFile(s.Dir, journalName, kept, 0o600); err != nil {
				return err
			}
			if err := fsq.SyncDir(s.Dir); err != nil {
				return err
			}
			return os.Remove(filepath.Join(s.Dir, "write-pending"))
		}, nil
	case strings.HasPrefix(string(marker), newBasePrefix) && strings.HasSuffix(string(marker), "\n"):
		number := strings.TrimSuffix(strings.TrimPrefix(string(marker), newBasePrefix), "\n")
		generation, err := strconv.ParseUint(number, 10, 64)
		if err != nil || generation == 0 {
			return nil, errors.New("board recovery refused: unknown publication marker")
		}
		base, journal, err := s.recoveryPublication(false)
		if err != nil {
			return nil, err
		}
		var head publicationHeader
		if err := json.Unmarshal(base, &head); err != nil {
			return nil, fmt.Errorf("board recovery refused: snapshot unreadable: %w", err)
		}
		if err := s.validatePublicationBase(head); err != nil {
			return nil, fmt.Errorf("board recovery refused: %w", err)
		}
		if head.Generation == generation {
			return func() error {
				if journal != nil {
					if err := os.Remove(filepath.Join(s.Dir, journalName)); err != nil && !os.IsNotExist(err) {
						return err
					}
					if err := fsq.SyncDir(s.Dir); err != nil {
						return err
					}
				}
				return os.Remove(filepath.Join(s.Dir, "write-pending"))
			}, nil
		}
		candidate := rawPublication{base: base, journal: journal}
		if _, err := candidate.document(candidate.content(), true); err != nil {
			return nil, fmt.Errorf("board recovery refused: journal does not continue snapshot: %w", err)
		}
		return func() error { return os.Remove(filepath.Join(s.Dir, "write-pending")) }, nil
	case string(marker) == "durability uncertain\n":
		if _, _, err := s.recoveryPublication(false); err != nil {
			return nil, err
		}
		return func() error {
			if err := fsq.SyncDir(s.Dir); err != nil {
				return err
			}
			return os.Remove(filepath.Join(s.Dir, "write-pending"))
		}, nil
	default:
		return nil, errors.New("board recovery refused: unknown publication marker")
	}
}

func (s Store) recoveryPublication(requireJournal bool) ([]byte, []byte, error) {
	base, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, "snapshot.json"), snapshotLimit)
	if err != nil {
		return nil, nil, fmt.Errorf("board recovery refused: snapshot unreadable: %w", err)
	}
	journal, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, journalName), snapshotLimit)
	if os.IsNotExist(err) && !requireJournal {
		return base, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("board recovery refused: journal unreadable: %w", err)
	}
	return base, journal, nil
}
