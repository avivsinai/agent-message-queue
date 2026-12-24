package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Config is persisted to meta/config.json and captures the initial setup.
type Config struct {
	Version    int       `json:"version"`
	CreatedUTC string    `json:"created_utc"`
	Agents     []string  `json:"agents"`
	SendPeers  SendPeers `json:"send_peers,omitempty"`
}

// WriteConfig writes <root>/meta/config.json (path), taking the same config
// lock EnsureAgent holds, so the existence check and the write cannot
// interleave with a concurrent roster registration: without it, an
// `amq init --force` could land between a registration's read and write and
// be silently undone.
func WriteConfig(path string, cfg Config, force bool) error {
	identity, err := fsq.SnapshotDeliveryRoot(filepath.Dir(filepath.Dir(path)))
	if err != nil {
		return fmt.Errorf("snapshot root: %w", err)
	}
	root, err := fsq.OpenDeliveryRoot(filepath.Dir(filepath.Dir(path)), identity)
	if err != nil {
		return fmt.Errorf("open root: %w", err)
	}
	defer func() { _ = root.Close() }()
	return WriteConfigOn(root, cfg, force)
}

// WriteConfigOn writes config.json through the root capability, under the
// config lock, for both the existence check and the write, so a directory
// swapped in at the path after the root was opened is never touched.
func WriteConfigOn(root *fsq.DeliveryRoot, cfg Config, force bool) error {
	return root.WithConfigLock(func(r *fsq.DeliveryRoot) error {
		if !force {
			// Stat, not a read: a FIFO or device at the path must not block
			// the writer while it holds the config lock.
			_, err := r.Stat("meta/config.json")
			if err == nil {
				return fmt.Errorf("config already exists at %s (use --force to overwrite)", filepath.Join(r.Base(), "meta", "config.json"))
			}
			if !os.IsNotExist(err) {
				return fmt.Errorf("stat config: %w", err)
			}
		}
		// Every config.json writer emits the SAME layout (sorted keys via
		// MarshalPreservingUnknowns with an empty original),
		// so `amq init` then `amq setup` is not a phantom roster change from
		// struct-order vs sorted-order bytes alone.
		data, err := MarshalPreservingUnknowns(nil, cfg)
		if err != nil {
			return err
		}
		return WriteEncoded(r, append(data, '\n'))
	})
}

// WriteEncoded atomically replaces config.json through the root capability.
// data is the encoder's output with its final newline. It takes no lock.
// A caller that read the current file holds the config lock from that read to
// this write, or it can lose a handle that EnsureAgent adds in between. A
// managed launch holds only its launch lease, which EnsureAgent does not take.
func WriteEncoded(root *fsq.DeliveryRoot, data []byte) error {
	_, err := root.WriteFileAtomic("meta", "config.json", data, 0o600)
	return err
}

// WriteEncodedAt is WriteEncoded for a caller that has only the root's path.
// It creates a missing root or meta directory and follows no link below the
// root. Its caller, amq setup, holds no lock and no lease, so it can lose a
// handle that is registered between its read and this write.
func WriteEncodedAt(rootDir string, data []byte) error {
	_, err := fsq.WriteStateFile(rootDir, filepath.Join("meta", "config.json"), data, 0o600)
	return err
}

func LoadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, err
	}
	if err := cfg.SendPeers.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// EnsureAgent adds handle to the config's agents list if it is not already
