package gate

import "regexp"

// secretPatterns is shared by the gate and board text redactors. Callers
// choose their own replacement marker; the patterns identify credential text.
var secretTokenPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|\z)`),
	regexp.MustCompile(`AKIA[0-9A-Z]{16}|gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}|xox[abposr]-[A-Za-z0-9-]{10,}|-----BEGIN [A-Z ]*PRIVATE KEY-----|sk-[A-Za-z0-9_-]{8,}|AIza[A-Za-z0-9_-]{35}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]*`),
	regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`),
	regexp.MustCompile(`://[^\s/@:]+:[^\s/@]+@`),
	// SHORTCUT: path-segment secrets are masked only for known webhook hosts;
	// generalize if another webhook host is added.
	regexp.MustCompile(`(?i)https?://hooks\.slack\.com/services/[^\s"'<>]+`),
}

var secretPatterns = append(append([]*regexp.Regexp(nil), secretTokenPatterns...),
	regexp.MustCompile(`(?i)\b(?:authorization|token|secret|password|passwd|api[_-]?key|access[_-]?key|private[_-]?key)\s*[=:]\s*(?:"[^"]*"|'[^']*'|\S+)`),
)

// SecretPatterns returns the shared token patterns for another text redactor.
func SecretPatterns() []*regexp.Regexp {
	return append([]*regexp.Regexp(nil), secretPatterns...)
}
