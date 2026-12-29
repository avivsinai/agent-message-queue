package launch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// ModelDeclarationEdit describes the one provider argument changed by a seat
// model swap. Written is false for a dry run or when the declaration already
// names the requested model.
type ModelDeclarationEdit struct {
	Path            string        `json:"path"`
	Handle          string        `json:"handle"`
	Model           string        `json:"model"`
	Written         bool          `json:"written"`
	LaunchNonce     string        `json:"-"`
	OriginalCommand []string      `json:"-"`
	Role            bool          `json:"-"`
	Command         []string      `json:"-"`
	Config          ProjectConfig `json:"-"`
	Original        []byte        `json:"-"`
	OriginalContent []byte        `json:"-"`
	Content         []byte        `json:"-"`
	OriginalMode    fs.FileMode   `json:"-"`
}

// PlanModelDeclaration validates a requested model against the current seat
// declaration. Apply writes only the selected command, with an atomic rename.
func PlanModelDeclaration(declarationPath, handle, model string, cfg ProjectConfig, dryRun bool) (ModelDeclarationEdit, ProjectConfig, error) {
	edit, updated, err := planModelDeclaration(declarationPath, handle, model, cfg, dryRun)
	edit.Config = updated
	return edit, updated, err
}

func planModelDeclaration(declarationPath, handle, model string, cfg ProjectConfig, dryRun bool) (ModelDeclarationEdit, ProjectConfig, error) {
	var edit ModelDeclarationEdit
	if model == "" || strings.TrimSpace(model) != model || strings.ContainsRune(model, 0) {
		return edit, cfg, errors.New("--model is one non-empty value without surrounding whitespace")
	}
	agent, found := findDeclaredAgent(cfg, handle)
	if !found {
		return edit, cfg, fmt.Errorf("handle %s is not declared in .amq/launch.json", handle)
	}
	path := declarationPath
	if agent.RoleFile != "" {
		path = agent.RoleFile
	}
	if path == "" {
		return edit, cfg, fmt.Errorf("seat %s has no declaration path", handle)
	}
	if agent.Wrapper != nil || len(agent.Command) == 0 {
		return edit, cfg, fmt.Errorf("seat %s uses a wrapper or unmanaged provider; --model supports only direct provider commands", handle)
	}
	provider, providerErr := ManagedProvider(agent.Command[0])
	if providerErr != nil || provider == "" || IsACPHostProvider(provider) {
		return edit, cfg, fmt.Errorf("seat %s uses an unmanaged provider; --model supports only direct provider commands", handle)
	}
	command, err := modelDeclarationCommand(agent.Command, model)
	if err != nil {
		return edit, cfg, fmt.Errorf("seat %s: %w", handle, err)
	}
	if _, err := ValidateStaticProviderInput(command[0], command[1:], agent.Env); err != nil {
		return edit, cfg, fmt.Errorf("seat %s model declaration is invalid: %w", handle, err)
	}
	data, path, mode, err := readModelDeclaration(path)
	if err != nil {
		return edit, cfg, err
	}
	updated, err := replaceDeclaredCommand(cfg, handle, command)
	if err != nil {
		return edit, cfg, err
	}
	edit = ModelDeclarationEdit{Original: append([]byte(nil), data...), Path: path, Handle: handle, Model: model, OriginalCommand: append([]string(nil), agent.Command...), Role: agent.RoleFile != "", Command: command, OriginalContent: data, OriginalMode: mode}
	content, changed, err := replaceModelDeclarationCommand(data, handle, agent.RoleFile != "", command)
	if err != nil {
		return edit, cfg, err
	}
	if !changed || dryRun {
		return edit, updated, nil
	}
	written, err := fsq.WriteFileAtomicFollowLinks(filepath.Dir(path), filepath.Base(path), content, mode.Perm())
	if err != nil {
		return edit, cfg, fmt.Errorf("write model declaration %s: %w", path, err)
	}
	edit.Written = true
	edit.Content = content
	edit.Path = written
	return edit, updated, nil
}

