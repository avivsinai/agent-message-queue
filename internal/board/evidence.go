package board

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// stageEvidence releases the publication lock before writing under the
// evidence lock. Immutable leftovers count toward capacity. The later
// commit revalidates every reference and skips pruned messages.
func (s Store) stageEvidence(ctx context.Context, blobs [][]byte, messages []Message, held Snapshot) (map[string]bool, error) {
	if len(blobs) == 0 {
		return nil, nil
	}
	// Validate initialized state before creating even an evidence lock file.
	state, err := s.evidencePublication(ctx, held)
	if err != nil {
		return nil, err
	}
	pruned := map[string]bool{}
	for _, m := range messages {
		if state.Pruned(m.ID) {
			pruned[m.EvidenceHash] = true
		}
	}
	path := filepath.Join(s.Dir, "evidence.lock")
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("unsafe evidence budget lock")
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var written map[string]bool
	err = lock.WithExclusiveFileLockUntil(path, func() bool { return ctx.Err() != nil }, func() error {
		if err := s.validateIdentity(ctx); err != nil {
			return err
		}
		if err := s.safeDirectory(); err != nil {
			return err
		}
		// A base swap can occur while waiting for evidence.lock. Authenticate
		// every byte against the base whose header and syntax were checked.
		if err := s.checkEvidenceBase(state.publication.content.base); err != nil {
			return err
		}
		written, err = s.saveEvidence(ctx, blobs, pruned)
		return err
	})
	return written, err
}

// evidencePublication needs the header of the base itself: journal replay
// can replace a header field. A retained layout already binds that header to
// its base hash. On a cold read, validate the header in the very same bytes
// used for replay, before releasing them.
func (s Store) evidencePublication(ctx context.Context, held Snapshot) (Snapshot, error) {
	if held.watch != nil {
		state, err := s.ReadWatchState(ctx, held)
		if err != nil {
			return Snapshot{}, err
		}
		if state.layout.base.Generation != 0 {
			return state, s.validateEvidenceHeader(state.layout.base)
		}
		// Legacy replay can return an index without a retained base header.
		held = state
	}
	if err := s.validateIdentity(ctx); err != nil {
		return Snapshot{}, err
	}
	if err := s.safeDirectory(); err != nil {
		return Snapshot{}, err
	}
	var raw rawPublication
	err := lock.WithSharedFileLockUntil(filepath.Join(s.Dir, "writer.lock"), func() bool { return ctx.Err() != nil }, func() error {
		if err := s.validateIdentity(ctx); err != nil {
			return err
		}
		if held.evidence == nil && held.layout.base.Generation != 0 {
			current, err := s.pendingContent()
			if err != nil {
				return err
			}
			if s.matchesPublication(held, current) {
				return nil
			}
		}
		var err error
		raw, err = s.readPendingPublication()
		return err
	})
	if stopped := readContextError(ctx, "checking the publication for evidence staging"); stopped != nil {
		return Snapshot{}, stopped
	}
	if err != nil {
		return Snapshot{}, err
	}
	if raw.base == nil {
		return held, s.validateEvidenceHeader(held.layout.base)
	}
	var base publicationHeader
	if err := json.Unmarshal(raw.base, &base); err != nil {
		return Snapshot{}, fmt.Errorf("board snapshot recovery required: %w", err)
	}
	if err := s.validateEvidenceHeader(base); err != nil {
		return Snapshot{}, err
	}
	content := raw.content()
	if held.evidence == nil && s.matchesPublication(held, content) {
		return held, nil
	}
	doc, err := raw.document(content, false)
	if err != nil {
		return Snapshot{}, fmt.Errorf("board snapshot recovery required: %w", err)
	}
	return s.readParsed(ctx, doc, nil, true)
}

func (s Store) validateEvidenceHeader(base publicationHeader) error {
	if (base.Schema != SnapshotSchema && base.Schema != v2SnapshotSchema && base.Schema != legacySnapshotSchema) || base.Generation == 0 || base.ProjectID == "" {
		return errors.New("evidence staging identity invalid; recovery required")
	}
	if err := s.validatePublicationBase(base); err != nil {
		return err
	}
	if base.ProjectID != s.ProjectID {
		return ErrProjectChanged
	}
	return nil
}

func (s Store) checkEvidenceBase(verified [sha256.Size]byte) error {
	f, _, err := fsq.OpenRegularNoFollowBounded(filepath.Join(s.Dir, "snapshot.json"), snapshotLimit)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, snapshotLimit+1))
	if err != nil {
		return err
	}
	if n > snapshotLimit {
		return errSnapshotBound
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	if sum != verified {
		return errPublishedConcurrently
	}
	return nil
}

// An evidence directory contains immutable files. Its version changes when a
// writer adds a name, a sweep removes one, or the directory is replaced.
type evidenceBudget struct {
	mu      sync.Mutex
	version fsq.FileVersion
	used    int64
}

// measure runs under evidence.lock. Consume the cached value so even a
// failed write that published its name cannot leave a reusable old total.
func (b *evidenceBudget) measure(ctx context.Context, dir string, directory os.FileInfo) (int64, error) {
	cached := b.version
	b.version = fsq.FileVersion{}
	version, _, err := fsq.LstatVersion(dir, time.Now())
	if err != nil {
		return 0, err
	}
	if cached != (fsq.FileVersion{}) && cached == version {
		return b.used, nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if !os.SameFile(opened, directory) {
		return 0, fsq.ErrDeliveryRootChanged
	}
	var used int64
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		entries, err := f.ReadDir(128)
		if err == io.EOF {
			current, _, err := fsq.LstatVersion(dir, time.Now())
			if err != nil {
				return 0, err
			}
			if current != version {
				return 0, errors.New("board evidence directory changed during budget scan; retry")
			}
			return used, nil
		}
		if err != nil {
			return 0, err
		}
		for _, e := range entries {
			info, err := e.Info()
			if err != nil {
				return 0, err
			}
			used += info.Size()
		}
	}
}

func (b *evidenceBudget) remember(dir string, measured os.FileInfo, used int64) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(".")
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !os.SameFile(info, measured) {
		return
	}
	version, stable, err := fsq.OpenVersion(f, time.Now())
	if err != nil || version == (fsq.FileVersion{}) {
		return
	}
	if !stable {
		// An immediate second writer can add a file in the same filesystem
		// clock tick. Leave mtime intact and sample a later kernel ctime
		// before releasing the evidence lock. If the clock cannot separate
		// the two, the next writer must measure again.
		if err := root.Chtimes(".", time.Time{}, info.ModTime()); err != nil {
			return
		}
		version, _, err = fsq.OpenVersion(f, time.Now())
		if err != nil {
			return
		}
		fields := version.Fields()
		if !fields.Exists || *fields.CtimeNanos <= *fields.MtimeNanos {
			return
		}
	}
	b.version, b.used = version, used
}
