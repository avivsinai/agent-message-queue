package dialog

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

// BashPermissionText renders the complete Bash command, optional description
// and working directory. Complete is true only for the exact accepted input shape.
func BashPermissionText(cwd string, input json.RawMessage) (text string, complete bool) {
	var in struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	_ = json.Unmarshal(input, &in)
	var b strings.Builder
	var bash struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&bash) == nil && strictBashKeys(input) && strings.TrimSpace(bash.Command) != "" {
		b.WriteString("$ " + gate.Redact(bash.Command))
		if bash.Description != "" {
			b.WriteString("\n(" + gate.Redact(bash.Description) + ")")
		}
		complete = true
	} else {
		b.WriteString("$ " + gate.Redact(in.Command))
		if in.Description != "" {
			b.WriteString("\n(" + gate.Redact(in.Description) + ")")
		}
	}
	if cwd != "" {
		b.WriteString("\nin " + cwd)
	}
	return b.String(), complete
}

// strictBashKeys rejects case-variant and duplicate keys that the struct
// decoder would otherwise accept, keeping the displayed command exact.
func strictBashKeys(input json.RawMessage) bool {
	decoder := json.NewDecoder(bytes.NewReader(input))
	token, err := decoder.Token()
	if err != nil {
		return false
	}
	if delimiter, ok := token.(json.Delim); !ok || delimiter != '{' {
		return false
	}
	command, description := 0, 0
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		key, ok := token.(string)
		if !ok {
			return false
		}
		switch key {
		case "command":
			command++
		case "description":
			description++
		default:
			return false
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return false
		}
	}
	if _, err := decoder.Token(); err != nil {
		return false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return false
	}
	return command == 1 && description <= 1
}
