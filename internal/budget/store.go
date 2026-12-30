package budget

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/jsonkeys"
)

const (
	config   = "meta/dispatch-budget.json"
	dir      = "extensions/dispatch/budget"
	maxBytes = 1 << 20
	maxHolds = 4096
)

type snapshot struct {
	Generation uint64
	Observed   time.Time
	Limits     map[string]Limit
}

func read(fs *fsq.DeliveryRoot, path string, out any) error {
	f, _, err := fs.OpenRegularNoFollow(filepath.FromSlash(path))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maxBytes || !json.Valid(raw) {
		return fmt.Errorf("invalid or oversized %s", path)
	}
	if err := jsonkeys.WalkJSONKeys(json.NewDecoder(bytes.NewReader(raw)), jsonkeys.JSONKeyPolicy{FoldKey: strings.ToLower}); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(out)
}

func write(fs *fsq.DeliveryRoot, name string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(raw) > maxBytes {
		return fmt.Errorf("%s exceeds %d bytes", name, maxBytes)
	}
	if _, err = fs.WriteFileAtomic(filepath.FromSlash(dir), name, raw, 0600); err != nil {
		return err
	}
	return fs.SyncDirChain(filepath.FromSlash(dir))
}

func locked(fs *fsq.DeliveryRoot, key string, fn func() error) error {
	f, err := fs.OpenLockFile(filepath.FromSlash(dir), key+".lock", 0600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return fsq.WithExclusiveFileLock(f, fn)
}

func policies(fs *fsq.DeliveryRoot) (map[string]policy, error) {
	var all map[string]policy
	if err := read(fs, config, &all); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("%s: %w", config, err)
	}
	if len(all) == 0 {
		return nil, errors.New("empty " + config)
	}
	seen := map[string]bool{}
	for key, p := range all {
		if _, err := hex.DecodeString(key); err != nil || len(key) != 32 || key != strings.ToLower(key) || !p.valid() {
			return nil, fmt.Errorf("invalid budget policy for login %q", key)
		}
		for _, seat := range p.Seats {
			if seen[seat] || fsq.ValidateHandle(seat) != nil {
				return nil, fmt.Errorf("invalid or repeated budget seat %q", seat)
			}
			seen[seat] = true
		}
	}
	return all, nil
}

// Publish copies only configured accounts. An older board pass cannot
// overwrite a newer generation that completed publication first.
func Publish(fs *fsq.DeliveryRoot, generation uint64, observed time.Time, limits map[string]map[string]Limit) error {
	all, err := policies(fs)
	if err != nil {
		return err
	}
	for key := range all {
		err = locked(fs, key, func() error {
			name := key + ".limits"
			var prev snapshot
			if err := read(fs, dir+"/"+name, &prev); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if prev.Generation > generation || prev.Generation == generation && !observed.After(prev.Observed) {
				return nil
			}
			return write(fs, name, snapshot{generation, observed, limits[key]})
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func forSeat(fs *fsq.DeliveryRoot, seat string) (string, policy, error) {
	all, err := policies(fs)
	if err != nil {
		return "", policy{}, err
	}
	for key, p := range all {
		if slices.Contains(p.Seats, seat) {
			return key, p, nil
		}
	}
	return "", policy{}, nil
}

// Reserve serializes the read, decision and durable charge before releasing
// the login lock. No tracker or delivery operation runs under this lock.
func Reserve(fs *fsq.DeliveryRoot, seat string, force bool, closed func() map[string]time.Time) (string, error) {
	key, p, err := forSeat(fs, seat)
	if err != nil || key == "" {
		return "", err
	}
	done := closed()
	id := rand.Text()
	err = locked(fs, key, func() error { return reserve(fs, key, p, id, force, done, time.Now().UTC()) })
	if err != nil {
		return "", fmt.Errorf("login %s: %w", key, err)
	}
	return id, nil
}

func reserve(fs *fsq.DeliveryRoot, key string, p policy, id string, force bool, closed map[string]time.Time, now time.Time) error {
	name := key + ".json"
	var s ledger
	if err := read(fs, dir+"/"+name, &s); errors.Is(err, os.ErrNotExist) {
		s.Holds = make(map[string]liability)
	} else if err != nil {
		return err
	} else if s.Holds == nil || s.Updated.IsZero() || s.Updated.After(now) {
		return fmt.Errorf("invalid ledger timestamp %s or missing reservations", s.Updated)
	}
	for _, b := range s.Banks {
		if b.Credit < 0 || b.Credit > 100 || b.AsOf.After(s.Updated) || b.Reset.IsZero() != b.AsOf.IsZero() {
			return errors.New("invalid budget ledger bank")
		}
	}
	var snap snapshot
	telemetry := read(fs, dir+"/"+key+".limits", &snap)
	if telemetry == nil && (snap.Observed.IsZero() || snap.Observed.After(now) || now.Sub(snap.Observed) > freshness) {
		telemetry = fmt.Errorf("snapshot observed=%s now=%s max_age=%s", snap.Observed.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), freshness)
	}
	if telemetry == nil {
		for j, name := range windows {
			if err := snap.Limits[name].check(now, s.Banks[j]); err != nil {
				telemetry = fmt.Errorf("%s: %w", name, err)
				break
			}
		}
	}
	var hold error
	if telemetry == nil {
		reserved, err := s.outstanding(closed, now)
		if err != nil {
			return err
		}
		hold = s.advance(p, snap.Limits, now, reserved, force)
	} else if !force {
		return fmt.Errorf("refresh board usage: %w", telemetry)
	}
	if hold == nil {
		if len(s.Holds) >= maxHolds {
			return fmt.Errorf("ledger full: %d unresolved reservations", len(s.Holds))
		}
		h := liability{Amount: [2]float64{p.Short.Reserve, p.Long.Reserve}}
		s.Holds[id] = h
		for j, v := range h.Amount {
			s.Banks[j].Credit = max(0, s.Banks[j].Credit-v)
		}
		s.Updated = now
	}
	if err := write(fs, name, s); err != nil {
		return err
	}
	return hold
}

// Cancel is only for a definitive lost claim, before work could be delivered.
func Cancel(fs *fsq.DeliveryRoot, seat, id string) error {
	key, p, err := forSeat(fs, seat)
	if err != nil {
		return err
	}
	if key == "" {
		return errors.New("lost claim budget policy changed")
	}
	return locked(fs, key, func() error {
		var state ledger
		name := key + ".json"
		if err := read(fs, dir+"/"+name, &state); err != nil {
			return err
		}
		h, ok := state.Holds[id]
		if !ok {
			return errors.New("lost claim reservation missing")
		}
		delete(state.Holds, id)
		if p.Mode == "spread" {
			for j, r := range []rule{p.Short, p.Long} {
				state.Banks[j].Credit = min(r.Burst, state.Banks[j].Credit+h.Amount[j])
			}
		}
		return write(fs, name, state)
	})
}
