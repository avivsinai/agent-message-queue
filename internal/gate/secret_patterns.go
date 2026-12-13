package gate

import (
	"regexp"
	"strings"
)

type secretPattern struct {
	pattern     *regexp.Regexp
	replacement string
	kind        string
}

func replaceSecretPatterns(value, marker string, patterns []secretPattern) string {
	for _, item := range patterns {
		replacement := item.replacement
		if replacement == "" {
			replacement = marker
		} else {
			replacement = strings.ReplaceAll(replacement, "$marker", marker)
		}
		value = item.pattern.ReplaceAllString(value, replacement)
	}
	return value
}

const secretJSONName = `(?:authorization|token|secret|password|passwd|pin|api[_-]?key|cookie|private[_-]?key|access[_-]?key|session[_-]?key|[a-z][a-z0-9_-]*[_-](?:token|secret|password|api[_-]?key|authorization|cookie))`

var secretJSONNamePattern = regexp.MustCompile(`(?i)^` + secretJSONName + `$`)
var secretJSONValuePattern = regexp.MustCompile(`(?i)("` + secretJSONName + `"\s*:\s*")(?:\\.|[^"\\])*`)
var secretJSONEscapedValuePattern = regexp.MustCompile(`(?is)(\\"` + secretJSONName + `\\"\s*:\s*\\")(.*?)(\\"(?:\s*(?:,|\}|\])|$)|$)`)
var secretJSONArrayValuePattern = regexp.MustCompile(`(?i)(\\?"` + secretJSONName + `\\?"\s*:\s*)\[[^\]]*(?:\]|$)`)
var secretJSONBareValuePattern = regexp.MustCompile(`(?i)(\\?"` + secretJSONName + `\\?"\s*:\s*)(?:-?[0-9][^,}\s]*|true\b|false\b|null\b)`)

// secretTokenPatterns is shared by the gate and board text redactors and by
// outgoing-body warnings. Callers choose their own replacement marker; capture-aware replacements preserve
// non-secret structure such as an Authorization label or webhook host.
var secretTokenPatterns = []secretPattern{
	{pattern: secretJSONValuePattern, replacement: `${1}$marker`, kind: "JSON secret"},
	{pattern: secretJSONEscapedValuePattern, replacement: `${1}$marker${3}`, kind: "JSON secret"},
	{pattern: secretJSONArrayValuePattern, replacement: `${1}[$marker]`, kind: "JSON secret"},
	{pattern: secretJSONBareValuePattern, replacement: `${1}$marker`, kind: "JSON secret"},
	{pattern: regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|\z)`), kind: "private key"},
	{pattern: regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----|\b(?:AKIA[0-9A-Z]{16}|gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}|xox[abposr]-[A-Za-z0-9-]{10,}|sk-[A-Za-z0-9_-]{20,}|glpat-[A-Za-z0-9_-]{20,}|npm_[A-Za-z0-9]{30,}|AIza[A-Za-z0-9_-]{35})`), kind: "token"},
	{pattern: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]*`), kind: "JWT"},
	{pattern: regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[A-Za-z0-9._~+/=-]{20,}`), kind: "bearer/basic token"},
	{pattern: regexp.MustCompile(`://[^\s/@:]+:[^\s/@]+@`), kind: "URL credential"},
	// SHORTCUT: path-segment secrets are masked only for known webhook hosts;
	// generalize if another webhook host is added.
	{pattern: regexp.MustCompile(`(?i)(https?://hooks\.slack\.com)/services/[^\s"'<>]+`), replacement: `${1}/$marker`, kind: "Slack webhook"},
}

var authorizationHeaderPattern = regexp.MustCompile(`(?i)(Authorization\s*:\s*(?:bearer|basic)\s+)[A-Za-z0-9._~+/=-]+['"]?`)

var secretPatterns = append(append([]secretPattern{{pattern: authorizationHeaderPattern, kind: "authorization header"}}, secretTokenPatterns...),
	secretPattern{pattern: regexp.MustCompile(`(?i)\b(?:authorization|token|secret|password|passwd|api[_-]?key|access[_-]?key|private[_-]?key)\s*[=:]\s*(?:"[^"]*"|'[^']*'|\S+)`), kind: "named value"},
)

// RedactSharedSecrets applies the shared token patterns with marker while
// preserving captured non-secret labels and hosts.
func RedactSharedSecrets(value, marker string) string {
	return replaceSecretPatterns(value, marker, secretPatterns)
}

// FindSharedSecret returns the kind and one-based line of the first match
// from the same shared pattern set used by RedactSharedSecrets.
func FindSharedSecret(value string) (kind string, line int, ok bool) {
	start := -1
	for _, item := range secretPatterns {
		match := item.pattern.FindStringIndex(value)
		if match != nil && (start < 0 || match[0] < start) {
			start, kind = match[0], item.kind
		}
	}
	if start < 0 {
		return "", 0, false
	}
	return kind, strings.Count(value[:start], "\n") + 1, true
}
