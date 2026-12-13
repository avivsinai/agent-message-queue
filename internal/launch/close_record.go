package launch

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	lastCloseFilename = "last-close.json"
	lastCloseVersion  = 1
)

// closeRecord is the last committed close of a session's managed layout.
// Unlike the binding, this evidence survives removal of the runtime layout.
type closeRecord struct {
	Version             int       `json:"version"`
	Generation          string    `json:"generation"`
	ClosedAt            time.Time `json:"closed_at"`
	ConsultantHighWater int       `json:"consultant_high_water,omitempty"`
	ConsultantNs        []int     `json:"consultant_ns,omitempty"`
}

func (r closeRecord) validate() error {
	if r.Version != lastCloseVersion {
		return fmt.Errorf("unsupported close record version %d", r.Version)
	}
	if r.Generation == "" {
		if !r.ClosedAt.IsZero() {
			return fmt.Errorf("mark-only close record cannot contain close evidence")
		}
	} else {
		if strings.TrimSpace(r.Generation) == "" {
			return fmt.Errorf("close record generation is required")
		}
		if r.ClosedAt.IsZero() || r.ClosedAt.Location() != time.UTC {
			return fmt.Errorf("close record requires a UTC closed_at")
		}
	}
	if r.ConsultantHighWater < 0 {
		return fmt.Errorf("close record consultant high-water cannot be negative")
	}
	return nil
}

func readLastClose(dir *fsq.DeliveryRoot) (closeRecord, error) {
	if dir == nil {
		return closeRecord{}, nil
	}
	file, info, err := dir.OpenRegularNoFollow(lastCloseFilename)
	if err != nil {
		return closeRecord{}, err
	}
	defer func() { _ = file.Close() }()
	if info.Mode().Perm() != 0o600 {
		return closeRecord{}, fmt.Errorf("close record permissions are %04o, want 0600", info.Mode().Perm())
	}
	data, err := io.ReadAll(io.LimitReader(file, 32<<10+1))
	if err != nil {
		return closeRecord{}, err
	}
	if len(data) > 32<<10 {
		return closeRecord{}, fmt.Errorf("close record exceeds 32 KiB")
	}
	var record closeRecord
	if err := decodeStrict(data, &record); err != nil {
		return closeRecord{}, fmt.Errorf("decode close record: %w", err)
	}
	if err := record.validate(); err != nil {
		return closeRecord{}, err
	}
	return record, nil
}

func writeLastClose(dir *fsq.DeliveryRoot, generation string, bindings ...BindingRecord) (closeRecord, error) {
	record := closeRecord{Version: lastCloseVersion, Generation: generation, ClosedAt: time.Now().UTC()}
	if len(bindings) > 0 {
		binding := bindings[0]
		history := readConsultantHistory(&binding, nil, nil)
		record.ConsultantHighWater = history.highWater
		for n := range history.current {
			record.ConsultantNs = append(record.ConsultantNs, n)
		}
		slices.Sort(record.ConsultantNs)
	}
	return writeCloseRecord(dir, record)
}

func writeMarkOnlyClose(dir *fsq.DeliveryRoot, history consultantHistory) (closeRecord, error) {
	if history.highWater == 0 {
		if err := dir.Remove(lastCloseFilename); err != nil && !os.IsNotExist(err) {
			return closeRecord{}, err
		}
		return closeRecord{}, nil
	}
	record := closeRecord{Version: lastCloseVersion, ConsultantHighWater: history.highWater}
	for n := range history.current {
		record.ConsultantNs = append(record.ConsultantNs, n)
	}
	slices.Sort(record.ConsultantNs)
	return writeCloseRecord(dir, record)
}

func writeCloseRecord(dir *fsq.DeliveryRoot, record closeRecord) (closeRecord, error) {
	if err := record.validate(); err != nil {
		return closeRecord{}, err
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return closeRecord{}, err
	}
	_, err = dir.WriteFileAtomic(".", lastCloseFilename, append(data, '\n'), 0o600)
	return record, err
}

// A record from before this feature is absent. Other read failures are
// uncertain state and must not silently become an old close.
func lastCloseOrLegacy(dir *fsq.DeliveryRoot) (closeRecord, error) {
	record, err := readLastClose(dir)
	if os.IsNotExist(err) {
		return closeRecord{}, nil
	}
	return record, err
}
