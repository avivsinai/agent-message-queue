package gate

import (
	"encoding/json"
	"regexp"
	"strings"
)

type secretPattern struct {
	pattern     *regexp.Regexp
	replacement string
	kind        string
	skip        func(string) bool
}

func findSecretPattern(value string, item secretPattern) []int {
	if item.skip == nil {
		return item.pattern.FindStringIndex(value)
	}
	for offset := 0; offset < len(value); {
		match := item.pattern.FindStringIndex(value[offset:])
		if match == nil {
			return nil
		}
		match[0] += offset
		match[1] += offset
		if !item.skip(value[match[0]:match[1]]) {
			return match
		}
		offset = match[1]
	}
	return nil
}

func replaceSecretPatterns(value, marker string, patterns []secretPattern) string {
	value, _ = redactJSONSecrets(value, marker)
	for _, item := range patterns {
		replacement := item.replacement
		if replacement == "" {
			replacement = marker
		} else {
			replacement = strings.ReplaceAll(replacement, "$marker", marker)
		}
		if item.skip == nil {
			value = item.pattern.ReplaceAllString(value, replacement)
			continue
		}
		value = item.pattern.ReplaceAllStringFunc(value, func(match string) string {
			if item.skip(match) {
				return match
			}
			return item.pattern.ReplaceAllString(match, replacement)
		})
	}
	return value
}

// quotedJSONKeyPattern finds syntax only. secretJSONKey is the single secret
// name predicate for both structured display and command text.
var quotedJSONKeyPattern = regexp.MustCompile(`(?s)(\\?")((?:\\[^"]|[^"\\])+)(\\?")\s*:`)

