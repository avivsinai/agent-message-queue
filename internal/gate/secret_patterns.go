package gate

import (
	"regexp"
	"strings"
)

type secretPattern struct {
	pattern     *regexp.Regexp
	replacement string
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

// secretTokenPatterns is shared by the gate and board text redactors. Callers
// choose their own replacement marker; capture-aware replacements preserve
// non-secret structure such as an Authorization label or webhook host.
var secretTokenPatterns = []secretPattern{
	{pattern: regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|\z)`)},
	{pattern: regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----|\b(?:AKIA[0-9A-Z]{16}|gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}|xox[abposr]-[A-Za-z0-9-]{10,}|sk-[A-Za-z0-9_-]{20,}|glpat-[A-Za-z0-9_-]{20,}|npm_[A-Za-z0-9]{30,}|AIza[A-Za-z0-9_-]{35})`)},
	{pattern: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]*`)},
	{pattern: regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[A-Za-z0-9._~+/=-]{20,}`)},
	{pattern: regexp.MustCompile(`://[^\s/@:]+:[^\s/@]+@`)},
	// SHORTCUT: path-segment secrets are masked only for known webhook hosts;
	// generalize if another webhook host is added.
	{pattern: regexp.MustCompile(`(?i)(https?://hooks\.slack\.com)/services/[^\s"'<>]+`), replacement: `${1}/$marker`},
}

var authorizationHeaderPattern = regexp.MustCompile(`(?i)(Authorization\s*:\s*(?:bearer|basic)\s+)[A-Za-z0-9._~+/=-]+['"]?`)

var secretPatterns = append(append([]secretPattern{{pattern: authorizationHeaderPattern}}, secretTokenPatterns...),
	secretPattern{pattern: regexp.MustCompile(`(?i)\b(?:authorization|token|secret|password|passwd|api[_-]?key|access[_-]?key|private[_-]?key)\s*[=:]\s*(?:"[^"]*"|'[^']*'|\S+)`)},
)

// RedactSharedSecrets applies the shared token patterns with marker while
// preserving captured non-secret labels and hosts.
func RedactSharedSecrets(value, marker string) string {
	return replaceSecretPatterns(value, marker, secretPatterns)
}

// ContainsSharedSecrets reports whether the shared patterns match value.
func ContainsSharedSecrets(value string) bool {
	return RedactSharedSecrets(value, "[redacted]") != value
}
