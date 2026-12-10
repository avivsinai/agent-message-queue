package actiongate

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxSummary = 192

// Redactions run before the display limit, so a long credential cannot hide
// part of itself in a truncated prefix. Exact fingerprints use the raw input;
// these expressions affect only persisted summaries and audit records.
var summaryRedactions = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/@\s]+@`), `${1}***@`},
	{regexp.MustCompile(`(?i)(-H(?:=|\s+)|--header(?:=|\s+))(['"]?)Authorization:\s*([^'"]*)(['"]?)`), `${1}${2}Authorization: ***${4}`},
	{regexp.MustCompile(`(?i)(--(?:password|token)(?:=|\s+))('[^']*'|"[^"]*"|[^\s]+)`), `${1}***`},
	{regexp.MustCompile(`(?i)\b(GH_TOKEN|GITHUB_TOKEN)=('[^']*'|"[^"]*"|[^\s]+)`), `${1}=***`},
}

// boundedSummary keeps an action target on one printable UTF-8 line. It is a
// display and audit summary, not the authorization input; the exact raw input
// is represented by the validated fingerprint while this summary is cleaned.
func boundedSummary(value string) string {
	for _, redaction := range summaryRedactions {
		value = redaction.pattern.ReplaceAllString(value, redaction.replacement)
	}
	value = strings.ToValidUTF8(value, "�")
	var b strings.Builder
	for _, r := range value {
		if b.Len() >= maxSummary-4 {
			b.WriteString("…")
			break
		}
		if unicode.IsControl(r) {
			r = '�'
		}
		b.WriteRune(r)
	}
	return b.String()
}

func validSummary(value string) bool {
	return value == boundedSummary(value) && utf8.RuneCountInString(value) <= maxSummary
}