// writeApprovedModelDeclaration applies the approved byte span only when the
// reloaded original still matches that invocation's declared provider command.
func writeApprovedModelDeclaration(edit ModelDeclarationEdit, original ProjectConfig, seatNonce string) (ModelDeclarationEdit, ProjectConfig, error) {
	agent, ok := findDeclaredAgent(original, edit.Handle)
	if !ok || !slices.Equal(agent.Command, edit.OriginalCommand) {
		return edit, ProjectConfig{}, errors.New("approved model declaration differs from the original invocation; retry")
	}
	data, path, mode, err := readModelDeclaration(edit.Path)
	if err != nil {
		return edit, ProjectConfig{}, err
	}
	if !bytes.Equal(data, edit.OriginalContent) {
		return edit, ProjectConfig{}, errors.New("model declaration changed since approval; retry without overwriting concurrent edits")
	}
	content, changed, err := replaceModelDeclarationCommand(data, edit.Handle, edit.Role, edit.Command)
	if err != nil {
		return edit, ProjectConfig{}, err
	}
	if !changed {
		return edit, edit.Config, nil
	}
	written, err := fsq.WriteFileAtomicFollowLinks(filepath.Dir(path), filepath.Base(path), content, mode.Perm())
	if err != nil {
		return edit, ProjectConfig{}, fmt.Errorf("write model declaration %s: %w", path, err)
	}
	edit.Path, edit.Content, edit.LaunchNonce, edit.Written = written, content, seatNonce, true
	return edit, edit.Config, nil
}

// RollbackModelDeclaration restores exactly the declaration this invocation
// replaced. Another writer's newer file is preserved and reported as a conflict.
func RollbackModelDeclaration(edit ModelDeclarationEdit, root *fsq.DeliveryRoot) error {
	if !edit.Written {
		return nil
	}
	if root != nil {
		ticket, err := LoadExecutionTicket(root, edit.Handle)
		if err == nil && ticket.State == ExecutionAcknowledged && ticket.LaunchNonce == edit.LaunchNonce {
			if _, currentErr := os.Stat(edit.Path); currentErr == nil {
				return nil
			}
		}
	}
	data, path, _, err := readModelDeclaration(edit.Path)
	if err != nil {
		return err
	}
	if !bytes.Equal(data, edit.Content) {
		return fmt.Errorf("model declaration %s changed after the swap; preserve it and restore the original model manually", path)
	}
	if _, err := fsq.WriteFileAtomicFollowLinks(filepath.Dir(path), filepath.Base(path), edit.OriginalContent, edit.OriginalMode.Perm()); err != nil {
		return fmt.Errorf("restore model declaration %s: %w", path, err)
	}
	return nil
}

func replaceDeclaredCommand(cfg ProjectConfig, handle string, command []string) (ProjectConfig, error) {
	for i := range cfg.Agents {
		if cfg.Agents[i].Handle == handle {
			cfg.Agents[i].Command = append([]string(nil), command...)
			return cfg, nil
		}
	}
	return cfg, fmt.Errorf("handle %s is not declared", handle)
}

