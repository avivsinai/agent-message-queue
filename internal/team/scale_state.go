package team

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const scalePath = layerDir + "/scale.json"

func decodeScale(r io.Reader, out any) error {
	data, err := io.ReadAll(io.LimitReader(r, maxRecordBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxRecordBytes || !utf8.Valid(data) || !json.Valid(data) {
		return fmt.Errorf("need UTF-8 JSON up to %d bytes, read %d", maxRecordBytes, len(data))
	}
	if err := format.RejectDuplicateJSONKeysFold(data, "scale"); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(out)
}

func ReadScaleInput(r io.Reader) (ScaleInput, error) {
	in := ScaleInput{Review: &reviewLoad{K: -1, Q: -1, P: -1}}
	err := decodeScale(r, &in)
	return in, err
}

func loadScale(root *fsq.DeliveryRoot) (scaleState, error) {
	var state scaleState
	f, info, err := root.OpenRegularNoFollow(filepath.FromSlash(scalePath))
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	defer func() { _ = f.Close() }()
	if info.Mode().Perm() != 0600 {
		return state, fmt.Errorf("scale state mode %04o, require 0600", info.Mode().Perm())
	}
	if err := decodeScale(f, &state); err != nil {
		return state, err
	}
	if state.Last <= 0 || state.Last > time.Now().Unix() || state.Added < 0 || state.Added > state.Last || state.Subject == "" || state.Observed.IsZero() || state.Observed.Unix() > state.Last || len(state.Seats) == 0 || len(state.Seats) > 128 {
		return state, fmt.Errorf("invalid scale checkpoint last=%d added=%d seats=%d", state.Last, state.Added, len(state.Seats))
	}
	for h, c := range state.Seats {
		if fsq.ValidateHandle(h) != nil || c.Changed <= 0 || c.Changed > state.Last || c.Surplus < 0 || c.Surplus > state.Last || c.Healthy < 0 || c.Healthy > confirmations {
			return state, fmt.Errorf("invalid clock for %q %+v at %d", h, c, state.Last)
		}
	}
	return state, nil
}

func withScaleLock(root *fsq.DeliveryRoot, fn func() error) error {
	f, err := root.OpenLockFile(filepath.FromSlash(layerDir), "scale.lock", 0600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return fsq.WithExclusiveFileLock(f, fn)
}

// WithEnabledSeat serializes new commitments with parking. The first apply
// only starts dwell clocks, so an absent checkpoint needs no lock or writes.
func WithEnabledSeat(root *fsq.DeliveryRoot, handle string, commit func() error) error {
	if _, err := root.Lstat(filepath.FromSlash(scalePath)); errors.Is(err, os.ErrNotExist) {
		return commit()
	} else if err != nil {
		return err
	}
	return withScaleLock(root, func() error {
		state, err := loadScale(root)
		if err != nil {
			return exitcode.ActionRequiredError("read team scale: %v", err)
		}
		if state.Seats[handle].Parked {
			return exitcode.ActionRequiredError("%s parked at %d, new assignments allowed=0", handle, state.Seats[handle].Changed)
		}
		return commit()
	})
}

// Scale changes only dispatch eligibility in the authenticated child queue.
// Neither a snapshot nor a runtime binding can authorize a launch.
func Scale(base, child string, in ScaleInput, apply bool) (ScalePlan, error) {
	root, err := openQueueRoot(child)
	if err != nil {
		return ScalePlan{}, err
	}
	defer func() { _ = root.Close() }()
	var plan ScalePlan
	run := func(commit bool) error {
		record, err := ReadRecord(base, in.Session)
		if err != nil {
			return err
		}
		if _, err := launch.LoadJournal(root); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return err
			}
			return fmt.Errorf("session %q has an unresolved launch journal", in.Session)
		}
		binding, err := launch.LoadBinding(root)
		if err != nil {
			return err
		}
		bound := map[string]bool{}
		for _, res := range binding.Resources.Resources {
			bound[res.Agent] = true
		}
		groups, err := in.validate(record, binding.HostIdentity, bound)
		if err != nil {
			return err
		}
		old, err := loadScale(root)
		if err != nil {
			return err
		}
		now := time.Now()
		if in.Observed.After(now) || now.Sub(in.Observed) >= interval*time.Second || !in.Observed.After(old.Observed) {
			return fmt.Errorf("need newer observation age 0..<60s: observed=%s prior=%s last=%d now=%s", in.Observed, old.Observed, old.Last, now.UTC())
		}
		if old.Last != 0 {
			if old.Subject != in.Subject || len(old.Seats) != len(in.Seats) {
				return fmt.Errorf("pool changed: subject %q seats %d, expected %q seats %d", in.Subject, len(in.Seats), old.Subject, len(old.Seats))
			}
			for _, s := range in.Seats {
				if _, ok := old.Seats[s.Handle]; !ok {
					return fmt.Errorf("%q outside saved pool of %d", s.Handle, len(old.Seats))
				}
			}
		}
		var next scaleState
		plan, next = planScale(in, groups, old, now.Unix())
		if !commit || plan.Wait > 0 {
			return nil
		}
		return saveScale(root, next)
	}
	// Refuse an unapproved snapshot before acquiring any write capability.
	// Recompute under both locks so no preview can serve as authority.
	if err := run(false); err != nil || !apply || plan.Wait > 0 {
		return plan, err
	}
	lease, err := launch.AcquireLease(root, "")
	if err != nil {
		return plan, err
	}
	err = withScaleLock(root, func() error { return run(true) })
	return plan, errors.Join(err, lease.Release())
}

func saveScale(root *fsq.DeliveryRoot, next scaleState) error {
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if len(data) > maxRecordBytes {
		return fmt.Errorf("scale state %d bytes exceeds %d", len(data), maxRecordBytes)
	}
	if _, err = root.WriteFileAtomic(filepath.FromSlash(layerDir), "scale.json", data, 0600); err != nil {
		return err
	}
	return root.SyncDirChain(filepath.FromSlash(layerDir))
}
