package board

import (
	"fmt"
	"time"
)

// FreshnessWindow supplies the documented default when a pure view fixture
// does not pass board settings. Loaded settings keep their explicit bound.
func FreshnessWindow(cfg Config) time.Duration {
	if cfg.LivenessWindow == 0 {
		return DefaultConfig().LivenessWindow
	}
	return cfg.LivenessWindow
}

// checkFreshness is the pure projection's publication guard. Persisted
// readers use CheckFreshnessAt with this snapshot's confirmed pass.
// Sources are never read or retried here.
func checkFreshness(s Snapshot, cfg Config, now time.Time) error {
	return CheckFreshnessAt(s, cfg, now, Freshness{})
}

// CheckFreshnessAt applies the generation-bound completed-pass stamp to the
// same publication guard. A missing or foreign stamp proves nothing new.
func CheckFreshnessAt(s Snapshot, cfg Config, now time.Time, fresh Freshness) error {
	return checkFreshnessAt(s.SourceObservedAt(fresh), cfg, now)
}

func checkFreshnessAt(published time.Time, cfg Config, now time.Time) error {
	if published.IsZero() {
		return fmt.Errorf("the board has no published snapshot; run amq-board sync --init")
	}
	if elapsed := now.Sub(published); elapsed > FreshnessWindow(cfg) {
		return fmt.Errorf("the board snapshot is %s old; run amq-board sync first", age(elapsed))
	}
	return nil
}

// PublicationRefresh is the outcome of a view's request for a new source
// pass. Repair is a command, not text the view has already run.
type PublicationRefresh struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
	Repair string `json:"repair"`
}

// StalenessText formats the model's stale verdict and publication age. The
// model computes both once; every face prints from those fields. The caller
// gates on m.Stale: a fresh publication prints no marker.
func StalenessText(m Model) string {
	published := nowAge(m)
	text := ""
	if m.PublishedAt.IsZero() {
		text = "STALE: published at an unknown time. Every number below is from then."
	} else {
		age := age(published)
		text = fmt.Sprintf("STALE: published %s ago (%s). Every number below is from then.", age, m.PublishedAt.UTC().Format(time.RFC3339))
	}
	if m.Refresh != nil {
		return text + fmt.Sprintf(" Refresh: %s. Run %s.", m.Refresh.Reason, m.Refresh.Repair)
	}
	return text + " Run amq-board sync."
}

func nowAge(m Model) time.Duration {
	if d := m.GeneratedAt.Sub(m.PublishedAt); d > 0 {
		return d
	}
	return 0
}

// MarkStale keeps every publication age explicit, including a live view that
// remains open across its freshness bound. No configuration retry belongs here.
func MarkStale(m *Model) {
	if m == nil {
		return
	}
	m.PublishedAgeSeconds = max(0, int64(nowAge(*m)/time.Second))
	m.Stale = CheckFreshnessAt(Snapshot{Generation: m.Generation, PublishedAt: m.PublishedAt}, m.Config, m.GeneratedAt, m.freshness) != nil
	markMachineHistoryFreshness(*m, m.MachineHistory)
}
