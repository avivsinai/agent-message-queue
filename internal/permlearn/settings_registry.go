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

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const (
	maxSettingsRegistryBytes       = 4 << 20
	maxSettingsIdentityTransitions = 64
	settingsRegistryFilename       = ".amq-permission-rules.json"
	settingsRegistryLockname       = ".amq-permission-rules.lock"
)

// SettingsRuleRegistry is the owner-side, cross-queue ownership ledger for
// exact rules in final settings files. It never authorizes a settings write.
type SettingsRuleRegistry struct {
	root         *fsq.DeliveryRoot
	settingsPath string
	missing      bool
}

type settingsRuleEntry struct {
	SettingsPath string          `json:"settings_path"`
	Rule         string          `json:"rule"`
	Added        bool            `json:"added"`
	References   map[string]bool `json:"references"`
	Pending      map[string]bool `json:"pending,omitempty"`
	AddIntent    map[string]bool `json:"add_intent,omitempty"`
}

type settingsIdentityReplacement struct {
	From AutoAllowFileIdentity `json:"from"`
	To   AutoAllowFileIdentity `json:"to"`
}

type settingsRuleState struct {
	Version      int                           `json:"version"`
	Rules        map[string]*settingsRuleEntry `json:"rules"`
	Replacements []settingsIdentityReplacement `json:"replacements,omitempty"`
}

// SettingsRuleRegistryPath is the sidecar shared by every HOME and queue that
// uses one final settings file.
func SettingsRuleRegistryPath(settingsPath string) string {
	return filepath.Join(filepath.Dir(settingsPath), settingsRegistryFilename)
}

// OpenSettingsRuleRegistry opens the sidecar beside the final settings file.
func OpenSettingsRuleRegistry(settingsPath string) (*SettingsRuleRegistry, error) {
	if !ValidAutoAllowFinalSettingsPath(settingsPath) {
		return nil, fmt.Errorf("invalid final settings path")
	}
	settingsPath = filepath.Clean(settingsPath)
	root, err := gateconfig.OpenNativeRoot(filepath.Dir(settingsPath))
	if errors.Is(err, fs.ErrNotExist) {
		return &SettingsRuleRegistry{settingsPath: settingsPath, missing: true}, nil
	}
	if err != nil {
		return nil, err
	}
	return &SettingsRuleRegistry{root: root, settingsPath: settingsPath}, nil
}

func (r *SettingsRuleRegistry) checkPath(settingsPath string) error {
	if r == nil || !r.missing && r.root == nil || filepath.Clean(settingsPath) != r.settingsPath {
		return fmt.Errorf("settings rule registry identity mismatch")
	}
	return nil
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
	digest := sha256.Sum256([]byte("amq-permlearn-settings-rule-v1\x00" + filepath.Clean(settingsPath) + "\x00" + rule))
	return hex.EncodeToString(digest[:])
}

func (r *SettingsRuleRegistry) read() (settingsRuleState, error) {
	state := settingsRuleState{Version: 1, Rules: map[string]*settingsRuleEntry{}}
	if r.missing {
		return state, nil
	}
	file, _, err := r.root.OpenRegularNoFollow(settingsRegistryFilename)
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
		if entry == nil || entry.SettingsPath != r.settingsPath || !ValidAutoAllowRule(entry.Rule) ||
			entry.References == nil || settingsRuleKey(entry.SettingsPath, entry.Rule) != key {
			return settingsRuleState{}, fmt.Errorf("invalid settings rule registry entry")
		}
	}
	if len(state.Replacements) > maxSettingsIdentityTransitions {
		return settingsRuleState{}, fmt.Errorf("too many settings identity replacements")
	}
	for _, replacement := range state.Replacements {
		if replacement.From == replacement.To {
			return settingsRuleState{}, fmt.Errorf("invalid settings identity replacement")
		}
	}
	return state, nil
}

