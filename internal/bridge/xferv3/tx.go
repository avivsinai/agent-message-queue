package xferv3

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type Owed struct {
	Signed  Signed
	Payload []byte
	Path    string
}

func ListTx(root string, peer Host) ([]Owed, error) {
	dir := filepath.Join(root, "bridge", txDirName, peer.s)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var owed []Owed
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || name == "tmp" {
			continue
		}
		if strings.HasSuffix(name, ".no") {
			if _, err := ParseID(strings.TrimSuffix(name, ".no")); err == nil {
				continue
			}
		}
		id, err := ParseID(name)
		if err != nil {
			continue
		}
		path := filepath.Join(dir, name)
		facts, torn, ledErr := readLedger(ledgerPath(root, id))
		if ledErr == nil && !torn && foldState(facts) == StateDiscard {
			continue
		}
		raw, ok, err := readBundle(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		signed, payload, err := ParseBundle(raw)
		if err != nil || signed.ID() != id {
			continue
		}
		owed = append(owed, Owed{Signed: signed, Payload: payload, Path: path})
	}
	sort.Slice(owed, func(i, j int) bool {
		return owed[i].Signed.ID().String() < owed[j].Signed.ID().String()
	})
	return owed, nil
}

type PendingMetadata struct {
	ID       ID
	Modified time.Time
}

// FirstPendingTransfer identifies mail to deliver or discard before a rename.
// Include removed peers. Each transfer still carries the old host name.
func FirstPendingTransfer(root string) (Host, ID, error) {
	entries, err := os.ReadDir(filepath.Join(root, "bridge", txDirName))
	if os.IsNotExist(err) {
		return Host{}, ID{}, nil
	}
	if err != nil {
		return Host{}, ID{}, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			return Host{}, ID{}, fmt.Errorf("expected a transfer directory for %q", entry.Name())
		}
		peer, err := ParseHost(entry.Name())
		if err != nil {
			return Host{}, ID{}, err
		}
		pending, err := ListTxMetadataForInspection(root, peer)
		if err != nil {
			return Host{}, ID{}, err
		}
		if len(pending) != 0 {
			return peer, pending[0].ID, nil
		}
	}
	return Host{}, ID{}, nil
}

// ListTxMetadataForInspection takes one compact snapshot of pending evidence.
// It never retains payload bytes. Malformed, oversized, non-regular, or torn
// evidence fails closed; a file that vanishes after enumeration is ignored.
func ListTxMetadataForInspection(root string, peer Host) ([]PendingMetadata, error) {
	dir := filepath.Join(root, "bridge", txDirName, peer.s)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var owed []PendingMetadata
	for _, entry := range entries {
		name := entry.Name()
		if name == "tmp" || fsq.IsCreateNewTempName(name) {
			continue
		}
		if cut := strings.LastIndex(name, ".tmp-"); cut > 0 && fsq.IsAtomicWriteTempName(name, name[1:cut]) {
			continue
		}
		if entry.IsDir() {
			if _, err := ParseID(name); err == nil {
				return nil, fmt.Errorf("invalid pending transfer %q: not a regular file", name)
			}
			continue
		}
		if strings.HasSuffix(name, ".no") {
			if _, err := ParseID(strings.TrimSuffix(name, ".no")); err == nil {
				continue
			}
		}
		id, err := ParseID(name)
		if err != nil {
			return nil, fmt.Errorf("invalid pending transfer name %q", name)
		}
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("invalid pending transfer %q: not a regular file", name)
		}
		facts, torn, ledErr := readLedger(ledgerPath(root, id))
		if ledErr != nil || torn {
			return nil, fmt.Errorf("invalid pending transfer %q: ledger is unsettled", name)
		}
		if foldState(facts) == StateDiscard {
			continue
		}
		raw, ok, err := readBundle(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("invalid pending transfer %q", name)
		}
		signed, err := ParseBundleRecord(raw)
		if err != nil || signed.ID() != id || signed.Record().Dest().Host() != peer {
			return nil, fmt.Errorf("invalid pending transfer %q", name)
		}
		owed = append(owed, PendingMetadata{ID: id, Modified: info.ModTime()})
	}
	sort.Slice(owed, func(i, j int) bool { return owed[i].ID.String() < owed[j].ID.String() })
	return owed, nil
}

// maxBundleBytes is the largest bundle ParseBundle can accept: three
// length-prefixed fields holding a record, a signature and a payload.
const maxBundleBytes = 3*4 + MaxRecordBytes + ed25519.SignatureSize + MaxPayloadBytes

// readBundle reads a tx bundle without following a symlink at its name. ok
// is false for non-regular or oversized evidence. Missing files propagate
// os.ErrNotExist so inspection can distinguish consumption from corruption.
func readBundle(path string) (raw []byte, ok bool, err error) {
	file, _, err := fsq.OpenRegularNoFollowBounded(path, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}
	if errors.Is(err, fsq.ErrNotRegularFile) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = file.Close() }()
	raw, err = io.ReadAll(io.LimitReader(file, maxBundleBytes+1))
	if err != nil {
		return nil, false, err
	}
	return raw, len(raw) <= maxBundleBytes, nil
}

// ConsumeTx removes a delivered item and the refusal note an earlier
// round left beside it.
func ConsumeTx(path string) error {
	if err := os.Remove(path); err != nil {
		return err
	}
	_ = os.Remove(path + ".no")
	return nil
}

func VerifyAndConsume(path string, pub ed25519.PublicKey, receipt SignedReceipt, receiver, sender Host, id ID) error {
	got := receipt.Receipt()
	if got.ID() != id || got.Receiver() != receiver || got.Sender() != sender {
		return ErrBadID
	}
	if err := VerifyReceipt(pub, receipt); err != nil {
		return err
	}
	return ConsumeTx(path)
}
