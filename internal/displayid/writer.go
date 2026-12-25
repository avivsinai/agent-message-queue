package displayid

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

// Deferred reports only the expected absence of numbering state. Pending
// imports are visible so the operator knows to finish the import.
func Deferred(err error) bool {
	return ErrorReason(err) == "not_initialized"
}

// AllocateRecord finds the record's existing base root and keeps all numbering
// there, including when record is a direct session capability.
func AllocateRecord(record *fsq.DeliveryRoot, kind Kind, id string) (string, error) {
	recordPath := record.Base()
	basePath := (route.Walker{}).ClassifyRoot(recordPath)
	targetRoot := "base"
	if basePath != "" {
		relative, err := filepath.Rel(basePath, recordPath)
		if err != nil || relative == "." || relative != filepath.Base(relative) || relative == ".." {
			return "", errorf("unavailable", "invalid_target_root", "%q", recordPath)
		}
		targetRoot = "session/" + filepath.ToSlash(relative)
	} else {
		basePath = recordPath
	}
	identity, err := fsq.SnapshotDeliveryRoot(basePath)
	if err != nil {
		return "", errorf("unavailable", "unreadable", "%v", err)
	}
	base, err := fsq.OpenDeliveryRoot(basePath, identity)
	if err != nil {
		return "", errorf("unavailable", "unreadable", "%v", err)
	}
	defer func() { _ = base.Close() }()
	return Allocate(base, kind, Target{Root: targetRoot, ID: id})
}

type writerDocument struct {
	Schema        int                        `json:"schema"`
	Aliases       map[Kind]map[string]Target `json:"aliases"`
	Next          map[string]uint64          `json:"next"`
	ImportPending bool                       `json:"import_pending"`
	ImportBatch   *importBatchState          `json:"import_batch,omitempty"`
}

