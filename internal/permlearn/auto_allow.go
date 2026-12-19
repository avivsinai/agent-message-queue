package permlearn

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	maxAutoAllowShapeBytes        = 200
	maxAutoAllowRuleBytes         = 1024
	maxAutoAllowSettingsPathBytes = 512
)

var autoAllowToolName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// AutoAllowForgottenMessage tells the owner the terminal answer for a forgotten rule.
const AutoAllowForgottenMessage = "permission rule was forgotten; choose Keep blocked"

// ErrAutoAllowForgotten refuses an apply after the rule was forgotten.
var ErrAutoAllowForgotten = errors.New(AutoAllowForgottenMessage)

// AutoAllowRule returns the exact prose shown in the owner question and, after
// a verified allow answer, inserted into autoMode.allow. Part is the stored,
// structurally masked command shape and ProjectRoot is the canonical full path;
// raw tool input is never reconstructed. ActionExact is required when Shape is
// empty. With Shape set, structural equality between Shape and Part determines
// exactness; the risk-class gate excludes interpreters whose shape is not the action.
func AutoAllowRule(event Event) (string, error) {
	projectRoot := event.ProjectRoot
	raw := event.Part + event.Shape + event.Tool + projectRoot
	if !utf8.ValidString(raw) || strings.IndexFunc(raw, unsafeAutoAllowWriteRune) >= 0 {
		return "", fmt.Errorf("permission pattern cannot make a bounded auto-mode rule")
	}
	shape := autoAllowText(event.Part)
	if shape == "" || len(shape) > maxAutoAllowShapeBytes || strings.ContainsAny(shape, "*?") ||
		event.Shape != "" && autoAllowText(event.Shape) != shape || event.Shape == "" && !event.ActionExact {
		return "", fmt.Errorf("permission pattern cannot make a bounded auto-mode rule")
	}
	tool := autoAllowText(event.Tool)
	if !autoAllowToolName.MatchString(tool) || !filepath.IsAbs(projectRoot) || filepath.Clean(projectRoot) != projectRoot {
		return "", fmt.Errorf("permission pattern cannot make a bounded auto-mode rule")
	}
	shape = strings.ReplaceAll(shape, "`", "\\`")
	projectRoot = strings.ReplaceAll(projectRoot, "`", "\\`")
	rule := "Running " + tool + " with exactly `" + shape + "` in project `" + projectRoot + "`" +
		" is allowed: the owner approved this exact action."
	if !ValidAutoAllowWriteRule(rule) {
		return "", fmt.Errorf("permission pattern cannot make a bounded auto-mode rule")
	}
	return rule, nil
}

// ValidAutoAllowSettingsPath is the only accepted stored user-settings shape.
// The delivered-question digest provides the binding to the owner-visible path.
func ValidAutoAllowSettingsPath(path string) bool {
	return ValidAutoAllowFinalSettingsPath(path) && filepath.Base(path) == "settings.json"
}

// ValidAutoAllowFinalSettingsPath accepts a verified symlink target while
// keeping the complete signed consent text below the phone's option-list cap.
func ValidAutoAllowFinalSettingsPath(path string) bool {
	return len(path) <= maxAutoAllowSettingsPathBytes && filepath.IsAbs(path) && filepath.Clean(path) == path &&
		strings.IndexFunc(path, unsafeAutoAllowRune) < 0 && utf8.ValidString(path)
}

// ValidAutoAllowQuestionSettings binds an optional original settings.json link
// to its final target. Without a link, the stored path must itself be settings.json.
func ValidAutoAllowQuestionSettings(path, via string) bool {
	if via != "" {
		return ValidAutoAllowSettingsPath(via) && ValidAutoAllowFinalSettingsPath(path)
	}
	return ValidAutoAllowSettingsPath(path)
}

// AutoAllowFileIdentity pins an existing final file by device and inode.
// An absent identity permits AMQ to create that exact file after consent.
type AutoAllowFileIdentity struct {
	Exists bool   `json:"exists"`
	Device uint64 `json:"device,omitempty"`
	Inode  uint64 `json:"inode,omitempty"`
}

// AutoAllowSettingsIdentity reads the final target's physical identity.
func AutoAllowSettingsIdentity(path string) (AutoAllowFileIdentity, error) {
	version, stable, err := fsq.StatVersion(path, time.Now())
	if err != nil {
		return AutoAllowFileIdentity{}, err
	}
	_, statErr := os.Stat(path)
	exists := statErr == nil
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return AutoAllowFileIdentity{}, statErr
	}
	fields := version.Fields()
	if fields.Exists != exists || !stable && !exists {
		return AutoAllowFileIdentity{}, fmt.Errorf("settings file identity is unavailable on this platform")
	}
	identity := AutoAllowFileIdentity{Exists: exists}
	if exists {
		identity.Device, identity.Inode = *fields.Device, *fields.Inode
	}
	return identity, nil
}

// Digest binds the physical identity into the delivered question without
// exposing platform-specific metadata on the phone.
func (i AutoAllowFileIdentity) Digest() string {
	data, _ := json.Marshal(i)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

// ValidAutoAllowRule reports whether rule is bounded single-line prose.
func ValidAutoAllowRule(rule string) bool {
	return rule != "" && len(rule) <= maxAutoAllowRuleBytes && utf8.ValidString(rule) &&
		strings.TrimSpace(rule) == rule && strings.IndexFunc(rule, unsafeAutoAllowRune) < 0
}

// ValidAutoAllowWriteRule is stricter than the stored-question reader. Legacy
// records remain readable, but no control or format character enters a new write.
func ValidAutoAllowWriteRule(rule string) bool {
	return ValidAutoAllowRule(rule) && strings.IndexFunc(rule, unsafeAutoAllowWriteRune) < 0
}

func unsafeAutoAllowRune(r rune) bool {
	return format.IsControl(r) || format.IsBidiControl(r)
}

func unsafeAutoAllowWriteRune(r rune) bool {
	return unsafeAutoAllowRune(r) || unicode.Is(unicode.Cf, r)
}

func autoAllowText(text string) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, text)
	return strings.Join(strings.Fields(text), " ")
}
