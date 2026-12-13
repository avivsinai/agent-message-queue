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
			history.observe(PlacementPreview{Effective: Placement{ConsultantNs: closed.ConsultantNs}}, closed.ConsultantHighWater)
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
	placements := []Placement{placement.Effective}
	if placement.Requested != nil {
		placements = append(placements, *placement.Requested)
	}
	for _, current := range placements {
		for _, n := range current.ConsultantNs {
			h.current[n] = struct{}{}
			if n > h.highWater {
				h.highWater = n
			}
		}
	}
}

type consultantAlreadyIssuedError struct {
	n    int
	next int
}

func (e *consultantAlreadyIssuedError) Error() string {
	if e.next == 0 {
		return fmt.Sprintf("consultant n %d was already issued and is not currently bound; no free n remains (maximum %d)", e.n, consultantMaxN)
	}
	return fmt.Sprintf("consultant n %d was already issued and is not currently bound; next free n is %d", e.n, e.next)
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
		history.observe(PlacementPreview{Effective: Placement{ConsultantNs: mailbox.ConsultantNs}}, mailbox.ConsultantHighWater)
	}
	issued := history.highWater
	for _, n := range cfg.ConsultantNs() {
		if n <= issued {
			if _, current := history.current[n]; !current {
				next := issued + 1
				if next > consultantMaxN {
					next = 0
				}
				return 0, &consultantAlreadyIssuedError{n: n, next: next}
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
	return false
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
	prefix := cfg.DefaultSession + "-consultant-"
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		if !entry.IsDir() {
			log.Printf("skipping non-directory consultant mailbox entry")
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
