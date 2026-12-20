package main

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
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const (
	retroScheduleSchema      = "amq/board-retro-schedule/v1"
	retroScheduleClaimSchema = "amq/board-retro-schedule-claim/v1"
	retroScheduleClaimTTL    = 10 * time.Minute
)

type retroScheduleState struct {
	Schema      string               `json:"schema"`
	LastSlot    *time.Time           `json:"last_slot,omitempty"`
	Result      *retroScheduleResult `json:"result,omitempty"`
	LastFailure *time.Time           `json:"last_failure,omitempty"`
}

// UnmarshalJSON keeps the scheduler's top-level shape strict while decoding
// the nested retro document leniently for rolling upgrades.
func (s *retroScheduleState) UnmarshalJSON(data []byte) error {
	var wire struct {
		Schema      string          `json:"schema"`
		LastSlot    *time.Time      `json:"last_slot,omitempty"`
		Result      json.RawMessage `json:"result,omitempty"`
		LastFailure *time.Time      `json:"last_failure,omitempty"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return err
	}
	*s = retroScheduleState{Schema: wire.Schema, LastSlot: wire.LastSlot, LastFailure: wire.LastFailure}
	if len(wire.Result) != 0 && !bytes.Equal(bytes.TrimSpace(wire.Result), []byte("null")) {
		s.Result = new(retroScheduleResult)
		if err := json.Unmarshal(wire.Result, s.Result); err != nil {
			return err
		}
	}
	return nil
}

type retroScheduleClaim struct {
	Schema    string    `json:"schema"`
	Token     string    `json:"token"`
	ClaimedAt time.Time `json:"claimed_at"`
}

type retroScheduleStore struct {
	dir                  string
	beforeAcquireForTest func()
}

func newRetroScheduleStore(dir string) retroScheduleStore {
	return retroScheduleStore{dir: dir}
}

func (s retroScheduleStore) statePath() string { return filepath.Join(s.dir, "retro-schedule.json") }
func (s retroScheduleStore) claimPath() string {
	return filepath.Join(s.dir, "retro-schedule-claim.json")
}
func (s retroScheduleStore) lockPath() string { return filepath.Join(s.dir, "retro-schedule.lock") }

func (s retroScheduleStore) Load() (retroScheduleState, error) {
	var state retroScheduleState
	if err := readRetroScheduleJSON(s.statePath(), &state); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return retroScheduleState{Schema: retroScheduleSchema}, nil
		}
		return retroScheduleState{}, err
	}
	if state.Schema != retroScheduleSchema {
		return retroScheduleState{}, fmt.Errorf("retro schedule schema %q is unsupported", state.Schema)
	}
	return state, nil
}

func (s retroScheduleStore) acquire(now time.Time) (retroScheduleClaim, bool, error) {
	if s.beforeAcquireForTest != nil {
		s.beforeAcquireForTest()
	}
	var claim retroScheduleClaim
	acquired := false
	err := lock.WithExclusiveFileLock(s.lockPath(), func() error {
		current, exists, err := s.readClaim()
		if err != nil {
			return err
		}
		if exists && !current.ClaimedAt.After(now) && now.Before(current.ClaimedAt.Add(retroScheduleClaimTTL)) {
			return nil
		}
		token, err := retroScheduleToken()
		if err != nil {
			return err
		}
		claim = retroScheduleClaim{Schema: retroScheduleClaimSchema, Token: token, ClaimedAt: now.UTC()}
		if err := writeRetroScheduleJSON(s.claimPath(), claim); err != nil {
			return err
		}
		acquired = true
		return nil
	})
	return claim, acquired, err
}

func (s retroScheduleStore) release(claim retroScheduleClaim) error {
	return lock.WithExclusiveFileLock(s.lockPath(), func() error {
		current, exists, err := s.readClaim()
		if err != nil {
			return err
		}
		if !exists || current.Token != claim.Token {
			return errors.New("retro schedule claim was taken over")
		}
		if err := os.Remove(s.claimPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove retro schedule claim: %w", err)
		}
		return nil
	})
}

func (s retroScheduleStore) complete(claim retroScheduleClaim, state retroScheduleState, beforeSave func() error) error {
	return lock.WithExclusiveFileLock(s.lockPath(), func() error {
		current, exists, err := s.readClaim()
		if err != nil {
			return err
		}
		if !exists || current.Token != claim.Token {
			return errors.New("retro schedule claim was taken over")
		}
		// Mail, when supplied, runs only after this exact token is revalidated.
		// An expired run cannot notify after a newer run takes the claim.
		if beforeSave != nil {
			if err := beforeSave(); err != nil {
				return err
			}
		}
		state.Schema = retroScheduleSchema
		if err := writeRetroScheduleJSON(s.statePath(), state); err != nil {
			return err
		}
		if err := os.Remove(s.claimPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove retro schedule claim: %w", err)
		}
		return nil
	})
}

func (s retroScheduleStore) readClaim() (retroScheduleClaim, bool, error) {
	var claim retroScheduleClaim
	if err := readRetroScheduleJSON(s.claimPath(), &claim); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return retroScheduleClaim{}, false, nil
		}
		return retroScheduleClaim{}, false, err
	}
	if claim.Schema != retroScheduleClaimSchema || claim.Token == "" || claim.ClaimedAt.IsZero() {
		return retroScheduleClaim{}, false, errors.New("retro schedule claim is invalid")
	}
	return claim, true, nil
}

func readRetroScheduleJSON(path string, target any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return fmt.Errorf("decode %s: trailing JSON value", path)
	}
	return nil
}

func writeRetroScheduleJSON(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = fsq.WriteStateFile(filepath.Dir(path), filepath.Base(path), append(data, '\n'), 0o600)
	return err
}

func retroScheduleToken() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}
