package format

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const findingSummaryMax = 120

// ValidateFindingSummary checks the optional owner-facing summary on a
// reviewed finding. Callers distinguish an absent member from empty text.
func ValidateFindingSummary(summary string) error {
	trimmed := strings.TrimSpace(summary)
	switch {
	case trimmed == "":
		return errors.New("want non-blank plain text")
	case trimmed != summary:
		return errors.New("starts or ends with white space")
	case !utf8.ValidString(summary):
		return errors.New("want valid UTF-8")
	case utf8.RuneCountInString(summary) > findingSummaryMax:
		return fmt.Errorf("longer than %d code points", findingSummaryMax)
	case strings.ContainsFunc(summary, IsControl):
		return errors.New("contains a control character")
	case strings.ContainsFunc(summary, IsBidiControl):
		return errors.New("contains a bidi character")
	case strings.Contains(summary, "`"):
		return errors.New("use plain text, not code markup")
	}
	for _, token := range strings.Fields(summary) {
		token = strings.Trim(token, "([{\"'")
		token = strings.TrimRight(token, ",.;:)]}")
		if isAbsolutePathToken(token) {
			return errors.New("contains an absolute file path")
		}
	}
	return nil
}

func isAbsolutePathToken(token string) bool {
	if len(token) >= 3 && token[1] == ':' && (token[2] == '\\' || token[2] == '/') {
		if token[0] >= 'A' && token[0] <= 'Z' || token[0] >= 'a' && token[0] <= 'z' {
			return true
		}
	}
	return strings.HasPrefix(token, "/") && strings.Contains(token[1:], "/") ||
		strings.HasPrefix(token, "~/") && strings.Contains(token[2:], "/")
}
