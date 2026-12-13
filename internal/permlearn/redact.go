package permlearn

import (
	"regexp"
	"strings"
	"unicode"
)

const (
	excerptLimit = 200
	commandLimit = 120
	fieldLimit   = 160
)

var (
	ansiCSI = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	ansiOSC = regexp.MustCompile(`\x1b\][^\x07]*(?:\x07|\x1b\\)`)

	passValue              = regexp.MustCompile(`(?i)pass:[^\s;&|<>()"']+`)
	secretJSONValuePattern = regexp.MustCompile(`(?i)(\\?"(?:authorization|token|secret|password|passwd|api[_-]?key|cookie|private[_-]?key|access[_-]?key|session[_-]?key|[a-z][a-z0-9]*[_-](?:token|secret|password|api[_-]?key|authorization|cookie))\\?"\s*:\s*)(\\?")(?:\\.|[^"\\])*?(\\?")(\s*[,}])`)
	secretAssignment       = regexp.MustCompile(`(?i)((?:^|[\s"'])(?:-[A-Za-z])?|[^A-Za-z0-9])(authorization|bearer|token|secret|password|passwd|pwd|api[_-]?key|access[_-]?key|access[_-]?token|client[_-]?secret|private[_-]?key|cookie|auth[_-]?token)(\s*[=:]\s*|\s+)((?i:bearer|basic|token|digest)\s+)?("[^"]*"|'[^']*'|[^\s"';&|<>()]+)`)
	secretPatterns         = []*regexp.Regexp{
		regexp.MustCompile(`\b(sk|pk|rk)-[A-Za-z0-9_-]{8,}`),
		regexp.MustCompile(`\b(ghp|gho|ghs|ghu|github_pat|glpat|xox[abposr])[-_][A-Za-z0-9_-]{8,}`),
		regexp.MustCompile(`\bAKIA[0-9A-Z]{12,}`),
		regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]*`),
		regexp.MustCompile(`[A-Za-z0-9+_=-]{32,}`),
	}
	assignmentAnywhere = regexp.MustCompile(`(^|[\s;&|<>()"'=])([A-Za-z_][A-Za-z0-9_]*=)("[^"]*"|'[^']*'|[^\s\-;&|<>()"'][^\s;&|<>()"']*)`)
	gluedAssignment    = regexp.MustCompile(`((?:^|[\s"'])-[A-Za-z])([A-Z_][A-Z0-9_]*=)("[^"]*"|'[^']*'|[^\s\-;&|<>()"'][^\s;&|<>()"']*)`)
	bashAssignment     = regexp.MustCompile(`^(-[A-Za-z])?([A-Za-z_][A-Za-z0-9_]*)([=:])`)
	envAssignment      = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	envAnywhere        = regexp.MustCompile(`(?:^|[^A-Za-z0-9])[A-Z_][A-Z0-9_]*=`)
	urlUserinfo        = regexp.MustCompile(`://[^\s/@:]+:[^\s/@]*@`)
	urlUserOnly        = regexp.MustCompile(`://[^\s/@:]+@`)
	userOption         = regexp.MustCompile(`(^|\s)(-u|--user)(=|\s+)("[^"]*:[^"]*"|'[^']*:[^']*'|[^\s:'"]*:[^\s;&|<>()"']*)`)
	gluedUserOption    = regexp.MustCompile(`(^|\s)-u([^\s:'"]+:[^\s;&|<>()"']*)`)
	secretOption       = regexp.MustCompile(`(?i)(^|\s)(-p|--password|--passwd)(=|\s+)("[^"]*"|'[^']*'|[^\s\-;&|<>()"'][^\s;&|<>()"']*)`)
	gluedPassword      = regexp.MustCompile(`(?i)(^|\s)-p([^\s\-;&|<>()"'][^\s;&|<>()"']*)`)

	leadingCD  = regexp.MustCompile(`^\s*cd\s+("[^"]*"|'[^']*'|\S+)\s*&&\s*`)
	hexRun     = regexp.MustCompile(`[0-9a-fA-F]{7,}`)
	timeShape  = regexp.MustCompile(`\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?)?(?:Z|[+-]\d{2}:?\d{2})?|\b\d{2}:\d{2}:\d{2}\b`)
	longDigits = regexp.MustCompile(`\d{4,}`)
)

// cleanRawCommand removes terminal controls without masking any shell word or
// operator. Newlines remain command separators for the raw-shell parser.
func cleanRawCommand(text string) string {
	text = ansiOSC.ReplaceAllString(text, "")
	text = ansiCSI.ReplaceAllString(text, "")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, text)
}

// Redact applies the one shared sanitizer and then bounds display text.
func Redact(text string) string { return sanitize(text, excerptLimit, true) }

// sanitize strips terminal controls, masks secrets in commands, URLs and
// prose, and only then truncates. A zero limit leaves the full string for
// display shaping. Raw risk classification never uses this masked text.
func sanitize(text string, limit int, ellipsis bool) string {
	return sanitizeMode(text, limit, ellipsis, false)
}

func sanitizeMode(text string, limit int, ellipsis bool, bash bool) string {
	text = ansiOSC.ReplaceAllString(text, "")
	text = ansiCSI.ReplaceAllString(text, "")
	text = strings.Map(func(r rune) rune {
		if r == '\n' {
			return ';'
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, text)
	text = secretJSONValuePattern.ReplaceAllString(text, `${1}${2}***${3}${4}`)
	text = passValue.ReplaceAllString(text, "pass:***")
	if !bash {
		text = assignmentAnywhere.ReplaceAllString(text, `${1}${2}***`)
		text = gluedAssignment.ReplaceAllString(text, `${1}${2}***`)
	}
	text = urlUserinfo.ReplaceAllString(text, "://***@")
	text = urlUserOnly.ReplaceAllString(text, "://***@")
	text = userOption.ReplaceAllString(text, `${1}${2}${3}***`)
	text = gluedUserOption.ReplaceAllString(text, `${1}-u***`)
	text = secretOption.ReplaceAllString(text, `${1}${2}${3}***`)
	text = gluedPassword.ReplaceAllStringFunc(text, func(match string) string {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(match)), "-pass") {
			return match
		}
		return gluedPassword.ReplaceAllString(match, `${1}-p***`)
	})
	if !bash {
		text = secretAssignment.ReplaceAllString(text, `${1}${2}${3}${4}***`)
	}
	for _, pattern := range secretPatterns {
		text = pattern.ReplaceAllString(text, "***")
	}
	if limit == 0 {
		return text
	}
	return truncateRunes(text, limit, ellipsis)
}

// unknownShape keeps only structural command words. Unknown compounds are
// masked more aggressively because their operator can share a word with argv.
func unknownShape(text string) string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return ""
	}
	compound := strings.ContainsAny(text, ";&|<>")
	simple := !compound && safeSimple(words)
	out := []string{words[0]}
	flagBefore, afterDash := false, false
	for _, word := range words[1:] {
		if word == "--" {
			afterDash = true
			out = append(out, word)
			continue
		}
		if word == "&&" || word == "||" || word == "|" || word == ";" || word == "&" {
			out = append(out, word)
			continue
		}
		if !afterDash && strings.HasPrefix(word, "-") {
			if len(word) > 2 && word[1] != '-' {
				word = word[:2] + "***"
			} else if name, _, found := strings.Cut(word, "="); found {
				word = name + "=***"
			}
			out = append(out, word)
			flagBefore = true
			continue
		}
		if afterDash && simple && displayRelativePath(word) {
			out = append(out, word)
			continue
		}
		if compound || flagBefore || !simple || !displayRelativePath(word) {
			word = "***"
		}
		out = append(out, word)
	}
	return strings.TrimSpace(truncateRunes(strings.Join(out, " "), commandLimit, false))
}

