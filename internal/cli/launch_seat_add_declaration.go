package cli

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type launchSeatAddOptions struct {
	session, explicitRoot        string
	handle, adapter, role, model string
	generation                   string
	fresh, approvePi             bool
	dry, json                    bool
}

type launchSeatAddResult struct {
	Schema             string `json:"schema"`
	Operation          string `json:"operation"`
	Session            string `json:"session"`
	Handle             string `json:"handle"`
	Backend            string `json:"backend,omitempty"`
	Outcome            string `json:"outcome"`
	Reason             string `json:"reason,omitempty"`
	Remedy             string `json:"remedy,omitempty"`
	Detail             string `json:"detail,omitempty"`
	Evidence           string `json:"evidence,omitempty"`
	DryRun             bool   `json:"dry_run,omitempty"`
	DeclarationPath    string `json:"declaration_path"`
	DeclarationWritten bool   `json:"declaration_written"`
	CommitRequired     bool   `json:"commit_required"`
	RetryCommand       string `json:"retry_command,omitempty"`
	DeclarationDigest  string `json:"declaration_digest,omitempty"`
	MinimumReader      string `json:"minimum_reader,omitempty"`
	ExitCode           int    `json:"exit_code"`
	ActionRequired     bool   `json:"action_required,omitempty"`
}

func newLaunchSeatAddResult(options launchSeatAddOptions) launchSeatAddResult {
	return launchSeatAddResult{
		Schema: launch.SeatSchema, Operation: "add", Session: options.session, Handle: options.handle,
		DryRun: options.dry, DeclarationPath: setupConfigPath, MinimumReader: seatAddMinimumReader(options),
	}
}

func (r *launchSeatAddResult) refuse(code int, reason, remedy string) {
	r.ExitCode, r.Outcome, r.Reason, r.Remedy = code, "action_required", reason, remedy
	r.ActionRequired = code == ExitActionRequired
}

func seatAddMinimumReader(options launchSeatAddOptions) string {
	if options.role != "" {
		return "v0.209.0"
	}
	switch options.adapter {
	case launch.GrokProvider:
		return "v0.66.0"
	case launch.ACPProvider:
		return "v0.105.0"
	case launch.PiProvider:
		return "v0.108.0"
	default:
		return ""
	}
}

func seatAddRetryCommand(options launchSeatAddOptions) string {
	parts := []string{"amq", "launch", "seat", "add"}
	if options.explicitRoot != "" {
		parts = append(parts, "--root", options.explicitRoot)
	} else {
		parts = append(parts, "--session", options.session)
	}
	parts = append(parts, "--handle", options.handle)
	if options.adapter != "" {
		parts = append(parts, "--adapter", options.adapter)
	}
	if options.role != "" {
		parts = append(parts, "--role", options.role)
	}
	if options.model != "" {
		parts = append(parts, "--model", options.model)
	}
	if options.generation != "" {
		parts = append(parts, "--if-generation", options.generation)
	}
	if options.fresh {
		parts = append(parts, "--fresh")
	}
	if options.approvePi {
		parts = append(parts, "--approve-pi")
	}
	if options.json {
		parts = append(parts, "--json")
	}
	quoted := make([]string, len(parts))
	for i, part := range parts {
		quoted[i] = shellQuotePosix(part)
	}
	return strings.Join(quoted, " ")
}

func buildSeatAddDeclaration(path string, original []byte, current launch.ProjectConfig, options launchSeatAddOptions) ([]byte, launch.ProjectConfig, bool, error) {
	agent := launch.ProjectAgentConfig{Handle: options.handle, ResumePolicy: launch.ResumeEnabled}
	entry := map[string]any{"handle": options.handle, "resume_policy": launch.ResumeEnabled}
	if options.fresh {
		agent.ResumePolicy = launch.ResumeFresh
		entry["resume_policy"] = launch.ResumeFresh
	}
	if options.role != "" {
		agent.Role = options.role
		entry["role"] = options.role
		delete(entry, "resume_policy")
	} else {
		agent.Adapter = options.adapter
		agent.Command = []string{options.adapter}
		if options.adapter == launch.ACPProvider {
			agent.ResumePolicy = launch.ResumeFresh
			entry["resume_policy"] = launch.ResumeFresh
		}
		var err error
		agent, err = launch.ProjectAgentWithModel(agent, options.model)
		if err != nil {
			return nil, current, false, err
		}
		entry["adapter"] = agent.Adapter
		entry["command"] = agent.Command
	}

	var document map[string]json.RawMessage
	if err := json.Unmarshal(original, &document); err != nil {
		return nil, current, false, err
	}
	var rawAgents []json.RawMessage
	if raw := document["agents"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &rawAgents); err != nil {
			return nil, current, false, err
		}
	}
	found := -1
	for i, raw := range rawAgents {
		var declared struct {
			Handle string `json:"handle"`
		}
		if err := json.Unmarshal(raw, &declared); err != nil {
			return nil, current, false, err
		}
		if declared.Handle == options.handle {
			found = i
			break
		}
	}
	entryData, err := json.Marshal(entry)
	if err != nil {
		return nil, current, false, err
	}
	if found >= 0 {
		rawAgents[found] = entryData
	} else {
		rawAgents = append(rawAgents, entryData)
	}
	agentsData, err := json.Marshal(rawAgents)
	if err != nil {
		return nil, current, false, err
	}
	document["agents"] = agentsData
	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return nil, current, false, err
	}
	data = append(data, '\n')
	updated, err := launch.ParseProjectConfig(path, data)
	if err != nil {
		return nil, current, false, err
	}
	if found >= 0 {
		if !reflect.DeepEqual(current.Agents[found], updated.Agents[found]) {
			return nil, current, false, fmt.Errorf("handle %s already has a different declaration", options.handle)
		}
		return original, current, true, nil
	}
	return data, updated, false, nil
}