func (r *SettingsRuleRegistry) update(apply func(*settingsRuleState) error, write bool) error {
	if r == nil || !r.missing && r.root == nil {
		return fmt.Errorf("settings rule registry is unavailable")
	}
	if r.missing {
		if write {
			return fs.ErrNotExist
		}
		state := settingsRuleState{Version: 1, Rules: map[string]*settingsRuleEntry{}}
		return apply(&state)
	}
	admission, err := zapgate.Admit(r.root.Base())
	if err != nil {
		return err
	}
	defer admission.Release()
	file, err := r.root.OpenLockFile(".", settingsRegistryLockname, 0o600)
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
	if len(state.Rules) == 0 && len(state.Replacements) == 0 {
		err := r.root.Remove(settingsRegistryFilename)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	_, err = r.root.WriteFileAtomic(".", settingsRegistryFilename, data, 0o600)
	return err
}

func emptySettingsRuleEntry(settingsPath, rule string) *settingsRuleEntry {
	return &settingsRuleEntry{SettingsPath: settingsPath, Rule: rule, References: map[string]bool{}, Pending: map[string]bool{}}
}

// RecordSettingsIdentityReplacement records one AMQ atomic replacement while
// the caller holds the final settings lock. It does not establish rule ownership.
func RecordSettingsIdentityReplacement(settingsPath string, from, to AutoAllowFileIdentity) error {
	if from == to {
		return nil
	}
	registry, err := OpenSettingsRuleRegistry(settingsPath)
	if err != nil {
		return err
	}
	defer func() { _ = registry.Close() }()
	return registry.update(func(state *settingsRuleState) error {
		for _, replacement := range state.Replacements {
			if replacement.From == from && replacement.To == to {
				return nil
			}
		}
		state.Replacements = append(state.Replacements, settingsIdentityReplacement{From: from, To: to})
		if len(state.Replacements) > maxSettingsIdentityTransitions {
			state.Replacements = append([]settingsIdentityReplacement(nil), state.Replacements[len(state.Replacements)-maxSettingsIdentityTransitions:]...)
		}
		return nil
	}, true)
}

// SettingsIdentityReplacementAccepted reports whether AMQ recorded a chain
// from the consented identity to the current identity in this settings lock domain.
func SettingsIdentityReplacementAccepted(settingsPath string, pinned, current AutoAllowFileIdentity) (bool, error) {
	registry, err := OpenSettingsRuleRegistry(settingsPath)
	if err != nil {
		return false, err
	}
	defer func() { _ = registry.Close() }()
	accepted := false
	err = registry.update(func(state *settingsRuleState) error {
		frontier := []AutoAllowFileIdentity{pinned}
		seen := map[AutoAllowFileIdentity]bool{pinned: true}
		for len(frontier) > 0 && !accepted {
			next := frontier[0]
			frontier = frontier[1:]
			for _, replacement := range state.Replacements {
				if replacement.From != next || seen[replacement.To] {
					continue
				}
				if replacement.To == current {
					accepted = true
					break
				}
				seen[replacement.To] = true
				frontier = append(frontier, replacement.To)
			}
		}
		return nil
	}, false)
	return accepted, err
}

// BeginSettingsRuleWrite records intent only. Added remains false until the
// exact settings write has been verified.
func (r *SettingsRuleRegistry) BeginSettingsRuleWrite(settingsPath, rule, reference string, added bool, authorize ...func() (time.Time, error)) error {
	if err := r.checkPath(settingsPath); err != nil {
		return err
	}
	return r.update(func(state *settingsRuleState) error {
		if len(authorize) > 0 && authorize[0] != nil {
			if _, err := authorize[0](); err != nil {
				return err
			}
		}
		key := settingsRuleKey(settingsPath, rule)
		entry := state.Rules[key]
		if entry == nil {
			entry = emptySettingsRuleEntry(settingsPath, rule)
			state.Rules[key] = entry
		}
		if entry.Pending == nil {
			entry.Pending = map[string]bool{}
		}
		if entry.AddIntent == nil {
			entry.AddIntent = map[string]bool{}
		}
		if !entry.References[reference] {
			entry.Pending[reference] = true
			entry.AddIntent[reference] = entry.AddIntent[reference] || added
		}
		return nil
	}, true)
}

// FinishSettingsRuleWrite records verified ownership and one live reference.
// added is true only when this call introduced the exact rule.
func (r *SettingsRuleRegistry) FinishSettingsRuleWrite(settingsPath, rule, reference string, added bool, authorize ...func() (time.Time, error)) error {
	if err := r.checkPath(settingsPath); err != nil {
		return err
	}
	return r.update(func(state *settingsRuleState) error {
		if len(authorize) > 0 && authorize[0] != nil {
			if _, err := authorize[0](); err != nil {
				return err
			}
		}
		key := settingsRuleKey(settingsPath, rule)
		entry := state.Rules[key]
		if entry == nil || !entry.Pending[reference] && !entry.References[reference] {
			return fmt.Errorf("settings rule has no write intent")
		}
		entry.Added = entry.Added || added || entry.AddIntent[reference]
		entry.References[reference] = true
		delete(entry.Pending, reference)
		delete(entry.AddIntent, reference)
		return nil
	}, true)
}

// SettingsRuleForgetAction decides from verified cross-queue ownership. Any
// pending or unknown ownership preserves the settings entry.
func (r *SettingsRuleRegistry) SettingsRuleForgetAction(settingsPath, rule, reference string) (bool, AutoAllowForgetReason, error) {
	if err := r.checkPath(settingsPath); err != nil {
		return false, AutoAllowForgetPreexisting, err
	}
	if r.missing {
		return false, AutoAllowForgetNone, nil
	}
	var remove bool
	reason := AutoAllowForgetUncertain
	err := r.update(func(state *settingsRuleState) error {
		entry := state.Rules[settingsRuleKey(settingsPath, rule)]
		if entry == nil || len(entry.Pending) > 0 {
			reason = AutoAllowForgetUncertain
			return nil
		}
		if len(entry.References) > 1 {
			reason = AutoAllowForgetShared
			return nil
		}
		if !entry.References[reference] {
			reason = AutoAllowForgetUncertain
			return nil
		}
		if !entry.Added {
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
	if err := r.checkPath(settingsPath); err != nil {
		return err
	}
	if r.missing {
		return nil
	}
	return r.update(func(state *settingsRuleState) error {
		key := settingsRuleKey(settingsPath, rule)
		entry := state.Rules[key]
		if entry == nil {
			return nil
		}
		delete(entry.References, reference)
		delete(entry.Pending, reference)
		delete(entry.AddIntent, reference)
		if len(entry.References) == 0 && len(entry.Pending) == 0 {
			delete(state.Rules, key)
		}
		return nil
	}, true)
}
