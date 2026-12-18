package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
)

const (
	maxAutoModeSettingsBytes = 1 << 20
	autoModeWriteAttempts    = 3
)

// AutoModeSettingsPath returns the documented user settings path. A relative
// CLAUDE_CONFIG_DIR is refused so it cannot redirect an owner write into a
// repository or another working-directory file.
func AutoModeSettingsPath(home string) (string, error) {
	path, _, err := AutoModeSettingsLocation(home)
	return path, err
}

// AutoModeSettingsLocation returns the final target and the original
// settings.json link when different. Publication binds both to the question.
func AutoModeSettingsLocation(home string) (path, via string, err error) {
	return autoModeSettingsLocation(filepath.Clean(SettingsPath(home)))
}

func autoModeSettingsLocation(original string) (path, via string, err error) {
	original = filepath.Clean(original)
	if !permlearn.ValidAutoAllowSettingsPath(original) {
		return "", "", fmt.Errorf("settings path must resolve to a clean absolute settings.json path for auto-mode writes")
	}
	path, err = resolveAutoModeSettingsFinal(original)
	if err != nil || !permlearn.ValidAutoAllowFinalSettingsPath(path) {
		return "", "", fmt.Errorf("settings path must resolve to one bounded final settings file")
	}
	if path != original {
		via = original
	}
	return path, via, nil
}