func displayRelativePath(word string) bool {
	return plainRelativePath(word) && !strings.ContainsAny(word, "$*?[{")
}

func bashCommandShape(text string) string {
	return shapeText(maskBashWords(text), true)
}

// shapeText is the bounded display shape. Classification uses the full raw
// command, so masking and display truncation cannot change shell structure.
func shapeText(text string, bash bool) string {
	text = sanitizeMode(text, 0, false, bash)
	for {
		stripped := leadingCD.ReplaceAllString(text, "")
		if stripped == text {
			break
		}
		text = stripped
	}
	// Time stamps fold before generic hex runs so abc2026-12-12 becomes abc#.
	text = timeShape.ReplaceAllString(text, "#")
	text = hexRun.ReplaceAllString(text, "#")
	text = longDigits.ReplaceAllString(text, "#")
	text = strings.Join(strings.Fields(text), " ")
	return strings.TrimSpace(truncateRunes(text, commandLimit, false))
}

type bashWord struct {
	raw, text string
	operator  bool
}

func maskBashWords(command string) string {
	words, ok := splitBashWords(command)
	if !ok {
		return "***"
	}
	out := make([]string, 0, len(words))
	maskNext := false
	maskAfterDash := false
	var segment []string
	for _, word := range words {
		if word.operator {
			out = append(out, word.raw)
			maskNext = false
			maskAfterDash = false
			segment = nil
			continue
		}
		if maskAfterDash {
			out = append(out, "***")
			continue
		}
		segment = append(segment, word.text)
		dropRest, heredoc := bashWordMarkers(word.raw)
		if dropRest || heredoc {
			out = append(out, "***")
			break
		}
		if maskNext {
			out = append(out, "***")
			if !bashSecretScheme(word.text) {
				maskNext = false
			}
			continue
		}
		masked := maskBashAssignment(word.text, 0)
		if masked == word.text {
			masked = secretAssignment.ReplaceAllString(word.text, `${1}${2}${3}${4}***`)
			if envAnywhere.MatchString(word.text) {
				masked = assignmentAnywhere.ReplaceAllString(masked, `${1}${2}***`)
			}
		}
		if masked == word.text {
			out = append(out, word.raw)
		} else {
			out = append(out, masked)
		}
		if word.raw == "--" {
			maskAfterDash = !safeSimple(segment)
		}
		if bashSecretKeyword(word.text) {
			maskNext = true
		}
	}
	var shaped strings.Builder
	for i, word := range out {
		if i > 0 && word != ";" && out[i-1] != ";" {
			shaped.WriteByte(' ')
		}
		shaped.WriteString(word)
	}
	return shaped.String()
}

