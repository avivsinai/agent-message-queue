package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// GenerationMemo remembers the generation of the last fully read publication,
// keyed by both publication files. Identity, project and write-pending checks
// run on every probe. The zero value is ready; concurrent calls may share it.
type GenerationMemo struct {
	mu       sync.Mutex
	snapshot fsq.FileVersion
	journal  fsq.FileVersion
	doc      document
	valid    bool
}

// ReadProjectID validates the publication identity without retaining its model.
// Callers that construct long-lived write closures pin the returned project
// before any closure captures the store.
func (s Store) ReadProjectID(ctx context.Context) (string, error) {
	if err := s.validateIdentity(ctx); err != nil {
		return "", err
	}
	var head publicationHeader
	err := lock.WithSharedFileLockUntil(filepath.Join(s.Dir, "writer.lock"), func() bool { return ctx.Err() != nil }, func() error {
		if err := s.validateIdentity(ctx); err != nil {
			return err
		}
		raw, err := s.readPendingPublication()
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw.base, &head); err != nil {
			return fmt.Errorf("board snapshot recovery required: %w", err)
		}
		for rest := raw.journal; len(rest) > 0; {
			i := bytes.IndexByte(rest, '\n')
			if i < 0 {
				return errors.New("board journal ends in a partial record")
			}
			var record journalRecord
			if err := json.Unmarshal(rest[:i], &record); err != nil {
				return fmt.Errorf("board journal record unreadable: %w", err)
			}
			if err := validateJournalProject(record, head.ProjectID); err != nil {
				return err
			}
			rest = rest[i+1:]
		}
		if err := s.safeDirectory(); err != nil {
			return err
		}
		if err := s.validatePublicationBase(head); err != nil {
			return err
		}
		if head.Schema == "" || head.Schema != SnapshotSchema && head.Schema != v2SnapshotSchema && head.Schema != legacySnapshotSchema {
			return fmt.Errorf("unsupported board schema %q", head.Schema)
		}
		if head.ProjectID == "" {
			return errors.New("board snapshot has no project identity")
		}
		if head.Generation == 0 {
			return errors.New("board snapshot has no generation")
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("read published project identity: %w", err)
	}
	return head.ProjectID, nil
}

// PublishedGeneration reports the effective generation from one committed
// published pair. With a memo, stable unchanged versions reuse the generation
// while identity and an interrupted swap still fail closed. Nil preserves the
// unconditional full read; no failed or unsubstantiated read is remembered.
func (s Store) PublishedGeneration(ctx context.Context, memo *GenerationMemo) (generation uint64, err error) {
	if memo != nil {
		defer func() {
			if err != nil {
				memo.mu.Lock()
				memo.valid = false
				memo.mu.Unlock()
			}
		}()
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if err := s.validateIdentity(ctx); err != nil {
		return 0, err
	}
	if err := s.safeDirectory(); err != nil {
		return 0, err
	}
	err = lock.WithSharedFileLockUntil(filepath.Join(s.Dir, "writer.lock"), func() bool { return ctx.Err() != nil }, func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.validateIdentity(ctx); err != nil {
			return err
		}
		generation, err = s.generationLocked(memo)
		return err
	})
	return generation, err
}

// generationLocked holds the shared publication writer lock and calls all
// identity guards before using retained results. An old pair stays retained
// only when Lstat's no-follow versions remain stable across the full read.
func (s Store) generationLocked(memo *GenerationMemo) (uint64, error) {
	if memo == nil {
		return s.fullGeneration()
	}
	if _, err := os.Lstat(filepath.Join(s.Dir, "write-pending")); !os.IsNotExist(err) {
		return 0, errors.New(publicationInterruptedMessage)
	}
	snapshotPath, journalPath := filepath.Join(s.Dir, "snapshot.json"), filepath.Join(s.Dir, journalName)
	sv, ss, err := fsq.LstatVersion(snapshotPath, time.Now())
	if err != nil {
		return 0, err
	}
	jv, js, err := fsq.LstatVersion(journalPath, time.Now())
	if err != nil {
		return 0, err
	}
	memo.mu.Lock()
	defer memo.mu.Unlock()
	if memo.valid && ss && js && memo.snapshot == sv && memo.journal == jv {
		if err := s.validatePublicationBase(memo.doc.base); err != nil {
			return 0, err
		}
		return memo.doc.generation, nil
	}
	doc, err := s.readPendingDocument()
	if err != nil {
		return 0, err
	}
	if err := s.validatePublicationBase(doc.base); err != nil {
		return 0, err
	}
	as, ass, err := fsq.LstatVersion(snapshotPath, time.Now())
	if err != nil {
		return 0, err
	}
	aj, ajs, err := fsq.LstatVersion(journalPath, time.Now())
	if err != nil {
		return 0, err
	}
	memo.valid = false
	if ss && js && ass && ajs && sv == as && jv == aj {
		memo.snapshot, memo.journal = sv, jv
		memo.doc = document{base: doc.base, generation: doc.generation}
		memo.valid = true
	}
	return doc.generation, nil
}

// fullGeneration reconstructs the committed pair and checks the publication's
// identity; it never uses a journal's replacement header for that identity.
func (s Store) fullGeneration() (uint64, error) {
	doc, err := s.readPendingDocument()
	if err != nil {
		return 0, err
	}
	return doc.generation, s.validatePublicationBase(doc.base)
}
