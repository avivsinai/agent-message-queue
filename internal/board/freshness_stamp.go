package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// FreshnessFile is the small per-pass stamp the watch writes (W4). It
// answers one question: when did the pass last confirm this generation.
// Readers use it instead of the publication time to age source facts; the
// generation in it must match the published generation, otherwise the
// reader falls back to the publication time.
const FreshnessFile = "freshness.json"

// Freshness is the only per-pass artifact of a quiet watch: the generation
// it confirmed and the time of the pass. Mode 0600; replaced atomically.
type Freshness struct {
	Generation uint64    `json:"generation"`
	At         time.Time `json:"at"`
}

// WriteFreshness stamps the generation the completed pass confirmed. It
// refuses to stamp a generation that is not the published one: freshness
// always names the facts it covered.
func (s Store) WriteFreshness(state Snapshot, at time.Time) error {
	data, err := json.Marshal(Freshness{Generation: state.Generation, At: at.UTC()})
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = fsq.WriteStateFile(filepath.Dir(s.Dir), filepath.Base(s.Dir)+"/"+FreshnessFile, data, 0o600)
	return err
}

// Freshness reads the stamp, or returns the zero value when it is absent
// or unreadable. A missing stamp is never an error: readers show the
// publication time instead.
func (s Store) Freshness() Freshness {
	data, err := os.ReadFile(filepath.Join(s.Dir, FreshnessFile))
	if err != nil {
		return Freshness{}
	}
	var f Freshness
	if json.Unmarshal(data, &f) != nil {
		return Freshness{}
	}
	return f
}

// SourceObservedAt is the time a fresh view shows for a source read. The
// stamp must name the snapshot's own generation; anything else means the
// stamp is from a different publication and only the publication time is
// honest.
func (s Snapshot) SourceObservedAt(stamp Freshness) time.Time {
	if stamp.Generation == s.Generation && !stamp.At.IsZero() {
		return stamp.At
	}
	return s.PublishedAt
}