// Allocate assigns a stable alias after the canonical record is durable. It
// never nests the alias lock with an owner-evidence lock. Send and capture call
// it only after releasing evidence locks. Zap admission remains outermost;
// cleanup and zap archive scans do not take this alias lock. Failures defer the
// alias; they never roll back or rewrite the canonical message.
func Allocate(base *fsq.DeliveryRoot, kind Kind, target Target) (alias string, err error) {
	if kind != KindOwnerRecord && kind != KindStandingOrder {
		return "", errorf("unavailable", "invalid_kind", "%q", kind)
	}
	if err := validateTarget(target); err != nil {
		return "", err
	}
	// Avoid creating lock state on a root that has not started numbering.
	// The locked read below closes the race with import reservation. Only that
	// read opens the sidecar: without the lock another writer can replace the
	// file while it is opened.
	if _, err := base.Lstat(SidecarPath); errors.Is(err, fs.ErrNotExist) {
		if _, err := base.Lstat(SidecarLockPath); err != nil {
			return "", errorf("unavailable", "not_initialized", "%s", SidecarPath)
		}
	}
	err = withAliasLock(base, func() error {
		data, err := readSidecar(base)
		if err != nil {
			return err
		}
		if _, err := Decode(data); err != nil {
			return err
		}
		var doc writerDocument
		if err := json.Unmarshal(data, &doc); err != nil {
			return errorf("unavailable", "unreadable", "%v", err)
		}
		if doc.ImportPending {
			return errorf("unavailable", "import_pending", "%s; rerun amq instruction import with the pending bundle", SidecarPath)
		}
		for _, existingKind := range kinds {
			for existingAlias, existingTarget := range doc.Aliases[existingKind] {
				if existingTarget == target {
					alias = existingAlias
					return nil
				}
			}
		}
		if doc.Next == nil {
			doc.Next = map[string]uint64{}
		}
		maxima := map[Kind]uint64{}
		for _, existingKind := range kinds {
			for existingAlias := range doc.Aliases[existingKind] {
				_, number, _, err := Parse(existingAlias)
				if err != nil {
					return err
				}
				if number > maxima[existingKind] {
					maxima[existingKind] = number
				}
			}
		}
		for _, nextKind := range kinds {
			key := string(nextKind)
			if doc.Next[key] == 0 {
				if maxima[nextKind] == ^uint64(0) {
					return errorf("unavailable", "invalid_counter", "%s is exhausted", key)
				}
				doc.Next[key] = maxima[nextKind] + 1
			}
			if doc.Next[key] <= maxima[nextKind] {
				return errorf("unavailable", "invalid_counter", "%s must exceed %d", key, maxima[nextKind])
			}
		}
		number := doc.Next[string(kind)]
		if number == ^uint64(0) {
			return errorf("unavailable", "invalid_counter", "%s is exhausted", kind)
		}
		if kind == KindOwnerRecord {
			alias = fmt.Sprintf("OR-%04d", number)
		} else {
			alias = fmt.Sprintf("S%d", number)
		}
		if doc.Aliases[kind] == nil {
			doc.Aliases[kind] = map[string]Target{}
		}
		doc.Aliases[kind][alias] = target
		doc.Next[string(kind)] = number + 1

		var raw map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			return errorf("unavailable", "unreadable", "%v", err)
		}
		updated, err := encodeWriterDocument(raw, doc)
		if err != nil {
			return errorf("unavailable", "unwritable", "%v", err)
		}
		if len(updated) > MaxSidecarSize {
			return errorf("unavailable", "too_large", "%s", SidecarPath)
		}
		if _, err := base.WriteFileAtomic(path.Dir(SidecarPath), path.Base(SidecarPath), updated, 0o600); err != nil {
			return errorf("unavailable", "unwritable", "%v", err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return alias, nil
}

func withAliasLock(base *fsq.DeliveryRoot, write func() error) error {
	lockFile, err := base.OpenLockFile(path.Dir(SidecarLockPath), path.Base(SidecarLockPath), 0o600)
	if err != nil {
		return errorf("unavailable", "lock", "%v", err)
	}
	defer func() { _ = lockFile.Close() }()
	deadline := time.Now().Add(750 * time.Millisecond)
	err = lock.WithExclusiveFileLockUntilFile(lockFile, func() bool { return !time.Now().Before(deadline) }, write)
	if errors.Is(err, lock.ErrStopped) {
		return errorf("unavailable", "lock_busy", "%s", SidecarLockPath)
	}
	return err
}

// StartNumbering initializes an empty family. The record check runs before
// lock creation and again under the lock, so a concurrent first record either
// blocks initialization or receives the first alias afterward.
func StartNumbering(base *fsq.DeliveryRoot, hasRecords func() (bool, error)) (bool, error) {
	data, err := Read(base)
	if err == nil {
		if _, err := Decode(data); err != nil {
			return false, err
		}
		return false, nil
	}
	if ErrorReason(err) != "not_initialized" {
		return false, err
	}
	records, err := hasRecords()
	if err != nil {
		return false, err
	}
	if records {
		return false, errorf("unavailable", "records_exist", "import the existing numbers first")
	}
	started := false
	err = withAliasLock(base, func() error {
		data, err := readSidecar(base)
		if err == nil {
			_, err = Decode(data)
			return err
		}
		if ErrorReason(err) != "not_initialized" {
			return err
		}
		records, err := hasRecords()
		if err != nil {
			return err
		}
		if records {
			return errorf("unavailable", "records_exist", "import the existing numbers first")
		}
		doc := writerDocument{
			Schema: 1,
			Aliases: map[Kind]map[string]Target{
				KindOwnerRecord: {}, KindStandingOrder: {},
			},
			Next: map[string]uint64{string(KindOwnerRecord): 1, string(KindStandingOrder): 1},
		}
		encoded, err := encodeWriterDocument(map[string]json.RawMessage{}, doc)
		if err != nil {
			return errorf("unavailable", "unwritable", "%v", err)
		}
		if _, err := base.WriteFileAtomic(path.Dir(SidecarPath), path.Base(SidecarPath), encoded, 0o600); err != nil {
			return errorf("unavailable", "unwritable", "%v", err)
		}
		started = true
		return nil
	})
	return started, err
}

// encodeWriterDocument replaces only allocation-owned top-level values. Every
// other value, including later writer fields, keeps its exact raw JSON bytes.
func encodeWriterDocument(raw map[string]json.RawMessage, doc writerDocument) ([]byte, error) {
	owned := map[string]any{
		"schema": doc.Schema, "aliases": doc.Aliases, "next": doc.Next, "import_pending": doc.ImportPending,
	}
	if doc.ImportBatch != nil {
		owned["import_batch"] = doc.ImportBatch
	}
	for rawKey := range raw {
		if strings.EqualFold(rawKey, "import_batch") {
			delete(raw, rawKey)
		}
	}
	for key, value := range owned {
		for rawKey := range raw {
			if rawKey != key && strings.EqualFold(rawKey, key) {
				delete(raw, rawKey)
			}
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		raw[key] = encoded
	}
	keys := make([]string, 0, len(raw))
	for key := range raw {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var out bytes.Buffer
	out.WriteByte('{')
	for i, key := range keys {
		if i > 0 {
			out.WriteByte(',')
		}
		encodedKey, err := json.Marshal(key)
		if err != nil {
			return nil, err
		}
		out.Write(encodedKey)
		out.WriteByte(':')
		out.Write(raw[key])
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}
