package permlearn

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/keepalive/registry"
)

// Event is one permission prompt or automatic denial. Shape and Reason are
// bounded and redacted. Risk and Part are computed during Parse, so no raw tool
// input is retained and a stored Event keeps its original classification.
type Event struct {
	At          time.Time `json:"at"`
	Harness     string    `json:"harness"`
	Project     string    `json:"project"`
	ProjectRoot string    `json:"project_root,omitempty"`
	ProjectID   string    `json:"project_id"`
	Tool        string    `json:"tool"`
	Shape       string    `json:"shape"`
	Reason      string    `json:"reason,omitempty"`
	Denied      bool      `json:"denied"`
	Risk        RiskClass `json:"risk"`
	Part        string    `json:"part"`
	// ActionExact is computed from original shell segments before display loss.
	ActionExact  bool `json:"action_exact,omitempty"`
	exactnessSet bool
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
		At: now.UTC(), Harness: "claude", Tool: sanitizeToolName(payload.ToolName),
		Reason: Redact(payload.Reason), Denied: payload.HookEvent == "PermissionDenied",
	}
	if event.Tool == "" {
		return Event{}, fmt.Errorf("permission event has no tool name")
	}
	if payload.Cwd != "" {
		event.Project = sanitize(filepath.Base(filepath.Clean(payload.Cwd)), fieldLimit, false)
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
		analysis := analyzeCommand(event.Tool, event.Shape, event.Reason, command)
		exact := exactActionEligibility(command) && exactAnalysisPrefix(command, analysis)
		event.setAnalysis(analysis)
		event.ActionExact = event.Risk != RiskUnknown && exact && autoAllowText(event.Shape) == autoAllowText(event.Part)
		event.exactnessSet = true
		return event, nil
	}
	analysisText := ""
	found := false
	for _, key := range []string{"command", "file_path", "url", "pattern", "path", "query", "prompt"} {
		if text, ok := payload.ToolInput[key].(string); ok {
			analysisText = Redact(text)
			found = true
			break
		}
	}
	if !found {
		raw, err := json.Marshal(payload.ToolInput)
		if err != nil {
			return Event{}, fmt.Errorf("permission tool input: %w", err)
		}
		analysisText = Redact(string(raw))
	}
	// Stored shapes never retain arbitrary input values.
	event.Shape = nonBashShape(payload.ToolName)
	event.setAnalysis(analyzeCommand(event.Tool, analysisText, event.Reason, ""))
	return event, nil
}

func nonBashShape(tool string) string {
	switch tool {
	case "Write", "Read", "Edit", "MultiEdit", "NotebookEdit", "WebFetch", "WebSearch", "Glob", "Grep", "Task":
		return tool + " ***"
	default:
		return "***"
	}
}

// ParseAtRoot parses an event with the repository root discovered by the
// caller. The canonical root is stored for an owner-visible full-path rule.
func ParseAtRoot(data []byte, now time.Time, root string) (Event, error) {
	canonical, err := canonicalProjectRoot(root)
	if err != nil {
		return Event{}, err
	}
	event, err := Parse(data, now)
	if err != nil {
		return Event{}, err
	}
	labelRoot := canonical
	if filepath.Base(labelRoot) == ".git" {
		labelRoot = filepath.Dir(labelRoot)
	}
	event.Project = sanitize(filepath.Base(filepath.Clean(labelRoot)), fieldLimit, false)
	event.ProjectRoot = filepath.Clean(labelRoot)
	event.ProjectID = projectDigest(canonical)
	return event, nil
}

func canonicalProjectRoot(root string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", fmt.Errorf("permission event requires a project root")
	}
	canonical, err := registry.CanonicalRoot(root)
	if err != nil {
		return "", errors.New("resolve project root")
	}
	return filepath.Clean(canonical), nil
}

func projectDigest(root string) string {
	digest := sha256.Sum256([]byte("amq-permlearn-project-v1\x00" + filepath.Clean(root)))
	return hex.EncodeToString(digest[:])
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
