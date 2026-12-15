package permlearn

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

const (
	maxAutoAllowShapeBytes        = 200
	maxAutoAllowRuleBytes         = 1024
	maxAutoAllowSettingsPathBytes = 512
)

var autoAllowToolName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// AutoAllowRule returns the exact prose shown in the owner question and, after
// a verified allow answer, inserted into autoMode.allow. Part is the stored,
// structurally masked command shape and ProjectRoot is the canonical full path;
// raw tool input is never reconstructed.
func AutoAllowRule(event Event) (string, error) {
	shape := autoAllowText(event.Part)
	if shape == "" || len(shape) > maxAutoAllowShapeBytes || strings.ContainsAny(shape, "*?") ||
		event.Shape != "" && autoAllowText(event.Shape) != shape || event.Shape == "" && !event.ActionExact {
		return "", fmt.Errorf("permission pattern cannot make a bounded auto-mode rule")
	}
	tool := autoAllowText(event.Tool)
	projectRoot := event.ProjectRoot
	if !autoAllowToolName.MatchString(tool) || !filepath.IsAbs(projectRoot) || filepath.Clean(projectRoot) != projectRoot ||
		strings.IndexFunc(projectRoot, unsafeAutoAllowRune) >= 0 || !utf8.ValidString(shape+tool+projectRoot) {
		return "", fmt.Errorf("permission pattern cannot make a bounded auto-mode rule")
	}
	shape = strings.ReplaceAll(shape, "`", "\\`")
	projectRoot = strings.ReplaceAll(projectRoot, "`", "\\`")
	rule := "Running " + tool + " with exactly `" + shape + "` in project `" + projectRoot + "`" +
		" is allowed: the owner approved this exact action."
	if !ValidAutoAllowRule(rule) {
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

func canonicalAutoAllowSettingsPath(path string) string {
	path = filepath.Clean(path)
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(dir, filepath.Base(path))
	}
	return path
}

// ValidAutoAllowRule reports whether rule is bounded single-line prose.
func ValidAutoAllowRule(rule string) bool {
	return rule != "" && len(rule) <= maxAutoAllowRuleBytes && utf8.ValidString(rule) &&
		strings.TrimSpace(rule) == rule && strings.IndexFunc(rule, unsafeAutoAllowRune) < 0
}

func unsafeAutoAllowRune(r rune) bool {
	return format.IsControl(r) || format.IsBidiControl(r)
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
