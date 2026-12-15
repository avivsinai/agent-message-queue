package permlearn

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxAutoAllowShapeBytes = 200
	maxAutoAllowRuleBytes  = 1024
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
	if tool == "" || len(tool) > 64 || len(project) > 80 || !utf8.ValidString(shape+tool+project) {
		return "", fmt.Errorf("permission pattern cannot make a bounded auto-mode rule")
	}
	location := "the " + project + " project"
	if project == "" {
		location = "this project"
	}
	shape = strings.ReplaceAll(shape, "`", "\\`")
	return "Running " + tool + " with exactly `" + shape + "` in " + location +
		" is allowed: the owner approved this exact action.", nil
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
