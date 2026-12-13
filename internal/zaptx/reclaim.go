package zaptx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const ReclaimFilename = "reclaim.json"

// Reclamation is the durable bridge between an owner's local evidence and a
// new incarnation. A reclaim never turns an unreachable peer into an ACK.
type Reclamation struct {
	Version      int          `json:"version"`
	Env          string       `json:"env"`
	Retired      zapgate.Gate `json:"retired"`
	Incarnation  string       `json:"incarnation"`
	Tx           string       `json:"tx"`
	Peer         string       `json:"peer"`
	LastRecordAt time.Time    `json:"last_record_at"`
	FirstAt      time.Time    `json:"first_confirmation_at"`
	SecondAt     time.Time    `json:"second_confirmation_at"`
}

// ReclaimEvidence is read under the environment and control locks before
// asking the owner to make the two irreversible attestations.
type ReclaimEvidence struct {
	Tx           string
	Peer         string
	LastRecordAt time.Time
	Reclaimed    bool
}

func validReclamation(r Reclamation) bool {
	return r.Version == 1 && label(r.Env) && label(r.Peer) && hexID(r.Incarnation, 32) && ValidTx(r.Tx) &&
		r.Incarnation != r.Retired.Incarnation && r.Retired.Env == r.Env && label(r.Retired.Incarnation) &&
		r.Retired.State == zapgate.StateClosed && (r.Retired.Reason == zapgate.ReasonTransferFence || r.Retired.Reason == zapgate.ReasonSurrendered) &&
		r.Retired.Generation < ^uint64(0) && !r.LastRecordAt.IsZero() && !r.FirstAt.IsZero() && !r.SecondAt.IsZero() &&
		r.FirstAt.Location() == time.UTC && r.SecondAt.Location() == time.UTC && r.LastRecordAt.Location() == time.UTC
}

func readReclaim(c *fsq.DeliveryRoot) (*Reclamation, error) {
	raw, err := c.ReadRegularNoFollow(ReclaimFilename)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrJournal
	}
	var r Reclamation
	if format.RejectDuplicateJSONKeysFold(raw, "") != nil || json.Unmarshal(raw, &r) != nil || !validReclamation(r) {
		return nil, ErrJournal
	}
	encoded, err := json.Marshal(r)
	if err != nil || !bytes.Equal(bytes.TrimSpace(raw), encoded) {
		return nil, ErrJournal
	}
	return &r, nil
}

// InspectReclaim returns the durable evidence the owner must see before
// attesting. A completed reclaim is idempotent, but no other recovery gate
// may be reclaimed a second time.
func InspectReclaim(root string) (ReclaimEvidence, error) {
	return inspectReclaim(root, time.Time{})
}

func inspectReclaim(root string, legacy time.Time) (ReclaimEvidence, error) {
	var evidence ReclaimEvidence
	err := withControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		r, err := readReclaim(c)
		if err != nil {
			return err
		}
		if r != nil {
			if g.State != zapgate.StateClosed || g.Reason != zapgate.ReasonRecovery || g.Env != r.Env || g.Incarnation != r.Incarnation || g.Generation != r.Retired.Generation+1 {
				return ErrJournal
			}
			evidence = ReclaimEvidence{Tx: r.Tx, Peer: r.Peer, LastRecordAt: r.LastRecordAt, Reclaimed: true}
			return nil
		}
		if g.State == zapgate.StateOpen && g.Reason == "" {
			return fmt.Errorf("this host already owns %s", g.Env)
		}
		if g.State != zapgate.StateClosed || (g.Reason != zapgate.ReasonTransferFence && g.Reason != zapgate.ReasonSurrendered) {
			return ErrConflict
		}
		last, err := reclaimLast(c, g)
		if err != nil {
			return err
		}
		evidence = ReclaimEvidence{Tx: last.tx, Peer: last.begin.Peer, LastRecordAt: reclaimRecordTime(last, legacy)}
		return nil
	})
	return evidence, err
}

