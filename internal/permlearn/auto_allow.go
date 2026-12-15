package permlearn

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxAutoAllowShapeBytes = 200
	maxAutoAllowRuleBytes  = 1024
)

var (
	autoAllowToolName    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	autoAllowProjectName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,80}$`)
)

// AutoAllowRule returns the exact prose shown in the owner question and, after
// a verified allow answer, inserted into autoMode.allow. Part is the stored,
// structurally masked command shape; raw tool input is never reconstructed.
func AutoAllowRule(event Event) (string, error) {
	shape := event.Part
	if shape == "" {
		shape = event.Tool
	}
	shape = autoAllowText(shape)
	if shape == "" || len(shape) > maxAutoAllowShapeBytes || strings.ContainsAny(shape, "*?") {
		return "", fmt.Errorf("permission pattern cannot make a bounded auto-mode rule")
	}
	tool := autoAllowText(event.Tool)
	project := autoAllowText(event.Project)
	if !autoAllowToolName.MatchString(tool) || !autoAllowProjectName.MatchString(project) || !utf8.ValidString(shape+tool+project) {
		return "", fmt.Errorf("permission pattern cannot make a bounded auto-mode rule")
	}
	shape = strings.ReplaceAll(shape, "`", "\\`")
	return "Running " + tool + " with exactly `" + shape + "` in the " + project + " project" +
		" is allowed: the owner approved this exact action.", nil
}

// ValidAutoAllowSettingsPath is the only accepted stored user-settings shape.
// The delivered-question digest provides the binding to the owner-visible path.
func ValidAutoAllowSettingsPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && filepath.Base(path) == "settings.json" &&
		strings.IndexFunc(path, unicode.IsControl) < 0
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
	return rule != "" && len(rule) <= maxAutoAllowRuleBytes && utf8.ValidString(rule) && autoAllowText(rule) == rule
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
