package launch

import "fmt"

// consultantHistory is persisted launch identity, not a handle classification.
// Current numbers come only from placement derived from project config.
type consultantHistory struct {
	highWater int
	current   map[int]struct{}
}

func readConsultantHistory(binding *BindingRecord, journal *LaunchJournal) consultantHistory {
	history := consultantHistory{current: make(map[int]struct{})}
	if binding != nil {
		history.observe(binding.Placement, binding.ConsultantHighWater)
	}
	if journal != nil {
		history.observe(journal.Placement, journal.ConsultantHighWater)
	}
	return history
}

func (h *consultantHistory) observe(placement PlacementPreview, highWater int) {
	if highWater > h.highWater {
		h.highWater = highWater
	}
	effective := placement.Effective
	if effective.ConsultantLegacy || effective.ConsultantCount() > 0 && len(effective.ConsultantNs) == 0 {
		h.current[1] = struct{}{}
		if h.highWater < 1 {
			h.highWater = 1
		}
	}
	for _, n := range effective.ConsultantNs {
		h.current[n] = struct{}{}
		if n > h.highWater {
			h.highWater = n
		}
	}
}

// NextConsultantN allocates above every number known to the persistent binding,
// an interrupted launch journal, and the proposed config. Launch never calls
// this for an ordinary declaration; writers adding a consultant call it before
// writing the new entry.
func NextConsultantN(cfg ProjectConfig, binding *BindingRecord, journal *LaunchJournal) int {
	history := readConsultantHistory(binding, journal)
	for _, n := range cfg.ConsultantNs() {
		if n > history.highWater {
			history.highWater = n
		}
	}
	if cfg.HasLegacyConsultant() {
		if history.highWater < 1 {
			history.highWater = 1
		}
	}
	return history.highWater + 1
}

func reconcileConsultantHighWater(cfg ProjectConfig, binding *BindingRecord, journal *LaunchJournal) (int, error) {
	history := readConsultantHistory(binding, journal)
	for _, n := range cfg.ConsultantNs() {
		if n <= history.highWater {
			if _, current := history.current[n]; !current {
				return 0, fmt.Errorf("consultant n %d was already issued and is not currently bound", n)
			}
		}
		if n > history.highWater {
			history.highWater = n
		}
	}
	return history.highWater, nil
}