func maskBashAssignment(word string, depth int) string {
	if depth > 4 {
		return "***"
	}
	if strings.HasPrefix(word, "--") {
		if index := strings.IndexAny(word, "=:"); index > 2 {
			name := word[2:index]
			if bashSecretName(name, word[index] == '=') {
				return "--" + name + word[index:index+1] + "***"
			}
			if word[index] == '=' {
				value := word[index+1:]
				if masked := maskBashAssignment(value, depth+1); masked != value {
					return word[:index+1] + masked
				}
			}
		}
		return word
	}
	if len(word) >= 3 && word[0] == '-' && word[1] != '-' && (word[2] == '=' || word[2] == ':') {
		value := word[3:]
		if masked := maskBashAssignment(value, depth+1); masked != value {
			return word[:3] + masked
		}
	}
	match := bashAssignment.FindStringSubmatch(word)
	if match != nil && (match[1] == "" && match[3] == "=" || bashSecretName(match[2], match[3] == "=")) {
		return match[1] + match[2] + match[3] + "***"
	}
	return word
}

func bashSecretName(name string, equals bool) bool {
	return equals && envAssignment.MatchString(name) || bashSecretWordName(name)
}

func bashSecretWordName(name string) bool {
	name = strings.ToLower(name)
	if name == "pw" {
		return true
	}
	for _, keyword := range []string{"authorization", "bearer", "token", "secret", "password", "passwd", "pwd", "pass", "api_key", "access_key", "access_token", "client_secret", "private_key", "cookie", "auth_token", "auth", "key"} {
		if strings.Contains(name, keyword) {
			return true
		}
	}
	return false
}

