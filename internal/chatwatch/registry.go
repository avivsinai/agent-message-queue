package chatwatch

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const (
	DirName = "extensions/chat-watch"
	// Operator logs are not durable histories. Diagnostic updates replace the
	// bounded state below; stdout summaries belong to the process supervisor.
	metadataMode = 0o600
)

type Registry struct {
	BaseRoot   string
	BaseRootID string
}

func (r Registry) openRoot() (*fsq.DeliveryRoot, error) {
	if !filepath.IsAbs(r.BaseRoot) || r.BaseRootID == "" {
		return nil, fmt.Errorf("chat-watch storage requires an authenticated absolute base root")
	}
	identity, err := fsq.SnapshotDeliveryRoot(r.BaseRoot)
	if err != nil {
		return nil, fmt.Errorf("open chat-watch base root: %w", err)
	}
	actual, err := fsq.StableTreeIdentityInfo(identity.FileInfo())
	if err != nil {
		return nil, fmt.Errorf("verify chat-watch base root identity: %w", err)
	}
	if !fsq.SamePersistedTreeIdentity(r.BaseRootID, actual) {
		return nil, errors.New("chat-watch base root identity changed")
	}
	root, err := fsq.OpenDeliveryRoot(r.BaseRoot, identity)
	if err != nil {
		return nil, fmt.Errorf("open chat-watch base root: %w", err)
	}
	return root, nil
}

func (r Registry) withLock(filename string, fn func(*fsq.DeliveryRoot) error) error {
	// chatwatch admits before each write to the portable root.
	admission, err := zapgate.Admit(r.BaseRoot)
	if err != nil {
		return err
	}
	defer admission.Release()
	root, err := r.openRoot()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	file, err := root.OpenLockFile(DirName, filename, metadataMode)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	return fsq.WithExclusiveFileLock(file, func() error { return fn(root) })
}

func (r Registry) tryLock(filename string) (func(), bool, error) {
	root, err := r.openRoot()
	if err != nil {
		return nil, false, err
	}
	file, err := root.OpenLockFile(DirName, filename, metadataMode)
	if err != nil {
		_ = root.Close()
		return nil, false, err
	}
	ok, err := lock.TryLock(file)
	if err != nil || !ok {
		_ = file.Close()
		_ = root.Close()
		return nil, false, err
	}
	release := func() {
		_ = lock.Unlock(file)
		_ = file.Close()
		_ = root.Close()
	}
	return release, true, nil
}