func resolveAutoModeSettingsFinal(path string) (string, error) {
	absolute := filepath.Clean(path)
	resolved, err := filepath.EvalSymlinks(absolute)
	if err == nil {
		return filepath.Clean(resolved), nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if _, linkErr := os.Lstat(absolute); linkErr == nil {
		return "", fmt.Errorf("settings symlink does not resolve to a file")
	}
	dir, dirErr := filepath.EvalSymlinks(filepath.Dir(absolute))
	if errors.Is(dirErr, fs.ErrNotExist) {
		return absolute, nil
	}
	if dirErr != nil {
		return "", dirErr
	}
	return filepath.Join(dir, filepath.Base(absolute)), nil
}

var errAutoModeSettingsIdentityChanged = errors.New("auto-mode settings file identity changed after consent")

// Test-only race point. Production code never sets this callback.
var autoAllowAfterUnlockForTest func()

// SetAutoAllowAfterUnlockForTest installs the post-unlock race point and
// returns its restore function. Production code never installs this hook.
func SetAutoAllowAfterUnlockForTest(fn func()) (restore func()) {
	previous := autoAllowAfterUnlockForTest
	autoAllowAfterUnlockForTest = fn
	return func() { autoAllowAfterUnlockForTest = previous }
}

// VerifyAutoAllowConsentTarget checks the consented final path and accepts
// only AMQ-recorded atomic identity replacements, including sibling writes.
func VerifyAutoAllowConsentTarget(path, via string, identity *permlearn.AutoAllowFileIdentity) error {
	return verifyAutoModeSettingsIdentity(path, via, identity, false)
}

func verifyAutoModeSettingsIdentity(path, via string, identity *permlearn.AutoAllowFileIdentity, allowCreated bool) error {
	if !permlearn.ValidAutoAllowQuestionSettings(path, via) {
		return fmt.Errorf("invalid auto-mode settings identity")
	}
	original := path
	if via != "" {
		original = via
	}
	resolved, err := resolveAutoModeSettingsFinal(original)
	if err != nil || resolved != filepath.Clean(path) {
		return fmt.Errorf("auto-mode settings target changed after consent")
	}
	if identity != nil {
		current, currentErr := permlearn.AutoAllowSettingsIdentity(path)
		if currentErr != nil {
			return currentErr
		}
		if allowCreated && !identity.Exists && current.Exists {
			return nil
		}
		if current != *identity {
			accepted, acceptedErr := permlearn.SettingsIdentityReplacementAccepted(path, *identity, current)
			if acceptedErr != nil {
				return acceptedErr
			}
			if !accepted {
				return errAutoModeSettingsIdentityChanged
			}
		}
	}
	return nil
}

func readConsentedAutoModeSnapshot(path, via string, identity *permlearn.AutoAllowFileIdentity, allowCreated bool) (autoModeSnapshot, error) {
	if err := verifyAutoModeSettingsIdentity(path, via, identity, allowCreated); err != nil {
		return autoModeSnapshot{}, err
	}
	snapshot, err := readAutoModeSnapshot(path)
	if err != nil {
		return autoModeSnapshot{}, err
	}
	if snapshot.resolved != filepath.Clean(path) {
		return autoModeSnapshot{}, fmt.Errorf("auto-mode settings target changed after consent")
	}
	snapshot.via = via
	snapshot.identity = identity
	return snapshot, nil
}

// AutoAllowStatus describes the user file only. Present does not claim that
// Claude's classifier ran or that a managed rule cannot block the action.
type AutoAllowStatus struct {
	Present bool
}

type autoModeSnapshot struct {
	path     string
	via      string
	identity *permlearn.AutoAllowFileIdentity
	resolved string
	data     []byte
	info     os.FileInfo
	perm     os.FileMode
}

// EnsureAutoAllowAt inserts rule once at the consented target. The callback
// runs before the first write and records whether AMQ introduced the rule.
// Existing lists keep their entries and their $defaults choice intact.
func EnsureAutoAllowAt(path, via string, identity *permlearn.AutoAllowFileIdentity, rule string, beforeWrite func(added bool) error) (added bool, err error) {
	return ensureAutoAllow(path, via, identity, rule, beforeWrite)
}

func ensureAutoAllow(path, via string, identity *permlearn.AutoAllowFileIdentity, rule string, beforeWrite func(added bool) error) (added bool, err error) {
	if !permlearn.ValidAutoAllowWriteRule(rule) {
		return false, fmt.Errorf("invalid auto-mode allow rule")
	}
	if info, err := os.Stat(filepath.Dir(path)); err != nil || !info.IsDir() {
		return false, fmt.Errorf("auto-mode settings directory is unavailable")
	}
	err = hookfile.WithLockWait(path, hookfile.LockWait, func() error {
		for attempt := 0; attempt < autoModeWriteAttempts; attempt++ {
			snapshot, err := readConsentedAutoModeSnapshot(path, via, identity, false)
			if err != nil {
				return err
			}
			edited, present, err := editAutoAllow(snapshot.data, rule, false)
			if err != nil {
				return err
			}
			added = !present
			if beforeWrite != nil {
				if err := beforeWrite(added); err != nil {
					return err
				}
			}
			var committed permlearn.AutoAllowFileIdentity
			if present {
				committed, err = observedAutoModeIdentity(snapshot)
			} else {
				committed, err = writeAutoModeSnapshot(snapshot, edited)
				if errors.Is(err, errAutoModeSettingsChanged) {
					continue
				}
			}
			if err != nil {
				return err
			}
			status, err := autoAllowStatus(edited, rule)
			if err != nil {
				return err
			}
			if !status.Present {
				return fmt.Errorf("auto-mode rule is absent from the committed snapshot")
			}
			if identity != nil {
				*identity = committed
			}
			return nil
		}
		return fmt.Errorf("auto-mode settings changed during every write attempt")
	})
	if autoAllowAfterUnlockForTest != nil {
		autoAllowAfterUnlockForTest()
	}
	return added, err
}

// CommitAutoAllowForgetAt holds the final target's lock through removal,
// verification, and the caller's state commit. It revalidates the consented
// target before registry or file changes.
func CommitAutoAllowForgetAt(path, via string, identity *permlearn.AutoAllowFileIdentity, rule string, shouldRemove func() (bool, error), commit func() error) (removed bool, err error) {
	if !permlearn.ValidAutoAllowRule(rule) {
		return false, fmt.Errorf("invalid auto-mode allow rule")
	}
	if info, err := os.Stat(filepath.Dir(path)); err != nil || !info.IsDir() {
		return false, fmt.Errorf("auto-mode settings directory is unavailable")
	}
	err = hookfile.WithLockWait(path, hookfile.LockWait, func() error {
		if _, err := readConsentedAutoModeSnapshot(path, via, identity, false); err != nil {
			if !errors.Is(err, errAutoModeSettingsIdentityChanged) {
				return err
			}
			snapshot, readErr := readAutoModeSnapshot(path)
			if readErr != nil {
				return err
			}
			status, statusErr := autoAllowStatus(snapshot.data, rule)
			if statusErr != nil {
				return statusErr
			}
			if status.Present {
				return err
			}
			if commit != nil {
				return commit()
			}
			return nil
		}
		remove, err := shouldRemove()
		if err != nil {
			return err
		}
		if !remove {
			if commit != nil {
				return commit()
			}
			return nil
		}
		finish := func() error {
			status, err := VerifyAutoAllowAt(path, via, identity, rule)
			if err != nil {
				return err
			}
			if status.Present {
				return fmt.Errorf("auto-mode rule is still present after removal")
			}
			if commit != nil {
				return commit()
			}
			return nil
		}
		for attempt := 0; attempt < autoModeWriteAttempts; attempt++ {
			snapshot, err := readConsentedAutoModeSnapshot(path, via, identity, false)
			if err != nil {
				return err
			}
			edited, present, err := editAutoAllow(snapshot.data, rule, true)
			if err != nil {
				return err
			}
			if !present {
				return finish()
			}
			committed, err := writeAutoModeSnapshot(snapshot, edited)
			if errors.Is(err, errAutoModeSettingsChanged) {
				continue
			}
			if err != nil {
				return err
			}
			removed = true
			if identity != nil {
				*identity = committed
			}
			return finish()
		}
		return fmt.Errorf("auto-mode settings changed during every write attempt")
	})
	return removed, err
}

// VerifyAutoAllowAt verifies exact rule presence at the consented target.
// It never invokes the classifier.
func VerifyAutoAllowAt(path, via string, identity *permlearn.AutoAllowFileIdentity, rule string) (AutoAllowStatus, error) {
	if !permlearn.ValidAutoAllowRule(rule) {
		return AutoAllowStatus{}, fmt.Errorf("invalid auto-mode allow rule")
	}
	snapshot, err := readConsentedAutoModeSnapshot(path, via, identity, true)
	if err != nil {
		return AutoAllowStatus{}, err
	}
	return autoAllowStatus(snapshot.data, rule)
}

func autoAllowStatus(data []byte, rule string) (AutoAllowStatus, error) {
	_, autoMode, err := parseAutoMode(data)
	if err != nil {
		return AutoAllowStatus{}, err
	}
	status := AutoAllowStatus{}
	if autoMode == nil {
		return status, nil
	}
	allow, ok := autoMode.fields["allow"]
	if !ok {
		return status, nil
	}
	values, err := autoAllowStrings(allow.value)
	if err != nil {
		return AutoAllowStatus{}, err
	}
	matches := 0
	for _, value := range values {
		if value == rule {
			matches++
		}
	}
	if matches > 1 {
		return AutoAllowStatus{}, fmt.Errorf("autoMode.allow contains duplicate exact rules")
	}
	status.Present = matches == 1
	return status, nil
}

func readAutoModeSnapshot(path string) (autoModeSnapshot, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return autoModeSnapshot{}, err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if errors.Is(err, fs.ErrNotExist) {
		if _, linkErr := os.Lstat(absolute); linkErr == nil {
			return autoModeSnapshot{}, fmt.Errorf("settings symlink does not resolve to a file")
		}
		dir, dirErr := filepath.EvalSymlinks(filepath.Dir(absolute))
		if errors.Is(dirErr, fs.ErrNotExist) {
			return autoModeSnapshot{path: absolute, resolved: absolute, data: []byte("{}"), perm: 0o600}, nil
		}
		if dirErr != nil {
			return autoModeSnapshot{}, dirErr
		}
		resolved = filepath.Join(dir, filepath.Base(absolute))
	} else if err != nil {
		return autoModeSnapshot{}, err
	}
	snapshot := autoModeSnapshot{path: absolute, resolved: resolved, perm: 0o600}
	info, err := os.Stat(resolved)
	if errors.Is(err, fs.ErrNotExist) {
		snapshot.data = []byte("{}")
		return snapshot, nil
	}
	if err != nil {
		return autoModeSnapshot{}, err
	}
	if !info.Mode().IsRegular() {
		return autoModeSnapshot{}, fmt.Errorf("settings path is not a regular file")
	}
	data, err := fsq.ReadRegularNoFollowBounded(resolved, maxAutoModeSettingsBytes)
	if err != nil {
		return autoModeSnapshot{}, err
	}
	after, err := os.Stat(resolved)
	if err != nil || !os.SameFile(info, after) {
		return autoModeSnapshot{}, fmt.Errorf("settings file changed while being read")
	}
	snapshot.data, snapshot.info, snapshot.perm = data, info, info.Mode().Perm()
	return snapshot, nil
}

var errAutoModeSettingsChanged = errors.New("auto-mode settings changed before rename")

func observedAutoModeIdentity(snapshot autoModeSnapshot) (permlearn.AutoAllowFileIdentity, error) {
	identity, err := permlearn.AutoAllowSettingsIdentity(snapshot.resolved)
	if err != nil {
		return permlearn.AutoAllowFileIdentity{}, err
	}
	if snapshot.info == nil {
		if identity.Exists {
			return permlearn.AutoAllowFileIdentity{}, errAutoModeSettingsChanged
		}
		return identity, nil
	}
	info, err := os.Stat(snapshot.resolved)
	if err != nil {
		return permlearn.AutoAllowFileIdentity{}, err
	}
	if !identity.Exists || !os.SameFile(snapshot.info, info) {
		return permlearn.AutoAllowFileIdentity{}, errAutoModeSettingsChanged
	}
	return identity, nil
}

// writeAutoModeSnapshot returns the temporary file's identity. The atomic
// rename moves that exact directory entry to the final path under the same lock.
func writeAutoModeSnapshot(snapshot autoModeSnapshot, data []byte) (permlearn.AutoAllowFileIdentity, error) {
	if len(data) > maxAutoModeSettingsBytes {
		return permlearn.AutoAllowFileIdentity{}, fmt.Errorf("auto-mode settings edit exceeds %d bytes", maxAutoModeSettingsBytes)
	}
	if !json.Valid(data) {
		return permlearn.AutoAllowFileIdentity{}, fmt.Errorf("internal error: invalid auto-mode settings edit")
	}
	before, err := permlearn.AutoAllowSettingsIdentity(snapshot.resolved)
	if err != nil {
		return permlearn.AutoAllowFileIdentity{}, err
	}
	var after permlearn.AutoAllowFileIdentity
	_, err = fsq.WriteFileAtomicFollowLinksChecked(filepath.Dir(snapshot.resolved), filepath.Base(snapshot.resolved), data, snapshot.perm, func(tmpPath string) error {
		current, err := readConsentedAutoModeSnapshot(snapshot.path, snapshot.via, snapshot.identity, false)
		if err != nil {
			return err
		}
		if !sameAutoModeSnapshot(snapshot, current) {
			return errAutoModeSettingsChanged
		}
		after, err = permlearn.AutoAllowSettingsIdentity(tmpPath)
		if err != nil {
			return err
		}
		return permlearn.RecordSettingsIdentityReplacement(snapshot.resolved, before, after)
	})
	return after, err
}

func sameAutoModeSnapshot(before, after autoModeSnapshot) bool {
	if before.resolved != after.resolved || !bytes.Equal(before.data, after.data) {
		return false
	}
	if before.info == nil || after.info == nil {
		return before.info == nil && after.info == nil
	}
	return os.SameFile(before.info, after.info)
}

func parseAutoMode(data []byte) (jsonSpan, *jsonSpan, error) {
	if !json.Valid(data) {
		return jsonSpan{}, nil, fmt.Errorf("settings contain invalid JSON")
	}
	root, err := parseJSONSpans(data)
	if err != nil {
		return jsonSpan{}, nil, err
	}
	field, ok := root.fields["autoMode"]
	if !ok {
		return root, nil, nil
	}
	if field.value.kind != '{' {
		return jsonSpan{}, nil, fmt.Errorf("autoMode must be an object")
	}
	if classify, ok := field.value.fields["classifyAllShell"]; ok && classify.value.kind != 't' && classify.value.kind != 'f' {
		return jsonSpan{}, nil, fmt.Errorf("autoMode.classifyAllShell must be a boolean")
	}
	return root, &field.value, nil
}

func autoAllowStrings(node jsonSpan) ([]string, error) {
	if node.kind != '[' {
		return nil, fmt.Errorf("autoMode.allow must be an array")
	}
	values := make([]string, len(node.elements))
	for i, element := range node.elements {
		if element.kind != '"' {
			return nil, fmt.Errorf("autoMode.allow entries must be strings")
		}
		values[i] = element.text
	}
	return values, nil
}

func editAutoAllow(data []byte, rule string, remove bool) ([]byte, bool, error) {
	root, autoMode, err := parseAutoMode(data)
	if err != nil {
		return nil, false, err
	}
	encoded, err := json.Marshal(rule)
	if err != nil {
		return nil, false, err
	}
	if autoMode == nil {
		if remove {
			return data, false, nil
		}
		property := []byte(`"autoMode": {"allow": ["$defaults", ` + string(encoded) + `]}`)
		return insertJSONObjectProperty(data, root, property), false, nil
	}
	allow, ok := autoMode.fields["allow"]
	if !ok {
		if remove {
			return data, false, nil
		}
		property := []byte(`"allow": ["$defaults", ` + string(encoded) + `]`)
		return insertJSONObjectProperty(data, *autoMode, property), false, nil
	}
	values, err := autoAllowStrings(allow.value)
	if err != nil {
		return nil, false, err
	}
	match := -1
	for i, value := range values {
		if value != rule {
			continue
		}
		if match >= 0 {
			return nil, false, fmt.Errorf("autoMode.allow contains duplicate exact rules")
		}
		match = i
	}
	if !remove {
		if match >= 0 {
			return data, true, nil
		}
		return insertJSONArrayElement(data, allow.value, encoded), false, nil
	}
	if match < 0 {
		return data, false, nil
	}
	start, end := allow.value.elements[match].start, allow.value.elements[match].end
	if len(allow.value.elements) > 1 {
		if match < len(allow.value.elements)-1 {
			end = allow.value.elements[match+1].start
		} else {
			start = allow.value.elements[match-1].end
		}
	}
	edited := make([]byte, 0, len(data)-(end-start))
	edited = append(edited, data[:start]...)
	edited = append(edited, data[end:]...)
	return edited, true, nil
}

func insertJSONArrayElement(data []byte, array jsonSpan, encoded []byte) []byte {
	if len(array.elements) == 0 {
		return insertJSONBytes(data, array.end-1, encoded)
	}
	last := array.elements[len(array.elements)-1]
	addition := append([]byte(", "), encoded...)
	if strings.Contains(string(data[last.end:array.end]), "\n") {
		addition = append([]byte(","+jsonLineEnding(data)+jsonLineIndent(data, last.start)), encoded...)
	}
	return insertJSONBytes(data, last.end, addition)
}

func insertJSONObjectProperty(data []byte, object jsonSpan, property []byte) []byte {
	if len(object.ordered) == 0 {
		return insertJSONBytes(data, object.end-1, property)
	}
	last := object.ordered[len(object.ordered)-1]
	addition := append([]byte(", "), property...)
	if strings.Contains(string(data[last.value.end:object.end]), "\n") {
		addition = append([]byte(","+jsonLineEnding(data)+jsonLineIndent(data, last.keyStart)), property...)
	}
	return insertJSONBytes(data, last.value.end, addition)
}

func jsonLineEnding(data []byte) string {
	if bytes.Contains(data, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

func jsonLineIndent(data []byte, offset int) string {
	start := offset
	for start > 0 && data[start-1] != '\n' {
		start--
	}
	end := start
	for end < len(data) && (data[end] == ' ' || data[end] == '\t') {
		end++
	}
	return string(data[start:end])
}

func insertJSONBytes(data []byte, offset int, addition []byte) []byte {
	edited := make([]byte, 0, len(data)+len(addition))
	edited = append(edited, data[:offset]...)
	edited = append(edited, addition...)
	edited = append(edited, data[offset:]...)
	return edited
}
