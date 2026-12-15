package permlearn

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const maxSettingsRegistryBytes = 4 << 20

// SettingsRuleRegistry is the owner-side, cross-queue ownership ledger for
// exact rules in final settings files. It never authorizes a settings write.
type SettingsRuleRegistry struct {
	root *fsq.DeliveryRoot
}

type settingsRuleEntry struct {
	SettingsPath string          `json:"settings_path"`
	Rule         string          `json:"rule"`
	Added        bool            `json:"added"`
	References   map[string]bool `json:"references"`
	Pending      map[string]bool `json:"pending,omitempty"`
}

type settingsRuleState struct {
	Version int                           `json:"version"`
	Rules   map[string]*settingsRuleEntry `json:"rules"`
}

// OpenSettingsRuleRegistry opens the shared native AMQ-home registry.
func OpenSettingsRuleRegistry(home string) (*SettingsRuleRegistry, error) {
	root, err := gateconfig.OpenNativeRoot(amqhome.Under(home))
	if err != nil {
		return nil, err
	}
	return &SettingsRuleRegistry{root: root}, nil
}

func (r *SettingsRuleRegistry) Close() error {
	if r == nil || r.root == nil {
		return nil
	}
	return r.root.Close()
}

// SettingsRuleReference distinguishes the same pattern in different queue roots.
func SettingsRuleReference(root *fsq.DeliveryRoot, key PatternKey) string {
	digest := sha256.Sum256([]byte("amq-permlearn-settings-ref-v1\x00" + filepath.Clean(root.Base()) + "\x00" + string(key)))
	return hex.EncodeToString(digest[:])
}

// SettingsRuleReferenceForStore is the queue-scoped reference for key.
func (s *Store) SettingsRuleReferenceForStore(key PatternKey) string {
	return SettingsRuleReference(s.root, key)
}

func settingsRuleKey(settingsPath, rule string) string {
	digest := sha256.Sum256([]byte("amq-permlearn-settings-rule-v1\x00" + canonicalAutoAllowSettingsPath(settingsPath) + "\x00" + rule))
	return hex.EncodeToString(digest[:])
}

func (r *SettingsRuleRegistry) read() (settingsRuleState, error) {
	state := settingsRuleState{Version: 1, Rules: map[string]*settingsRuleEntry{}}
	file, _, err := r.root.OpenRegularNoFollow("extensions/permlearn/settings-rules.json")
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return settingsRuleState{}, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxSettingsRegistryBytes+1))
	if err != nil {
		return settingsRuleState{}, err
	}
	if len(data) > maxSettingsRegistryBytes {
		return settingsRuleState{}, fmt.Errorf("settings rule registry exceeds size limit")
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return settingsRuleState{}, err
	}
	if state.Version != 1 || state.Rules == nil {
		return settingsRuleState{}, fmt.Errorf("invalid settings rule registry")
	}
	for key, entry := range state.Rules {
		if entry == nil || !ValidAutoAllowFinalSettingsPath(entry.SettingsPath) || !ValidAutoAllowRule(entry.Rule) ||
			entry.References == nil || settingsRuleKey(entry.SettingsPath, entry.Rule) != key {
			return settingsRuleState{}, fmt.Errorf("invalid settings rule registry entry")
		}
	}
	return state, nil
}

func (r *SettingsRuleRegistry) update(apply func(*settingsRuleState) error, write bool) error {
	if r == nil || r.root == nil {
		return fmt.Errorf("settings rule registry is unavailable")
	}
	admission, err := zapgate.Admit(r.root.Base())
	if err != nil {
		return err
	}
	defer admission.Release()
	file, err := r.root.OpenLockFile("extensions/permlearn", "settings-rules.lock", 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	deadline := time.Now().Add(recordLockWait)
	for {
		held, err := lock.TryLock(file)
		if err != nil {
			return err
		}
		if held {
			break
		}
		if !time.Now().Before(deadline) {
			return ErrRecordLockBusy
		}
		time.Sleep(5 * time.Millisecond)
	}
	defer func() { _ = lock.Unlock(file) }()
	state, err := r.read()
	if err != nil {
		return err
	}
	if err := apply(&state); err != nil {
		return err
	}
	if !write {
		return nil
	}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if len(data) > maxSettingsRegistryBytes {
		return fmt.Errorf("settings rule registry exceeds size limit")
	}
	_, err = r.root.WriteFileAtomic("extensions/permlearn", "settings-rules.json", data, 0o600)
	return err
}

func emptySettingsRuleEntry(settingsPath, rule string) *settingsRuleEntry {
	return &settingsRuleEntry{SettingsPath: settingsPath, Rule: rule, References: map[string]bool{}, Pending: map[string]bool{}}
}

// BeginSettingsRuleWrite records intent only. Added remains false until the
// exact settings write has been verified.
func (r *SettingsRuleRegistry) BeginSettingsRuleWrite(settingsPath, rule, reference string) error {
	return r.update(func(state *settingsRuleState) error {
		key := settingsRuleKey(settingsPath, rule)
		entry := state.Rules[key]
		if entry == nil {
			entry = emptySettingsRuleEntry(settingsPath, rule)
			state.Rules[key] = entry
		}
		if entry.Pending == nil {
			entry.Pending = map[string]bool{}
		}
		if !entry.References[reference] {
			entry.Pending[reference] = true
		}
		return nil
	}, true)
}

// FinishSettingsRuleWrite records verified ownership and one live reference.
// added is true only when this call introduced the exact rule.
func (r *SettingsRuleRegistry) FinishSettingsRuleWrite(settingsPath, rule, reference string, added bool) error {
	return r.update(func(state *settingsRuleState) error {
		key := settingsRuleKey(settingsPath, rule)
		entry := state.Rules[key]
		if entry == nil || !entry.Pending[reference] && !entry.References[reference] {
			return fmt.Errorf("settings rule has no write intent")
		}
		entry.Added = entry.Added || added
		entry.References[reference] = true
		delete(entry.Pending, reference)
		return nil
	}, true)
}

// SettingsRuleForgetAction decides from verified cross-queue ownership. Any
// pending or unknown ownership preserves the settings entry.
func (r *SettingsRuleRegistry) SettingsRuleForgetAction(settingsPath, rule, reference string) (bool, AutoAllowForgetReason, error) {
	var remove bool
	reason := AutoAllowForgetPreexisting
	err := r.update(func(state *settingsRuleState) error {
		entry := state.Rules[settingsRuleKey(settingsPath, rule)]
		if entry == nil || len(entry.Pending) > 0 {
			reason = AutoAllowForgetPreexisting
			return nil
		}
		if len(entry.References) > 1 {
			reason = AutoAllowForgetShared
			return nil
		}
		if !entry.References[reference] {
			reason = AutoAllowForgetPreexisting
			return nil
		}
		if entry.Added {
			remove = true
			reason = AutoAllowForgetNone
		}
		return nil
	}, false)
	return remove, reason, err
}

// CommitSettingsRuleForget removes only the caller's reference after the
// settings operation. It never changes settings ownership into a verified add.
func (r *SettingsRuleRegistry) CommitSettingsRuleForget(settingsPath, rule, reference string) error {
	return r.update(func(state *settingsRuleState) error {
		key := settingsRuleKey(settingsPath, rule)
		entry := state.Rules[key]
		if entry == nil {
			return nil
		}
		delete(entry.References, reference)
		delete(entry.Pending, reference)
		if len(entry.References) == 0 && len(entry.Pending) == 0 {
			delete(state.Rules, key)
		}
		return nil
	}, true)
}