func readMetadataFile(root *fsq.DeliveryRoot, name string) ([]byte, error) {
	file, _, err := root.OpenRegularNoFollow(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxMetadataBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxMetadataBytes {
		return nil, fmt.Errorf("watch metadata exceeds %d bytes", maxMetadataBytes)
	}
	return data, nil
}

func (r Registry) snapshot(root *fsq.DeliveryRoot) (State, error) {
	var state State
	data, err := readMetadataFile(root, filepath.Join(DirName, "watches.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return newState(), nil
	}
	if err != nil {
		return state, fmt.Errorf("read watch state: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&state); err != nil {
		return state, fmt.Errorf("decode watch state: %w", err)
	}
	if err := requireJSONEnd(dec); err != nil {
		return state, fmt.Errorf("decode watch state: %w", err)
	}
	if err := validateState(state, r.BaseRoot, r.BaseRootID); err != nil {
		return state, fmt.Errorf("invalid watch state: %w", err)
	}
	return state, nil
}

func validateState(state State, baseRoot, baseRootID string) error {
	if state.Schema != Schema || state.Watches == nil || state.Reads == nil {
		return fmt.Errorf("expected %s with watches and reads", Schema)
	}
	ids := map[string]bool{}
	groups := map[string]bool{}
	for _, w := range state.Watches {
		if ids[w.ID] {
			return fmt.Errorf("duplicate watch id")
		}
		ids[w.ID] = true
		groups[groupKey(w)] = true
		if err := validateWatch(w, baseRoot, baseRootID); err != nil {
			return err
		}
		if w.CreatedAt.IsZero() || !errorKinds[w.LastError] || len(w.LastMessageID) > 256 {
			return fmt.Errorf("invalid watch metadata")
		}
	}
	for group, read := range state.Reads {
		if !groups[group] {
			return fmt.Errorf("read status belongs to an inactive group")
		}
		if read.Failures > 0 && (read.Reason == "" || !errorKinds[read.Reason] || read.NextAt.IsZero() || read.Outage == nil) ||
			read.Failures == 0 && (read.Reason != "" || !read.NextAt.IsZero()) {
			return fmt.Errorf("invalid read status")
		}
		outage := read.Outage
		if outage != nil && (outage.Since.IsZero() || !errorKinds[outage.LastError] ||
			len(outage.LastMessageID) > 256 || !outage.RecoveredAt.IsZero() && outage.NotifiedAt.IsZero()) {
			return fmt.Errorf("invalid conversation health")
		}
	}
	return nil
}

func (r Registry) save(root *fsq.DeliveryRoot, state State) error {
	if err := validateState(state, r.BaseRoot, r.BaseRootID); err != nil {
		return fmt.Errorf("refuse invalid watch state: %w", err)
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > maxMetadataBytes {
		return fmt.Errorf("watch state exceeds %d bytes; remove unused watches", maxMetadataBytes)
	}
	_, err = root.WriteFileAtomic(DirName, "watches.json", data, metadataMode)
	return err
}

func (r Registry) update(fn func(*State) error) error {
	return r.withLock("watches.lock", func(root *fsq.DeliveryRoot) error {
		state, err := r.snapshot(root)
		if err != nil {
			return err
		}
		if err := fn(&state); err != nil {
			return err
		}
		return r.save(root, state)
	})
}

// LockRun reserves the one long-running companion for this base.
// Poll sweeps have a separate lock so one-shot diagnostics can overlap idle
// daemons without duplicating a read or delivery.
func (r Registry) LockRun() (func(), bool, error) {
	return r.tryLock("run.lock")
}

// LockPoll reserves one reader pass without waiting for a running companion.
func (r Registry) LockPoll() (func(), bool, error) {
	return r.tryLock("poll.lock")
}

func (r Registry) Snapshot() (State, error) {
	var state State
	err := r.withLock("watches.lock", func(root *fsq.DeliveryRoot) error {
		var err error
		state, err = r.snapshot(root)
		return err
	})
	return state, err
}

func (r Registry) Add(spec WatchSpec, now time.Time) (Watch, error) {
	var created Watch
	spec.From = normalizer(spec.From)
	spec.ExcludeSelf = normalizer(spec.ExcludeSelf)
	err := r.update(func(state *State) error {
		for _, w := range state.Watches {
			if w.Conversation == spec.Conversation && w.ThreadTS == spec.ThreadTS &&
				strings.EqualFold(w.From, spec.From) && strings.EqualFold(w.ExcludeSelf, spec.ExcludeSelf) &&
				w.Notify == spec.Notify && w.Route == spec.Route {
				created = w
				return nil
			}
		}
		for {
			var random [8]byte
			if _, err := rand.Read(random[:]); err != nil {
				return err
			}
			candidate, err := newWatch(spec, hex.EncodeToString(random[:]), now)
			if err != nil {
				return err
			}
			if err := validateWatch(candidate, r.BaseRoot, r.BaseRootID); err != nil {
				return err
			}
			unique := true
			for _, w := range state.Watches {
				unique = unique && w.ID != candidate.ID
			}
			if unique {
				created = candidate
				state.Watches = append(state.Watches, candidate)
				return nil
			}
		}
	})
	return created, err
}

func (r Registry) Remove(id string) (bool, error) {
	if !idPattern.MatchString(id) {
		return false, usageError("invalid watch id")
	}
	removed := false
	err := r.update(func(state *State) error {
		keep := state.Watches[:0]
		for _, w := range state.Watches {
			if w.ID == id {
				removed = true
				continue
			}
			keep = append(keep, w)
		}
		state.Watches = keep
		active := make(map[string]bool)
		for _, w := range state.Watches {
			active[groupKey(w)] = true
		}
		for group := range state.Reads {
			if !active[group] {
				delete(state.Reads, group)
			}
		}
		return nil
	})
	return removed, err
}

// Delivery commits durable dispatch and its cursor under one registry lock.
// Therefore remove cannot return and then allow another notice. Sending is
// bounded and never reads message bodies as arguments.
func (r Registry) Delivery(id, expectedCursor string, deliver func() (string, error), nextCursor string, readAt time.Time, delivered int) error {
	if !validTS(expectedCursor) || !validTS(nextCursor) || compareTS(nextCursor, expectedCursor) <= 0 {
		return fmt.Errorf("invalid delivery cursor")
	}
	var deliveryErr error
	err := r.update(func(state *State) error {
		for i := range state.Watches {
			w := &state.Watches[i]
			if w.ID != id {
				continue
			}
			if w.LastTS != expectedCursor {
				return fmt.Errorf("watch cursor changed during reader call")
			}
			messageID, err := deliver()
			if err != nil {
				w.LastError = "delivery_failed"
				w.LastReadAt = readAt.UTC()
				deliveryErr = err
				return nil
			}
			w.LastTS = nextCursor
			w.LastMessageID = messageID
			w.LastReadAt = readAt.UTC()
			w.LastError = ""
			w.Delivered += uint64(delivered)
			return nil
		}
		return nil
	})
	if err != nil {
		return err
	}
	return deliveryErr
}

// FinishRead commits read status, or advances unrelated/nonmatching replies.
// It never advances past a notification batch that still needs delivery.
func (r Registry) FinishRead(id, expectedCursor, nextCursor string, readAt time.Time, delivered int) error {
	if !validTS(expectedCursor) || !validTS(nextCursor) || compareTS(nextCursor, expectedCursor) < 0 {
		return fmt.Errorf("invalid read cursor")
	}
	return r.update(func(state *State) error {
		for i := range state.Watches {
			w := &state.Watches[i]
			if w.ID == id && w.LastTS == expectedCursor {
				w.LastTS = nextCursor
				w.LastReadAt = readAt.UTC()
				w.LastError = ""
				w.Delivered += uint64(delivered)
				return nil
			}
		}
		return nil
	})
}

func (r Registry) FailRead(id string, at time.Time, reason string) error {
	return r.update(func(state *State) error {
		for i := range state.Watches {
			w := &state.Watches[i]
			if w.ID == id {
				w.LastReadAt = at.UTC()
				w.LastError = reason
			}
		}
		return nil
	})
}

func (r Registry) WriteConfig(cfg Config) error {
	var err error
	cfg.Reader.ArchiveHost, err = NormalizeArchiveHost(cfg.Reader.ArchiveHost)
	if err != nil {
		return err
	}
	if err := validateConfig(cfg, r.BaseRoot, r.BaseRootID); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if len(data) > 64<<10 {
		return fmt.Errorf("configuration is too large")
	}
	return r.withLock("watches.lock", func(root *fsq.DeliveryRoot) error {
		_, err = root.WriteFileAtomic(DirName, "config.json", data, metadataMode)
		return err
	})
}

func (r Registry) ReadConfig() (Config, error) {
	var cfg Config
	root, err := r.openRoot()
	if err != nil {
		return cfg, err
	}
	defer func() { _ = root.Close() }()
	data, err := readMetadataFile(root, filepath.Join(DirName, "config.json"))
	if err != nil {
		return cfg, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("invalid chat-watch configuration: %w", err)
	}
	if err := requireJSONEnd(dec); err != nil {
		return cfg, fmt.Errorf("invalid chat-watch configuration: %w", err)
	}
	if err := validateConfig(cfg, r.BaseRoot, r.BaseRootID); err != nil {
		return cfg, fmt.Errorf("invalid chat-watch configuration: %w", err)
	}
	cfg.Reader.ArchiveHost, err = NormalizeArchiveHost(cfg.Reader.ArchiveHost)
	if err != nil {
		return cfg, fmt.Errorf("invalid chat-watch configuration: %w", err)
	}
	return cfg, nil
}

func validateConfig(cfg Config, baseRoot, baseRootID string) error {
	if cfg.Schema != Schema || cfg.BaseRoot != baseRoot || cfg.BaseRootID != baseRootID ||
		len(cfg.Reader.Command) == 0 || !filepath.IsAbs(cfg.Reader.Command[0]) {
		return fmt.Errorf("invalid chat-watch configuration")
	}
	if _, err := NormalizeArchiveHost(cfg.Reader.ArchiveHost); err != nil {
		return err
	}
	for _, arg := range cfg.Reader.Command {
		if arg == "" {
			return fmt.Errorf("reader command arguments cannot be empty")
		}
	}
	if err := validateRoute(cfg.Alert.Route); err != nil {
		return err
	}
	if cfg.Alert.Route.BaseRoot != baseRoot || cfg.Alert.Route.BaseRootID != baseRootID {
		return fmt.Errorf("alert route belongs to another AMQ base")
	}
	if cfg.Alert.Handle == "" || fsq.ValidateHandle(cfg.Alert.Handle) != nil {
		return fmt.Errorf("invalid alert recipient")
	}
	return nil
}