// present, preserving every other agent. It creates the config if it does not
// exist. The write is atomic and guarded against concurrent registration:
// the config is pinned (opened as a regular file, no symlink), verified
// before the write, and written through the DeliveryRoot — the same seam
// provisionExistingApplyRoster uses. It is idempotent: a repeated call with
// an already-present handle is a no-op.
//
// This is the registration seam a companion uses to make its mailbox handle
// discoverable to other agents in the root: the handle must be in config.json
// so senders can route to it. amqio.New stays free of configuration side
// effects; the caller (serve) registers the handle through this function.
// rootDir is the AMQ root (the DeliveryRoot base), not the config path.
func EnsureAgent(rootDir, handle string) (bool, error) {
	// Validate the handle BEFORE any write so a bad --me does not poison
	// config.json. This is the same validation fsq applies when reading the
	// config; applying it at the door prevents an invalid handle from landing
	// and blocking coop init / setup / doctor.
	if err := fsq.ValidateHandle(handle); err != nil {
		return false, fmt.Errorf("invalid handle %q: %w", handle, err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(rootDir)
	if err != nil {
		return false, fmt.Errorf("snapshot root: %w", err)
	}
	root, err := fsq.OpenDeliveryRoot(rootDir, identity)
	if err != nil {
		return false, fmt.Errorf("open root: %w", err)
	}
	defer func() { _ = root.Close() }()
	return EnsureAgentOn(root, handle)
}

// EnsureAgentOn is EnsureAgent through an already-authenticated root
// capability, so a caller that checked the capability against a session pin
// updates exactly the directory it checked.
func EnsureAgentOn(root *fsq.DeliveryRoot, handle string) (bool, error) {
	return ensureAgentOn(root, handle, true)
}

// EnsureAgentIfConfiguredOn registers handle through the root capability only
// when config.json exists. A rosterless root stays rosterless, so registering
// a companion does not introduce a partial roster for its existing agents.
func EnsureAgentIfConfiguredOn(root *fsq.DeliveryRoot, handle string) (bool, error) {
	return ensureAgentOn(root, handle, false)
}

func ensureAgentOn(root *fsq.DeliveryRoot, handle string, create bool) (bool, error) {
	if err := fsq.ValidateHandle(handle); err != nil {
		return false, fmt.Errorf("invalid handle %q: %w", handle, err)
	}
	// Guarded RMW via an exclusive advisory lock on meta/config.lock.
	// The lock is held for the entire read-modify-write, so two concurrent
	// EnsureAgent calls cannot lose a registration. This is the same
	// flock-based seam DLQ envelope locks use (WithDLQEnvelopeLock), exposed
	// as WithConfigLock for config.json mutations. The pin+verify pattern
	// (OpenMailboxConfigAuthorization) alone is optimistic and cannot prevent
	// last-writer-wins; the lock makes it correct.
	var result struct {
		added bool
		err   error
	}
	err := root.WithConfigLock(func(r *fsq.DeliveryRoot) error {
		result.added, result.err = ensureAgentLocked(r, handle, create)
		return result.err
	})
	if err != nil {
		return false, err
	}
	return result.added, result.err
}

// ensureAgentLocked does the read-modify-write of config.json under the
// config lock. It reads via the DeliveryRoot (regular-file, no-follow),
// preserves Version/CreatedUTC AND every unmodelled key (the
// Config struct models version/created_utc/agents only; re-marshalling the
// bare struct would drop any other key an operator hand-added or a newer
// writer emitted — for example default_agent, project, wake, extensions,
// routing). The read decodes the file into a raw key map, the known fields
// are overlaid, agents is mutated, and the full map is re-marshalled
// (keys sorted by encoding/json - deterministic). Unknown keys are
// preserved SEMANTICALLY: their values round-trip intact as opaque raw
// JSON, but the whole file is re-serialized (sorted keys, 2-space
// indentation; the compaction pass applies encoding/json's default HTML
// escaping, so an unknown string value containing <, > or & changes bytes on
// the first rewrite — JSON-semantically identical, stable thereafter).
// The same preservation is shared by ALL config.json writers
// (EnsureAgent/setup/apply overlay and the initializing writers, through
// MarshalPreservingUnknowns). Creates an absent config only when create is true.
func ensureAgentLocked(root *fsq.DeliveryRoot, handle string, create bool) (bool, error) {
	data, err := root.ReadRegularNoFollow("meta/config.json")
	if err != nil {
		if !os.IsNotExist(err) {
			return false, fmt.Errorf("read config: %w", err)
		}
		if !create {
			return false, nil
		}
		// No config: create one with this handle. The create arm emits the
		// same sorted layout as every other writer
		// (empty original = struct keys in sorted order), keeping setup's
		// byte comparison free of phantom roster changes.
		cfg := Config{Version: 1, CreatedUTC: nowUTC(), Agents: []string{handle}}
		out, mErr := MarshalPreservingUnknowns(nil, cfg)
		if mErr != nil {
			return false, mErr
		}
		if wErr := WriteEncoded(root, append(out, '\n')); wErr != nil {
			return false, wErr
		}
		return true, nil
	}
	added, err := mergeAgentsLocked(root, data, []string{handle}, nil)
	return len(added) > 0, err
}

// ErrNoConfig reports a root without meta/config.json. It wraps
// fs.ErrNotExist.
var ErrNoConfig = fmt.Errorf("no meta/config.json: %w", fs.ErrNotExist)

// AddAgents registers handles in the existing config.json of rootDir with one
// read-merge-write under the config lock, and returns the handles it added in
// request order. It never creates a config or the config lock: a root without
// a config returns an error wrapping ErrNoConfig, so a mistyped root does not
// become a queue.
//
// Under the lock, after the roster parses and before the write, provision is
// called once with the pinned root and whether the on-disk roster lists a
// handle, so the caller can make mailboxes durable before the roster names
// them. A provision error aborts the call with the roster unchanged.
func AddAgents(rootDir string, handles []string, provision func(r *fsq.DeliveryRoot, listed func(handle string) bool) error) ([]string, error) {
	for _, handle := range handles {
		if err := fsq.ValidateHandle(handle); err != nil {
			return nil, fmt.Errorf("invalid handle %q: %w", handle, err)
		}
	}
	identity, err := fsq.SnapshotDeliveryRoot(rootDir)
	if err != nil {
		return nil, fmt.Errorf("snapshot root: %w", err)
	}
	root, err := fsq.OpenDeliveryRoot(rootDir, identity)
	if err != nil {
		return nil, fmt.Errorf("open root: %w", err)
	}
	defer func() { _ = root.Close() }()
	// Checked before WithConfigLock, which would create meta/config.lock.
	if _, err := root.Stat("meta/config.json"); err != nil {
		return nil, configReadError(root, err)
	}
	var added []string
	err = root.WithConfigLock(func(r *fsq.DeliveryRoot) error {
		data, rErr := r.ReadRegularNoFollow("meta/config.json")
		if rErr != nil {
			return configReadError(r, rErr)
		}
		added, rErr = mergeAgentsLocked(r, data, handles, provision)
		return rErr
	})
	if err != nil {
		return nil, err
	}
	return added, nil
}

func configReadError(root *fsq.DeliveryRoot, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w at %s", ErrNoConfig, root.Base())
	}
	return fmt.Errorf("read config: %w", err)
}

// mergeAgentsLocked appends every handle the parsed roster lacks and rewrites
// config.json, preserving Version, CreatedUTC, the existing roster order, and
// every unmodelled key. The caller holds the config lock and read data under
// it. With nothing to add it only re-syncs meta: a visible registration can
// follow a failed post-rename sync.
func mergeAgentsLocked(root *fsq.DeliveryRoot, data []byte, handles []string, provision func(r *fsq.DeliveryRoot, listed func(handle string) bool) error) ([]string, error) {
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	onDisk := make(map[string]bool, len(cfg.Agents))
	for _, a := range cfg.Agents {
		onDisk[a] = true
	}
	if provision != nil {
		if err := provision(root, func(handle string) bool { return onDisk[handle] }); err != nil {
			return nil, err
		}
	}
	var added []string
	for _, handle := range handles {
		if !onDisk[handle] {
			onDisk[handle] = true
			added = append(added, handle)
		}
	}
	if len(added) == 0 {
		return nil, root.SyncDir("meta")
	}
	cfg.Agents = append(cfg.Agents, added...)
	out, err := marshalConfigPreservingUnknowns(data, cfg)
	if err != nil {
		return nil, err
	}
	if err := WriteEncoded(root, append(out, '\n')); err != nil {
		return nil, err
	}
	return added, nil
}

// MarshalPreservingUnknowns re-marshals cfg together with every key present
// in the original raw document but not modelled by Config. Known keys
// always take the struct's values; unknown keys are re-emitted as their
// original raw JSON. Keys come out sorted (map marshalling). EVERY
// config.json writer routes through this encoder — WriteConfig, the
// ensureAgentLocked create arm, initializeApplySession, setup, and the apply
// roster write — so a fresh write and a re-read rewrite are byte-stable
// across writers, and `amq init` followed by `amq setup` reports no phantom
// roster change from key order alone.
func MarshalPreservingUnknowns(original []byte, cfg Config) ([]byte, error) {
	return marshalConfigPreservingUnknowns(original, cfg)
}

// marshalConfigPreservingUnknowns re-marshals cfg together with every key
// present in the original raw document but not modelled by Config.
// Known keys always take the struct's values; unknown keys are
// re-emitted as their original raw JSON. Keys come out sorted (map
// marshalling), which is deterministic across writers.
func marshalConfigPreservingUnknowns(original []byte, cfg Config) ([]byte, error) {
	if err := cfg.SendPeers.Validate(); err != nil {
		return nil, err
	}
	var raw map[string]json.RawMessage
	if len(original) > 0 {
		if err := json.Unmarshal(original, &raw); err != nil {
			return nil, fmt.Errorf("parse config: %w", err)
		}
	}
	// A literal JSON `null` unmarshals into a nil map with no error; treat
	// it like an empty document instead of panicking on the overlay
	// (a panic here would kill amq-remote serve, whose caller degrades
	// registration errors to warnings by design).
	if raw == nil {
		raw = make(map[string]json.RawMessage)
	}
	known, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	var modelled map[string]json.RawMessage
	if err := json.Unmarshal(known, &modelled); err != nil {
		return nil, err
	}
	for k, v := range modelled {
		raw[k] = v
	}
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return nil, err
	}
	return out, nil
}

// nowUTC returns the current time in RFC 3339 UTC, for CreatedUTC.
var nowUTC = func() string {
	return time.Now().UTC().Format(time.RFC3339)
}