// SHORTCUT: shell quotes split inside a JSON key are not rejoined; join shell
// words first if that form must be supported.
func redactJSONSecrets(value, marker string) (string, int) {
	var out strings.Builder
	cursor, search, first := 0, 0, -1
	for search < len(value) {
		loc := quotedJSONKeyPattern.FindStringSubmatchIndex(value[search:])
		if loc == nil {
			break
		}
		start := search + loc[0]
		key := value[search+loc[4] : search+loc[5]]
		if value[search+loc[2]:search+loc[3]] != value[search+loc[6]:search+loc[7]] {
			search = search + loc[1]
			continue
		}
		valueStart := search + loc[1]
		for valueStart < len(value) && isJSONSpace(value[valueStart]) {
			valueStart++
		}
		// Structured display has already decoded its map keys. Only this raw
		// command-text path needs JSON string decoding before the shared check.
		escaped := value[start] == '\\'
		if escaped {
			// The shell-quoted form has one more backslash layer.
			key = strings.NewReplacer(`\\`, `\`, `\"`, `"`).Replace(key)
		}
		var decoded string
		if json.Unmarshal([]byte(`"`+key+`"`), &decoded) == nil {
			key = decoded
		}
		if !secretJSONKey(key) {
			search = valueStart
			continue
		}
		end, open, closing, ok := scanJSONSecretValue(value, valueStart, escaped)
		if !ok {
			search = valueStart
			continue
		}
		if first < 0 {
			first = start
		}
		out.WriteString(value[cursor:valueStart])
		out.WriteString(open)
		out.WriteString(marker)
		out.WriteString(closing)
		cursor, search = end, end
	}
	if first < 0 {
		return value, -1
	}
	out.WriteString(value[cursor:])
	return out.String(), first
}

func scanJSONSecretValue(text string, start int, escaped bool) (end int, open, closing string, ok bool) {
	if start >= len(text) {
		return start, "", "", false
	}
	switch {
	case text[start] == '[' || text[start] == '{':
		end = scanJSONComposite(text, start, escaped)
		open = text[start : start+1]
		closing = "]"
		if open == "{" {
			closing = "}"
		}
		return end, open, closing, true
	case escaped && strings.HasPrefix(text[start:], `\"`):
		end, closed := scanJSONString(text, start+2, true)
		open = `\"`
		if closed {
			closing = `\"`
		}
		return end, open, closing, true
	case !escaped && text[start] == '"':
		end, closed := scanJSONString(text, start+1, false)
		open = `"`
		if closed {
			closing = `"`
		}
		return end, open, closing, true
	default:
		end, ok = scanJSONBareValue(text, start)
		return end, "", "", ok
	}
}

// scanJSONString returns the index after the closing quote. In escaped shell
// JSON, \\ is one literal backslash and \" is one quote. jsonEscape tracks the
// JSON layer separately from the shell layer.
func scanJSONString(text string, i int, escaped bool) (int, bool) {
	jsonEscape := false
	for i < len(text) {
		c := text[i]
		if escaped && c == '\\' && i+1 < len(text) && (text[i+1] == '\\' || text[i+1] == '"') {
			quote := text[i+1] == '"'
			i += 2
			switch {
			case jsonEscape:
				jsonEscape = false
			case quote:
				return i, true
			default:
				jsonEscape = true
			}
			continue
		}
		if !escaped && !jsonEscape && c == '"' {
			return i + 1, true
		}
		jsonEscape = !escaped && !jsonEscape && c == '\\'
		i++
	}
	return len(text), false
}

func scanJSONComposite(text string, start int, escaped bool) int {
	stack := make([]byte, 0, 4)
	for i := start; i < len(text); {
		c := text[i]
		if escaped && c == '\\' && i+1 < len(text) && text[i+1] == '"' {
			i, _ = scanJSONString(text, i+2, true)
			continue
		}
		if !escaped && c == '"' {
			i, _ = scanJSONString(text, i+1, false)
			continue
		}
		switch c {
		case '[', '{':
			stack = append(stack, c)
		case ']', '}':
			if len(stack) == 0 || stack[len(stack)-1] == '[' && c != ']' || stack[len(stack)-1] == '{' && c != '}' {
				return len(text)
			}
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				return i + 1
			}
		}
		i++
	}
	return len(text)
}

func scanJSONBareValue(text string, start int) (int, bool) {
	if text[start] == '-' && start+1 < len(text) && text[start+1] >= '0' && text[start+1] <= '9' || text[start] >= '0' && text[start] <= '9' {
		end := start
		for end < len(text) && !isJSONValueDelimiter(text[end]) {
			end++
		}
		return end, true
	}
	for _, literal := range []string{"true", "false", "null"} {
		if strings.HasPrefix(text[start:], literal) {
			end := start + len(literal)
			if end == len(text) || isJSONValueDelimiter(text[end]) {
				return end, true
			}
		}
	}
	return start, false
}

func isJSONSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func isJSONValueDelimiter(c byte) bool {
	return isJSONSpace(c) || c == ',' || c == '}' || c == ']'
}

// secretTokenPatterns is shared by the gate and board text redactors and by
// outgoing-body warnings. Callers choose their own replacement marker; capture-aware replacements preserve
// non-secret structure such as an Authorization label or webhook host.
var secretTokenPatterns = []secretPattern{
	{pattern: regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|\z)`), kind: "private key"},
	{pattern: regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----|\b(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}|xox[abposr]-[A-Za-z0-9-]{10,}|sk-[A-Za-z0-9_-]{20,}|glpat-[A-Za-z0-9_-]{20,}|npm_[A-Za-z0-9]{30,}|AIza[A-Za-z0-9_-]{35})`), kind: "token"},
	{pattern: regexp.MustCompile(`AKIA[0-9A-Z]{16}`), kind: "token"},
	{pattern: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]*`), kind: "JWT"},
	{pattern: regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`), kind: "bearer/basic token", skip: ordinaryAuthorizationProse},
	{pattern: regexp.MustCompile(`://[^\s/@:]+:[^\s/@]+@`), kind: "URL credential"},
	// SHORTCUT: path-segment secrets are masked only for known webhook hosts;
	// generalize if another webhook host is added.
	{pattern: regexp.MustCompile(`(?i)(https?://hooks\.slack\.com)/services/[^\s"'<>]+`), replacement: `${1}/$marker`, kind: "Slack webhook"},
}

// Lowercase pure-letter values keep the 20-character minimum so ordinary
// authorization prose does not become a credential warning.
func ordinaryAuthorizationProse(match string) bool {
	token := match[strings.LastIndexAny(match, " \t\r\n")+1:]
	return len(token) < 20 && token == strings.ToLower(token) && !strings.ContainsAny(token, "0123456789=+/._~-")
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
	_, start := redactJSONSecrets(value, "***")
	if start >= 0 {
		kind = "JSON secret"
	}
	for _, item := range secretPatterns {
		match := findSecretPattern(value, item)
		if match != nil && (start < 0 || match[0] < start) {
			start, kind = match[0], item.kind
		}
	}
	if start < 0 {
		return "", 0, false
	}
	return kind, strings.Count(value[:start], "\n") + 1, true
}
