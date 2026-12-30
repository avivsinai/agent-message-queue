package board

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// FreshnessFile is the small per-pass stamp the watch writes (W4). It
// answers one question: when did the pass last confirm this generation.
// Readers use it instead of the publication time; the generation must match.
const FreshnessFile = "freshness.json"

const freshnessLimit = 64 << 10

// Freshness is the only per-pass artifact of a quiet watch: the generation
// it confirmed and the time of the pass.
type Freshness struct {
	Generation uint64    `json:"generation"`
	At         time.Time `json:"at"`
	// Machine is the reading this pass took. It has its own time and is not
	// about the generation, so a stamp of another generation still dates it.
	Machine MachineLoad `json:"machine,omitzero"`
}

func (f Freshness) valid() bool {
	return f.Generation != 0 && !f.At.IsZero()
}

// appliesTo rejects a stamp for another or unpublished generation, or from
// before the evidence it confirms. It cannot move a publication backwards.
func (f Freshness) appliesTo(generation uint64, publishedAt time.Time) bool {
	return f.valid() && f.Generation == generation && !f.At.Before(publishedAt)
}

// passFreshness records the stamp result independently of a durable commit.
type passFreshness struct {
	now     func() time.Time
	machine MachineLoad
	err     error
}

func (p *passFreshness) stamp(generation uint64) Freshness {
	return Freshness{Generation: generation, At: p.now().UTC(), Machine: p.machine}
}

// stampNewPublication stamps a pair just made durable under writer.lock.
func (s Store) stampNewPublication(stamp Freshness) error {
	if err := s.safeDirectory(); err != nil {
		return err
	}
	if err := s.validateIdentity(context.Background()); err != nil {
		return err
	}
	return s.writeFreshnessLocked(stamp)
}

// WriteFreshness stamps the completed pass for the current publication. The
// check and replacement share the publication lock, so a stronger answer
// cannot be overwritten by a watch that started on an older generation.
func (s Store) WriteFreshness(state Snapshot, at time.Time) error {
	return s.writeFreshness(state, Freshness{Generation: state.Generation, At: at.UTC()})
}

func (s Store) writeFreshness(state Snapshot, stamp Freshness) error {
	if !stamp.valid() {
		return errors.New("board freshness requires a published generation and time")
	}
	if err := s.safeDirectory(); err != nil {
		return err
	}
	return lock.WithExclusiveFileLockUntil(filepath.Join(s.Dir, "writer.lock"), func() bool { return false }, func() error {
		if err := s.validateIdentity(context.Background()); err != nil {
			return err
		}
		current, err := s.pendingContent()
		if err != nil {
			return err
		}
		if !s.matchesPublication(state, current) {
			return errPublishedConcurrently
		}
		return s.writeFreshnessLocked(stamp)
	})
}

// writeFreshnessLocked runs under the exclusive publication lock after the
// caller verified the pair or finished publishing it in that same section.
func (s Store) writeFreshnessLocked(stamp Freshness) error {
	if !stamp.valid() {
		return errors.New("board freshness requires a published generation and time")
	}
	older := s.Freshness()
	if older.Generation == stamp.Generation && older.At.After(stamp.At) {
		return nil
	}
	if stamp.Machine.At.IsZero() {
		// A pass that took no reading keeps the last one, which has its own time.
		stamp.Machine = older.Machine
	}
	data, err := json.Marshal(stamp)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = fsq.WriteStateFile(filepath.Dir(s.Dir), filepath.Base(s.Dir)+"/"+FreshnessFile, data, 0o600)
	return err
}

// Freshness reads the stamp, or returns the zero value when it is absent,
// unsafe, invalid or unreadable. A missing stamp falls back to publication.
func (s Store) Freshness() Freshness {
	data, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, FreshnessFile), freshnessLimit)
	if err != nil {
		return Freshness{}
	}
	var f Freshness
	if json.Unmarshal(data, &f) != nil || !f.valid() {
		return Freshness{}
	}
	return f
}

// SourceObservedAt is the time a read view shows for the completed pass. It
// never claims that an older individual measurement happened at this time.
func (s Snapshot) SourceObservedAt(stamp Freshness) time.Time {
	if stamp.appliesTo(s.Generation, s.PublishedAt) {
		return stamp.At
	}
	return s.PublishedAt
}