func readModelDeclaration(path string) (data []byte, resolved string, mode fs.FileMode, err error) {
	resolved, err = filepath.EvalSymlinks(path)
	if err != nil {
		return nil, "", 0, fmt.Errorf("resolve model declaration %s: %w", path, err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		if err == nil {
			err = errors.New("not a regular file")
		}
		return nil, "", 0, fmt.Errorf("inspect model declaration %s: %w", path, err)
	}
	data, err = os.ReadFile(resolved)
	if err != nil {
		return nil, "", 0, fmt.Errorf("read model declaration %s: %w", path, err)
	}
	return data, resolved, info.Mode(), nil
}

// ProjectAgentWithModel returns a direct provider declaration with the model
// embedded in its released command fields. Role declarations keep model
// ownership in their role file.
func ProjectAgentWithModel(agent ProjectAgentConfig, model string) (ProjectAgentConfig, error) {
	if agent.Role == "" && !IsACPHostProvider(agent.Adapter) && len(agent.Command) > 0 {
		if _, err := ValidateStaticProviderInput(agent.Command[0], agent.Command[1:], agent.Env); err != nil {
			return agent, err
		}
	}
	if model == "" {
		return agent, nil
	}
	if agent.Role != "" {
		return agent, fmt.Errorf("--model applies to direct adapter declarations; edit the role file for role seats")
	}
	command, err := modelDeclarationCommand(agent.Command, model)
	if err != nil {
		return agent, err
	}
	agent.Command = command
	if !IsACPHostProvider(agent.Adapter) {
		if _, err := ValidateStaticProviderInput(agent.Command[0], agent.Command[1:], agent.Env); err != nil {
			return agent, err
		}
	}
	return agent, nil
}

func modelDeclarationCommand(command []string, model string) ([]string, error) {
	out := append([]string(nil), command...)
	if len(out) < 1 {
		return nil, errors.New("command has no provider")
	}
	last := -1
	for i := 1; i < len(out); i++ {
		if out[i] == "--" {
			break
		}
		if strings.HasPrefix(out[i], "--model=") {
			last = i
			continue
		}
		if out[i] == "--model" {
			if i+1 >= len(out) || out[i+1] == "--" {
				return nil, errors.New("--model has no value")
			}
			last = i + 1
			i++
		}
	}
	if last < 0 {
		if slices.Contains(out[1:], "--") {
			return nil, errors.New("cannot insert --model after the provider's argument terminator")
		}
		return append(out, "--model", model), nil
	}
	// Replace every candidate: --model=value occurrences have distinct JSON
	// values, and categoryOnlyModelArguments requires the whole command's
	// candidates to carry the intended model.
	for i := 1; i < len(out); i++ {
		if out[i] == "--" {
			break
		}
		if strings.HasPrefix(out[i], "--model=") {
			out[i] = "--model"
			out = slices.Insert(out, i+1, model)
		} else if out[i] == "--model" && i+1 < len(out) {
			out[i+1] = model
			i++
		}
	}
	return out, nil
}

// AppendProjectAgentDeclaration inserts one entry without reformatting any
// existing declaration bytes. afterHandle must be the last declared handle;
// an empty value selects an empty agents array.
func AppendProjectAgentDeclaration(data []byte, afterHandle string, entry json.RawMessage) ([]byte, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(entry, &object); err != nil {
		return nil, err
	}
	if object["handle"] == nil {
		return nil, errors.New("agent entry has no handle")
	}
	if afterHandle == "" {
		start, end, err := declaredAgentsArrayBounds(data)
		if err != nil {
			return nil, err
		}
		updated := append([]byte(nil), data[:start]...)
		updated = append(updated, data[start:end]...)
		updated = append(updated, entry...)
		updated = append(updated, data[end:]...)
		return updated, nil
	}
	_, end, err := findDeclaredAgentSpan(data, afterHandle)
	if err != nil {
		return nil, err
	}
	updated := append([]byte(nil), data[:end]...)
	updated = append(updated, ',')
	updated = append(updated, entry...)
	updated = append(updated, data[end:]...)
	return updated, nil
}

func declaredAgentsArrayBounds(data []byte) (int, int, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil {
		return 0, 0, err
	}
	if delimiter, ok := token.(json.Delim); !ok || delimiter != '{' {
		return 0, 0, errors.New("declaration is not a JSON object")
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return 0, 0, err
		}
		if key != "agents" {
			if err := discardJSONValue(decoder); err != nil {
				return 0, 0, err
			}
			continue
		}
		array, err := decoder.Token()
		if err != nil {
			return 0, 0, err
		}
		if delimiter, ok := array.(json.Delim); !ok || delimiter != '[' {
			return 0, 0, errors.New("agents is not an array")
		}
		start := int(decoder.InputOffset())
		for decoder.More() {
			if err := discardJSONValue(decoder); err != nil {
				return 0, 0, err
			}
		}
		if _, err := decoder.Token(); err != nil {
			return 0, 0, err
		}
		return start, int(decoder.InputOffset()) - 1, nil
	}
	return 0, 0, errors.New("declaration has no agents array")
}

