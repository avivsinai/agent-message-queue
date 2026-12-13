package permlearn

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
)

// Event is one permission prompt or automatic denial. Shape and Reason are
// bounded and redacted. Risk and Part are computed during Parse, so no raw tool
// input is retained and a stored Event keeps its original classification.
type Event struct {
	At      time.Time `json:"at"`
	Harness string    `json:"harness"`
	Project string    `json:"project"`
	Tool    string    `json:"tool"`
	Shape   string    `json:"shape"`
	Reason  string    `json:"reason,omitempty"`
	Denied  bool      `json:"denied"`
	Risk    RiskClass `json:"risk"`
	Part    string    `json:"part"`
}

// Parse converts one Claude hook payload into an Event. now is explicit so
// corpus tests and callers use the same clock.
func Parse(data []byte, now time.Time) (Event, error) {
	var payload struct {
		HookEvent string         `json:"hook_event_name"`
		ToolName  string         `json:"tool_name"`
		ToolInput map[string]any `json:"tool_input"`
		Cwd       string         `json:"cwd"`
		Reason    string         `json:"reason"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return Event{}, fmt.Errorf("permission event: %w", err)
	}
	event := Event{
		At: now.UTC(), Harness: "claude", Tool: sanitize(payload.ToolName, fieldLimit, false),
		Reason: Redact(payload.Reason), Denied: payload.HookEvent == "PermissionDenied",
	}
	if event.Tool == "" {
		return Event{}, fmt.Errorf("permission event has no tool name")
	}
	if payload.Cwd != "" {
		event.Project = sanitize(path.Base(strings.TrimRight(payload.Cwd, "/")), fieldLimit, false)
	}
	if payload.ToolName == "Bash" {
		command, ok := payload.ToolInput["command"].(string)
		if !ok || strings.TrimSpace(command) == "" {
			return Event{}, fmt.Errorf("bash permission event requires a string command")
		}
		if _, err := shellSegments(command); err != nil {
			var unsupported *unsupportedShellError
			if !errors.As(err, &unsupported) {
				return Event{}, fmt.Errorf("bash permission command: %w", err)
			}
		}
		event.Shape = bashCommandShape(command)
		if event.Reason != "" {
			event.Reason = bashCommandShape(payload.Reason)
		}
		event.setAnalysis(analyzeCommand(event.Tool, event.Shape, event.Reason, command))
		return event, nil
	}
	for _, key := range []string{"command", "file_path", "url", "pattern", "path", "query", "prompt"} {
		if text, ok := payload.ToolInput[key].(string); ok {
			event.Shape = Redact(text)
			event.setAnalysis(analyzeCommand(event.Tool, event.Shape, event.Reason, ""))
			return event, nil
		}
	}
	raw, err := json.Marshal(payload.ToolInput)
	if err != nil {
		return Event{}, fmt.Errorf("permission tool input: %w", err)
	}
	event.Shape = Redact(string(raw))
	event.setAnalysis(analyzeCommand(event.Tool, event.Shape, event.Reason, ""))
	return event, nil
}

func (e *Event) setAnalysis(a analysis) {
	e.Risk = a.class
	e.Part = sanitize(a.prefix, fieldLimit, false)
	if e.Risk == RiskUnknown {
		e.Shape = unknownShape(e.Shape)
		e.Part = unknownShape(e.Part)
	}
	if e.Risk == RiskCredential || e.Risk == RiskSecret {
		e.Part = credentialPart(e.Tool, e.Part)
		e.Shape = strings.TrimSpace(e.Part + " ***")
	}
	if e.Reason != "" && (e.Risk == RiskUnknown || e.Risk == RiskCredential || e.Risk == RiskSecret) {
		e.Reason = e.Shape
	}
}

func credentialPart(tool, part string) string {
	if tool != "Bash" {
		return tool
	}
	fields := strings.Fields(part)
	if len(fields) == 0 {
		return tool
	}
	keep := 1
	if len(fields) > 1 {
		switch fields[0] {
		case "git", "gh", "go", "make", "amq", "docker", "kubectl", "terraform", "aws", "openssl", "security", "npm", "cargo", "vault":
			keep = 2
		}
	}
	return strings.Join(fields[:keep], " ")
}
