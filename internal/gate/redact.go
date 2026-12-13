package gate

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"strings"
)

// Redact removes credentials from command text before it is displayed,
// mirrored, or persisted. Authorization fingerprints use the raw input; this
// function is for presentation and audit text only. It is idempotent.
var redactions = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/@\s]+@`), `${1}***@`},
	{regexp.MustCompile(`(?i)([?&#](?:access_token|refresh_token|id_token|api_key|apikey|token|password|passwd|secret|client_secret|signature|sig|key|auth|authorization|credential|code|jwt|session)=)[^&#\s]*`), `${1}***`},
	{regexp.MustCompile(`(?i)(-H(?:=|\s+)|--header(?:=|\s+))(['"]?)Authorization:\s*([^'"]*)(['"]?)`), `${1}${2}Authorization: ***${4}`},
	{regexp.MustCompile(`(?i)(--(?:password|token)(?:=|\s+))('[^']*'|"[^"]*"|[^\s]+)`), `${1}***`},
	{regexp.MustCompile(`(?i)\b(GH_TOKEN|GITHUB_TOKEN)=('[^']*'|"[^"]*"|[^\s]+)`), `${1}=***`},
}

func Redact(value string) string {
	for _, redaction := range redactions {
		value = redaction.pattern.ReplaceAllString(value, redaction.replacement)
	}
	value = authorizationHeaderPattern.ReplaceAllString(value, "${1}***")
	value = replaceSecretPatterns(value, "***", secretTokenPatterns)
	return value
}

// DisplayToolInput renders a complete sanitized JSON snapshot for owner
// dialogs. It never changes the raw input used for authorization. Invalid JSON
// is hidden rather than shown raw.
func DisplayToolInput(input json.RawMessage) string {
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "input hidden"
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return "input hidden"
	}
	var render func(any) any
	render = func(value any) any {
		switch value := value.(type) {
		case string:
			return Redact(value)
		case []any:
			for i, item := range value {
				value[i] = render(item)
			}
		case map[string]any:
			for key, item := range value {
				if secretJSONKey(key) {
					value[key] = "***"
					continue
				}
				value[key] = render(item)
			}
		}
		return value
	}
	var output bytes.Buffer
	encoder := json.NewEncoder(&output)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", " ")
	if err := encoder.Encode(render(value)); err != nil {
		return "input hidden"
	}
	return strings.TrimSuffix(output.String(), "\n")
}

func secretJSONKey(key string) bool {
	key = strings.ToLower(strings.TrimSpace(key))
	key = strings.ReplaceAll(key, "-", "_")
	switch key {
	case "authorization", "token", "secret", "password", "passwd", "pin", "api_key", "apikey", "cookie", "private_key", "privatekey", "access_key", "accesskey", "session_key", "sessionkey":
		return true
	}
	for _, suffix := range []string{"_token", "_secret", "_password", "_api_key", "_apikey", "_authorization", "_cookie"} {
		if strings.HasSuffix(key, suffix) {
			return true
		}
	}
	return false
}