func bashSecretScheme(word string) bool {
	switch strings.ToLower(word) {
	case "bearer", "basic", "token", "digest":
		return true
	default:
		return false
	}
}

func bashSecretKeyword(word string) bool {
	word = strings.TrimRight(word, "=:")
	if strings.ContainsAny(word, "=:") {
		return false
	}
	if strings.HasPrefix(word, "-") {
		return bashSecretWordName(strings.TrimLeft(word, "-"))
	}
	switch strings.ToLower(word) {
	case "authorization", "bearer", "token", "secret", "password", "passwd", "pwd", "pass", "api", "access", "client", "private", "cookie", "auth", "key":
		return true
	default:
		return false
	}
}

func bashWordMarkers(raw string) (dropRest, heredoc bool) {
	dropRest, _ = shellExpansions(raw)
	var quote rune
	escaped := false
	runes := []rune(raw)
	for i, r := range runes {
		if escaped {
			escaped = false
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			}
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			continue
		}
		if i+1 < len(runes) {
			next := runes[i+1]
			if (r == '<' || r == '>') && next == '(' {
				dropRest = true
			}
			if r == '<' && next == '<' && (i == 0 || runes[i-1] != '<') && (i+2 >= len(runes) || runes[i+2] != '<') {
				heredoc = true
			}
		}
		if r == '{' {
			rest := string(runes[i+1:])
			if strings.Contains(rest, ",") || strings.Contains(rest, "..") {
				dropRest = true
			}
		}
	}
	return dropRest, heredoc
}

func heredocPrefix(command string) (string, bool) {
	words, ok := splitBashWords(command)
	if !ok {
		return "", false
	}
	prefix := ""
	for _, word := range words {
		_, heredoc := bashWordMarkers(word.raw)
		if heredoc {
			return prefix, true
		}
		if prefix == "" && !word.operator {
			prefix = word.text
		}
	}
	return "", false
}

func splitBashWords(input string) ([]bashWord, bool) {
	var words []bashWord
	var raw, text strings.Builder
	var quote rune
	escaped := false
	flush := func() {
		if raw.Len() == 0 {
			return
		}
		words = append(words, bashWord{raw: raw.String(), text: text.String()})
		raw.Reset()
		text.Reset()
	}
	runes := []rune(input)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if escaped {
			raw.WriteRune(r)
			if r != '\n' {
				text.WriteRune(r)
			}
			escaped = false
			continue
		}
		if r == '\\' && quote != '\'' {
			raw.WriteRune(r)
			if quote == '"' && i+1 < len(runes) && !strings.ContainsRune("$`\"\\\n", runes[i+1]) {
				text.WriteRune(r)
				continue
			}
			escaped = true
			continue
		}
		if quote != 0 {
			raw.WriteRune(r)
			if r == quote {
				quote = 0
			} else {
				text.WriteRune(r)
			}
			continue
		}
		if r == '\'' || r == '"' {
			raw.WriteRune(r)
			quote = r
			continue
		}
		if unicode.IsSpace(r) {
			flush()
			continue
		}
		if r == ';' || r == '|' || r == '&' {
			if r == '|' && i > 0 && runes[i-1] == '>' || r == '&' && (i > 0 && runes[i-1] == '>' || i+1 < len(runes) && runes[i+1] == '>') {
				raw.WriteRune(r)
				text.WriteRune(r)
				continue
			}
			flush()
			operator := string(r)
			if i+1 < len(runes) && runes[i+1] == r {
				i++
				operator += string(r)
			}
			words = append(words, bashWord{raw: operator, text: operator, operator: true})
			continue
		}
		raw.WriteRune(r)
		text.WriteRune(r)
	}
	if escaped || quote != 0 {
		return nil, false
	}
	flush()
	return words, true
}

func truncateRunes(text string, limit int, ellipsis bool) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	if ellipsis {
		return string(runes[:limit-3]) + "..."
	}
	return string(runes[:limit])
}
