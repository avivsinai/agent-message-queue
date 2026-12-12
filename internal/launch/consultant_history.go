package launch

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// consultantHistory is persisted launch identity. Current numbers come from
// placement derived from project config. Canonical consultant mailboxes are
// total-loss allocation evidence only; they never classify a runtime seat.
type consultantHistory struct {
	highWater int
	current   map[int]struct{}
}

func readConsultantHistory(binding *BindingRecord, journal *LaunchJournal, closed *closeRecord) consultantHistory {
	history := consultantHistory{current: make(map[int]struct{})}
	if binding != nil {
		history.observe(binding.Placement, binding.ConsultantHighWater)
	}
	if journal != nil {
		history.observe(journal.Placement, journal.ConsultantHighWater)
	}
	if closed != nil {
		if binding == nil && journal == nil {
			history.observe(PlacementPreview{Effective: Placement{
				Consultant:       closed.ConsultantLegacy || len(closed.ConsultantNs) > 0,
				ConsultantLegacy: closed.ConsultantLegacy, ConsultantNs: closed.ConsultantNs,
			}}, closed.ConsultantHighWater)
		} else if closed.ConsultantHighWater > history.highWater {
			history.highWater = closed.ConsultantHighWater
		}
	}
	return history
}

func (h *consultantHistory) observe(placement PlacementPreview, highWater int) {
	if highWater > h.highWater {
		h.highWater = highWater
	}
	effective := placement.Effective
	if effective.ConsultantLegacy || effective.ConsultantCount() > 0 && len(effective.ConsultantNs) == 0 {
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
// writing the new entry. It refuses when the shared numeric space is exhausted.
func NextConsultantN(cfg ProjectConfig, binding *BindingRecord, journal *LaunchJournal, closes ...closeRecord) (int, error) {
	var closed *closeRecord
	if len(closes) > 0 {
		closed = &closes[0]
	}
	history := readConsultantHistory(binding, journal, closed)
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
	if history.highWater >= consultantMaxN {
		return 0, fmt.Errorf("consultant identity space exhausted (maximum %d)", consultantMaxN)
	}
	return history.highWater + 1, nil
}

func reconcileConsultantHighWater(cfg ProjectConfig, binding *BindingRecord, journal *LaunchJournal, closed *closeRecord, mailboxes ...closeRecord) (int, error) {
	history := readConsultantHistory(binding, journal, closed)
	for _, mailbox := range mailboxes {
		if binding != nil || journal != nil || closed != nil {
			continue
		}
		if consultantMailboxHasUndeclared(cfg, mailbox) {
			log.Printf("no consultant launch history; treating retained consultant mailboxes as earlier consultants")
		}
		history.observe(PlacementPreview{Effective: Placement{
			Consultant:       mailbox.ConsultantLegacy || len(mailbox.ConsultantNs) > 0,
			ConsultantLegacy: mailbox.ConsultantLegacy, ConsultantNs: mailbox.ConsultantNs,
		}}, mailbox.ConsultantHighWater)
	}
	issued := history.highWater
	for _, n := range cfg.ConsultantNs() {
		if n <= issued {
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

const consultantMaxN = 9999

func consultantMailboxHasUndeclared(cfg ProjectConfig, mailbox closeRecord) bool {
	declared := make(map[int]struct{}, len(cfg.ConsultantNs()))
	for _, n := range cfg.ConsultantNs() {
		declared[n] = struct{}{}
	}
	for _, n := range mailbox.ConsultantNs {
		if _, ok := declared[n]; !ok {
			return true
		}
	}
	return mailbox.ConsultantLegacy && !cfg.HasLegacyConsultant()
}

func consultantMailboxHistory(root *fsq.DeliveryRoot, cfg ProjectConfig) (closeRecord, error) {
	entries, err := os.ReadDir(filepath.Join(root.Base(), "agents"))
	if os.IsNotExist(err) {
		return closeRecord{}, nil
	}
	if err != nil {
		return closeRecord{}, err
	}
	record := closeRecord{}
	legacy := cfg.DefaultSession + "-consultant"
	prefix := legacy + "-"
	for _, entry := range entries {
		name := entry.Name()
		if name != legacy && !strings.HasPrefix(name, prefix) {
			continue
		}
		if !entry.IsDir() {
			log.Printf("skipping non-directory consultant mailbox entry")
			continue
		}
		if name == legacy {
			record.ConsultantLegacy = true
			record.ConsultantHighWater = max(record.ConsultantHighWater, 1)
			continue
		}
		suffix := strings.TrimPrefix(name, prefix)
		if suffix == "" || strings.HasPrefix(suffix, "0") || strings.IndexFunc(suffix, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
			continue
		}
		n, err := strconv.Atoi(suffix)
		if err != nil {
			log.Printf("skipping consultant mailbox with unreadable number")
			continue
		}
		if n > consultantMaxN {
			log.Printf("skipping consultant mailbox number above %d", consultantMaxN)
			continue
		}
		if n > 0 {
			record.ConsultantNs = append(record.ConsultantNs, n)
			record.ConsultantHighWater = max(record.ConsultantHighWater, n)
		}
	}
	return record, nil
}

func readConsultantClose(root *fsq.DeliveryRoot) (*closeRecord, error) {
	dir, err := closeStateDir(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	record, err := readLastClose(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &record, nil
}