func replaceModelDeclarationCommand(data []byte, handle string, role bool, command []string) ([]byte, bool, error) {
	var agent []byte
	var prefix, suffix []byte
	if role {
		agent, prefix, suffix = data, nil, nil
	} else {
		start, end, err := findDeclaredAgentSpan(data, handle)
		if err != nil {
			return nil, false, err
		}
		agent, prefix, suffix = data[start:end], data[:start], data[end:]
	}
	start, end, err := jsonArrayBounds(agent)
	if err != nil {
		return nil, false, fmt.Errorf("model declaration command: %w", err)
	}
	encoded, err := json.Marshal(command)
	if err != nil {
		return nil, false, err
	}
	updated := append([]byte(nil), prefix...)
	updated = append(updated, agent[:start]...)
	updated = append(updated, encoded...)
	updated = append(updated, agent[end:]...)
	updated = append(updated, suffix...)
	return updated, !bytes.Equal(updated, data), nil
}

// findDeclaredAgentSpan finds an entry in the actual agents array rather than
// a same-named string elsewhere in the file. Decoder offsets preserve all
// whitespace and property order outside the selected command string array.
func findDeclaredAgentSpan(data []byte, handle string) (int, int, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil {
		return 0, 0, err
	}
	if delimiter, ok := token.(json.Delim); !ok || delimiter != '{' {
		return 0, 0, errors.New("declaration is not a JSON object")
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return 0, 0, err
		}
		if key != "agents" {
			if err := discardJSONValue(decoder); err != nil {
				return 0, 0, err
			}
			continue
		}
		array, err := decoder.Token()
		if err != nil {
			return 0, 0, err
		}
		if delimiter, ok := array.(json.Delim); !ok || delimiter != '[' {
			return 0, 0, errors.New("agents is not an array")
		}
		for decoder.More() {
			start := jsonValueStart(data, int(decoder.InputOffset()))
			var agent json.RawMessage
			if err := decoder.Decode(&agent); err != nil {
				return 0, 0, err
			}
			var identity struct {
				Handle string `json:"handle"`
			}
			if err := json.Unmarshal(agent, &identity); err != nil {
				return 0, 0, err
			}
			if identity.Handle == handle {
				return start, int(decoder.InputOffset()), nil
			}
		}
		return 0, 0, fmt.Errorf("handle %s has no entry in the agents array", handle)
	}
	return 0, 0, errors.New("declaration has no agents array")
}

func discardJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok || (delimiter != '{' && delimiter != '[') {
		return nil
	}
	for decoder.More() {
		if delimiter == '{' {
			if _, err := decoder.Token(); err != nil {
				return err
			}
		}
		if err := discardJSONValue(decoder); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}

func jsonArrayBounds(agent []byte) (int, int, error) {
	decoder := json.NewDecoder(bytes.NewReader(agent))
	decoder.UseNumber()
	if _, err := decoder.Token(); err != nil {
		return 0, 0, err
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return 0, 0, err
		}
		if key == "command" {
			start := jsonValueStart(agent, int(decoder.InputOffset()))
			var command any
			decoder.UseNumber()
			if err := decoder.Decode(&command); err != nil {
				return 0, 0, err
			}
			return start, int(decoder.InputOffset()), nil
		}
		if err := discardJSONValue(decoder); err != nil {
			return 0, 0, err
		}
	}
	return 0, 0, errors.New("command is absent")
}

func jsonValueStart(data []byte, offset int) int {
	offset = jsonNonSpace(data, offset)
	if offset < len(data) && (data[offset] == ':' || data[offset] == ',') {
		offset++
	}
	return jsonNonSpace(data, offset)
}

func jsonNonSpace(data []byte, offset int) int {
	for offset < len(data) && isJSONSpace(data[offset]) {
		offset++
	}
	return offset
}

func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\n' || b == '\r' || b == '\t'
}