func reclaimLast(c *fsq.DeliveryRoot, g zapgate.Gate) (state, error) {
	entries, err := c.ReadDir("tx")
	if err != nil {
		return state{}, err
	}
	var latest state
	for _, file := range entries {
		id, ok := strings.CutSuffix(file.Name(), ".jsonl")
		if !ok || !hexID(id, 32) {
			return state{}, ErrJournal
		}
		item, err := load(c, g, id)
		if err != nil {
			return state{}, err
		}
		item.heldAt = item.recordedAt
		if latest.tx == "" || item.begin.Epoch > latest.begin.Epoch {
			latest = item
		} else if item.begin.Epoch == latest.begin.Epoch {
			return state{}, ErrJournal
		}
	}
	if latest.tx == "" {
		return state{}, fmt.Errorf("RECLAIM_NO_TRANSACTION: the journal has no locally held transaction")
	}
	return latest, nil
}

func reclaimRecordTime(s state, legacy time.Time) time.Time {
	for i := len(s.records) - 1; i >= 0; i-- {
		if !s.records[i].At.IsZero() {
			return s.records[i].At
		}
	}
	// The first Z4 records predate a per-record timestamp. Registration's
	// durable creation time is the only honest bound available for them.
	return legacy
}

// Reclaim records the attestation before any identity changes. The returned
// record is also the operation's recovery key: replay uses it rather than a
// fresh random incarnation.
func Reclaim(root, incarnation string, first, second time.Time) (Reclamation, error) {
	return reclaim(root, incarnation, first, second, time.Time{})
}

func reclaim(root, incarnation string, first, second, legacy time.Time) (Reclamation, error) {
	var saved Reclamation
	err := withControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		r, err := readReclaim(c)
		if err != nil {
			return err
		}
		if r != nil {
			saved = *r
			last, err := load(c, r.Retired, r.Tx)
			if err != nil || last.tx != r.Tx || last.begin.Peer != r.Peer || last.phase != "superseded" || len(last.records) == 0 || last.records[len(last.records)-1].Reason != "reclaim" {
				return ErrJournal
			}
			if g != r.Retired && (g.Env != r.Env || g.Incarnation != r.Incarnation || g.State != zapgate.StateClosed || g.Reason != zapgate.ReasonRecovery || g.Generation != r.Retired.Generation+1) {
				return ErrJournal
			}
			return nil
		}
		last, err := reclaimLast(c, g)
		if err != nil {
			return err
		}
		if !hexID(incarnation, 32) || incarnation == g.Incarnation || first.IsZero() || second.IsZero() || first.Location() != time.UTC || second.Location() != time.UTC {
			return ErrConflict
		}
		r = &Reclamation{Version: 1, Env: g.Env, Retired: g, Incarnation: incarnation, Tx: last.tx, Peer: last.begin.Peer,
			LastRecordAt: reclaimRecordTime(last, legacy), FirstAt: first, SecondAt: second}
		if !validReclamation(*r) {
			return ErrConflict
		}
		raw, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if _, err := c.WriteFileAtomic(".", ReclaimFilename, raw, 0600); err != nil {
			return err
		}
		record := Record{Phase: "superseded", Reason: "reclaim", At: second}
		if err := last.advance(record); err != nil {
			return err
		}
		line, err := json.Marshal(entry{Tx: last.tx, Generation: g.Generation, RecordedAt: second, Record: record})
		if err != nil {
			return err
		}
		if _, err := c.AppendLedgerLine("tx", last.tx+".jsonl", append(line, '\n')); err != nil {
			return err
		}
		if err := c.SyncDirChain("tx"); err != nil {
			return err
		}
		saved = *r
		return nil
	})
	return saved, err
}

// InspectReclaimForSlot binds legacy evidence to the registration record.
func InspectReclaimForSlot(root string, created time.Time) (ReclaimEvidence, error) {
	return inspectReclaim(root, created.UTC())
}

// ReclaimForSlot is the slot registry's durable transition entry point.
func ReclaimForSlot(root, incarnation string, first, second, created time.Time) (Reclamation, error) {
	return reclaim(root, incarnation, first, second, created.UTC())
}
