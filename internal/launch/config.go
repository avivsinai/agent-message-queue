package launch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

const (
	ProjectConfigSchema = 1
	LocalConfigSchema   = 1
	DefaultSessionName  = "collab"
	LayoutColumns       = "columns"
	LayoutMain          = "main"
	LauncherCMux        = "cmux"
	LauncherGhostty     = "ghostty"
	LauncherRex         = "rex"
	LauncherTMux        = "tmux"
	LauncherCommands    = "commands"
)

func knownLaunchers() []string {
	return []string{LauncherCMux, LauncherGhostty, LauncherRex, LauncherTMux, LauncherCommands}
}

type ProjectConfig struct {
	RecoverExitedSeats bool                      `json:"recover_exited_seats,omitempty"`
	Schema             int                       `json:"schema"`
	DefaultSession     string                    `json:"default_session"`
	Named              *bool                     `json:"named,omitempty"`
	Agents             []ProjectAgentConfig      `json:"agents"`
	Layout             LayoutIntent              `json:"layout"`
	Consultant         *ProjectConsultantConfig  `json:"consultant,omitempty"`
	Consultants        []ProjectConsultantConfig `json:"consultants,omitempty"`
}

type ProjectConsultantConfig struct {
	N       int    `json:"n,omitempty"`
	Program string `json:"program"`
	Model   string `json:"model"`
	Effort  string `json:"effort,omitempty"`
}

type ProjectAgentConfig struct {
	Handle string `json:"handle"`
	// Role names the role file this seat's command, adapter, env, resume
	// policy, initial input, resume input and wrapper come from. Parsing fills
	// those fields from the role, RoleFile with the path it was found at, and
	// RoleFileResolved with the file read through a symbolic link when that
	// file is elsewhere. The seat entry itself sets none of them.
	Role              string               `json:"role,omitempty"`
	RoleFile          string               `json:"-"`
	RoleFileResolved  string               `json:"-"`
	Adapter           string               `json:"adapter,omitempty"`
	Command           []string             `json:"command,omitempty"`
	Named             *bool                `json:"named,omitempty"`
	Env               map[string]string    `json:"env,omitempty"`
	Cwd               string               `json:"cwd,omitempty"`
	Worktree          *WorktreeDeclaration `json:"worktree,omitempty"`
	AdoptConversation string               `json:"adopt_conversation,omitempty"`
	ResumePolicy      ResumePolicy         `json:"resume_policy,omitempty"`
	InitialInput      *InitialInputRequest `json:"initial_input,omitempty"`
	ResumeInput       *InitialInputRequest `json:"resume_input,omitempty"`
	Wrapper           *Wrapper             `json:"wrapper,omitempty"`
}

func ResolveAgentNamed(agent, project *bool) bool {
	if agent != nil {
		return *agent
	}
	if project != nil {
		return *project
	}
	return true
}

func (cfg ProjectConfig) EffectiveAgentNamed(agent ProjectAgentConfig) bool {
	return ResolveAgentNamed(agent.Named, cfg.Named)
}

type LayoutIntent struct {
	Type string `json:"type"`
}

// LocalConfig is deliberately preference-only. Execution authority, roster,
// environment, cwd, bypass arguments, and session selection do not belong in
// this in-worktree file, even when the file is already tracked.
type LocalConfig struct {
	Schema             int      `json:"schema"`
	LauncherPreference []string `json:"launcher_preference"`
}

type ConfigAuthorityConflictError struct {
	Path  string
	Field string
}

func (e *ConfigAuthorityConflictError) Error() string {
	return fmt.Sprintf("configuration authority conflict: %s must not define %q", e.Path, e.Field)
}

var canonicalSessionPattern = regexp.MustCompile(`^[a-z0-9_][a-z0-9_-]*$`)

// ParseProjectConfig decodes the declaration read from declarationPath, the
// .amq/launch.json of a project, and resolves each seat's role before the
// seats are validated, so a plan built from the result is the resolved plan.
func ParseProjectConfig(declarationPath string, data []byte) (ProjectConfig, error) {
	if err := format.RejectDuplicateJSONKeysFold(data, "$"); err != nil {
		return ProjectConfig{}, fmt.Errorf("decode launch config: %w", err)
	}
	var cfg ProjectConfig
	if err := decodeStrictJSON(data, &cfg); err != nil {
		return ProjectConfig{}, fmt.Errorf("decode launch config: %w", err)
	}
	var fields struct {
		DefaultSession json.RawMessage              `json:"default_session"`
		Agents         []map[string]json.RawMessage `json:"agents"`
		Layout         json.RawMessage              `json:"layout"`
		Consultant     json.RawMessage              `json:"consultant"`
		Consultants    json.RawMessage              `json:"consultants"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return ProjectConfig{}, fmt.Errorf("inspect launch config fields: %w", err)
	}
	if err := rejectDuplicateConsultantKeys(data, fields.Consultant, fields.Consultants); err != nil {
		return ProjectConfig{}, err
	}
	if cfg.Consultant != nil && cfg.Consultants != nil {
		return ProjectConfig{}, fmt.Errorf("consultant and consultants are mutually exclusive")
	}
	if fields.DefaultSession == nil {
		cfg.DefaultSession = DefaultSessionName
	}
	if fields.Layout == nil {
		cfg.Layout.Type = LayoutColumns
	}
	for i, agentFields := range fields.Agents {
		if _, ok := agentFields["role"]; ok {
			if err := resolveSeatRole(declarationPath, &cfg.Agents[i], agentFields); err != nil {
				return ProjectConfig{}, err
			}
			continue
		}
		applySeatDefaults(&cfg.Agents[i], agentFields)
	}
	consultants, err := cfg.consultantAgents()
	if err != nil {
		return ProjectConfig{}, err
	}
	for _, consultant := range consultants {
		for _, agent := range cfg.Agents {
			if agent.Handle == consultant.Handle {
				return ProjectConfig{}, fmt.Errorf("declared agent handle %q is reserved for the consultant", consultant.Handle)
			}
		}
	}
	if err := cfg.Validate(); err != nil {
		return ProjectConfig{}, err
	}
	return cfg.withConsultantAgents()
}

// rejectDuplicateConsultantKeys is deliberately scoped to the consultant
// declaration. Changing duplicate-key behavior for every config object is a
// separate compatibility decision.
func rejectDuplicateConsultantKeys(data []byte, consultant, consultants json.RawMessage) error {
	for _, key := range []string{"consultant", "consultants"} {
		if err := rejectDuplicateObjectKey(data, key); err != nil {
			return err
		}
	}
	if len(consultant) != 0 && !bytes.Equal(consultant, []byte("null")) {
		if err := rejectDuplicateObjectKey(consultant, ""); err != nil {
			return err
		}
	}
	if len(consultants) == 0 || bytes.Equal(consultants, []byte("null")) {
		return nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(consultants, &entries); err != nil {
		return err
	}
	for _, entry := range entries {
		if err := rejectDuplicateObjectKey(entry, ""); err != nil {
			return err
		}
	}
	return nil
}

func rejectDuplicateObjectKey(data []byte, only string) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if delimiter, ok := token.(json.Delim); !ok || delimiter != '{' {
		return nil
	}
	seen := make(map[string]struct{})
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		key, ok := token.(string)
		if !ok {
			return fmt.Errorf("object key is not a string")
		}
		if only == "" || key == only {
			if _, exists := seen[key]; exists {
				return fmt.Errorf("duplicate %q key", key)
			}
			seen[key] = struct{}{}
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}

// applySeatDefaults fills the adapter from the command and the resume policy
// when the entry that supplies them, fields, does not set them.
func applySeatDefaults(agent *ProjectAgentConfig, fields map[string]json.RawMessage) {
	if _, ok := fields["adapter"]; !ok && len(agent.Command) > 0 {
		agent.Adapter = agent.Command[0]
	}
	if _, ok := fields["resume_policy"]; !ok {
		agent.ResumePolicy = ResumeEnabled
	}
}

func ParseLocalConfig(path string, data []byte) (LocalConfig, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return LocalConfig{}, fmt.Errorf("decode local launch config: %w", err)
	}
	for _, field := range []string{
		"recover_exited_seats", "agents", "default_session", "layout", "resume_policy", "command",
		"argv", "env", "cwd", "bypass_args", "trust", "root", "named",
	} {
		if _, ok := fields[field]; ok {
			return LocalConfig{}, &ConfigAuthorityConflictError{Path: path, Field: field}
		}
	}
	var cfg LocalConfig
	if err := decodeStrictJSON(data, &cfg); err != nil {
		return LocalConfig{}, fmt.Errorf("decode local launch config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return LocalConfig{}, err
	}
	return cfg, nil
}

func (cfg ProjectConfig) Validate() error {
	if cfg.Schema != ProjectConfigSchema {
		return fmt.Errorf("unsupported launch config schema %d", cfg.Schema)
	}
	if !canonicalSessionPattern.MatchString(cfg.DefaultSession) || strings.HasPrefix(cfg.DefaultSession, "-") {
		return fmt.Errorf("invalid default session %q", cfg.DefaultSession)
	}
	if len(cfg.Agents) == 0 {
		return fmt.Errorf("launch config requires at least one agent")
	}
	declarations := cfg.consultantDeclarations()
	seenConsultantNs := make(map[int]struct{}, len(declarations))
	legacyConsultant := false
	for i, consultant := range declarations {
		if consultant.N < 0 {
			return fmt.Errorf("consultants[%d]: invalid consultant n %d", i, consultant.N)
		}
		n := consultant.N
		if n == 0 {
			if legacyConsultant {
				return fmt.Errorf("consultants list allows at most one legacy consultant")
			}
			legacyConsultant = true
			n = 1
		}
		if _, exists := seenConsultantNs[n]; exists {
			return fmt.Errorf("duplicate consultant n %d", n)
		}
		seenConsultantNs[n] = struct{}{}
		if err := ValidSeatModel(consultant.Program, consultant.Model); err != nil {
			return fmt.Errorf("consultants[%d]: %w", i, err)
		}
		if err := validateSeatEffort(consultant.Program, consultant.Model, consultant.Effort); err != nil {
			return fmt.Errorf("consultants[%d]: %w", i, err)
		}
	}
	var err error
	cfg, err = cfg.withConsultantAgents()
	if err != nil {
		return fmt.Errorf("consultant: %w", err)
	}
	seen := make(map[string]struct{}, len(cfg.Agents))
	worktreePaths := make(map[string]struct{})
	adoptions := make(map[string]string)
	for i, agent := range cfg.Agents {
		if !canonicalSessionPattern.MatchString(agent.Handle) || strings.HasPrefix(agent.Handle, "-") {
			return fmt.Errorf("agent %d has invalid handle %q", i, agent.Handle)
		}
		if _, ok := seen[agent.Handle]; ok {
			return fmt.Errorf("duplicate agent handle %q", agent.Handle)
		}
		seen[agent.Handle] = struct{}{}
		if agent.Worktree != nil {
			path := agent.Worktree.Path
			if err := agent.Worktree.Validate(); err != nil {
				return fmt.Errorf("agent %q: %w", agent.Handle, err)
			}
			if _, exists := worktreePaths[path]; exists {
				return fmt.Errorf("agent %q: %w", agent.Handle, worktreeError("worktree_path_duplicate", "worktree path %q is declared more than once", path))
			}
			worktreePaths[path] = struct{}{}
		}
		if agent.AdoptConversation != "" {
			key := agent.Adapter + "\x00" + agent.AdoptConversation
			if other := adoptions[key]; other != "" {
				return fmt.Errorf("agents %q and %q cannot adopt the same native conversation", other, agent.Handle)
			}
			adoptions[key] = agent.Handle
		}
		if err := agent.validateExecution(); err != nil {
			// The fields that failed come from the role file, so the repair
			// belongs there.
			if agent.RoleFile != "" {
				return fmt.Errorf("%s: %w", agent.roleFileLabel(), err)
			}
			return err
		}
	}
	return ValidateLayoutIntent(cfg.Layout.Type)
}

// validateExecution checks the fields that a seat entry or its role supplies.
func (agent ProjectAgentConfig) validateExecution() error {
	if agent.Worktree != nil && strings.TrimSpace(agent.Cwd) != "" {
		return worktreeError("worktree_conflicts_with_cwd", "agent %q cannot declare both worktree and cwd", agent.Handle)
	}
	if agent.Adapter == "" {
		return fmt.Errorf("agent %q has no adapter", agent.Handle)
	}
	if len(agent.Command) == 0 || (agent.Adapter != ACPProvider && !adapterExecutableMatches(agent.Adapter, agent.Command[0])) {
		return fmt.Errorf("agent %q command must select its adapter-known executable; declare the program in the user alias file and use its name as the adapter", agent.Handle)
	}
	for _, arg := range agent.Command {
		if arg == "" || strings.ContainsRune(arg, 0) {
			return fmt.Errorf("agent %q command contains an invalid argument", agent.Handle)
		}
	}
	if agent.AdoptConversation != "" && !validUUID(agent.AdoptConversation) {
		return fmt.Errorf("agent %q has invalid adopt_conversation %q; want a canonical native UUID", agent.Handle, agent.AdoptConversation)
	}
	if agent.InitialInput != nil {
		if agent.InitialInput.Kind != InitialInputArgument && agent.InitialInput.Kind != InitialInputFile {
			return fmt.Errorf("agent %q initial input kind is unsupported", agent.Handle)
		}
		if !validDigest(agent.InitialInput.SHA256) || strings.ContainsRune(agent.InitialInput.Value, 0) {
			return fmt.Errorf("agent %q initial input is invalid", agent.Handle)
		}
	}
	if agent.ResumeInput != nil {
		if agent.ResumeInput.Kind != InitialInputArgument {
			return fmt.Errorf("agent %q resume input kind is unsupported", agent.Handle)
		}
		if !validDigest(agent.ResumeInput.SHA256) || strings.ContainsRune(agent.ResumeInput.Value, 0) {
			return fmt.Errorf("agent %q resume input is invalid", agent.Handle)
		}
	}
	if agent.Wrapper != nil {
		if err := agent.Wrapper.Validate(); err != nil {
			return fmt.Errorf("agent %q wrapper: %w", agent.Handle, err)
		}
	}
	if agent.ResumePolicy != ResumeEnabled && agent.ResumePolicy != ResumeFresh && agent.ResumePolicy != ResumeDisabled {
		return fmt.Errorf("agent %q has invalid resume policy %q", agent.Handle, agent.ResumePolicy)
	}
	if agent.ResumeInput != nil && agent.ResumePolicy != ResumeEnabled {
		return fmt.Errorf("agent %q resume input requires resume_policy %q", agent.Handle, ResumeEnabled)
	}
	provider := ProviderForExecutable(agent.Adapter)
	if provider == "" {
		provider = agent.Adapter
	}
	if agent.ResumeInput != nil && !supportsResumeInput(provider) {
		return fmt.Errorf("agent %q provider %q does not support resume input", agent.Handle, agent.Adapter)
	}
	if agent.Adapter == ACPProvider && agent.ResumePolicy == ResumeEnabled {
		return fmt.Errorf("agent %q: the ACP host resumes its own session; use resume_policy %q", agent.Handle, ResumeFresh)
	}
	if agent.Adapter == ACPProvider && agent.Wrapper != nil {
		return fmt.Errorf("agent %q: an acp seat runs amq-acp as its wrapper and takes no other", agent.Handle)
	}
	return nil
}

func (cfg ProjectConfig) consultantDeclarations() []ProjectConsultantConfig {
	if cfg.Consultant != nil {
		return []ProjectConsultantConfig{*cfg.Consultant}
	}
	return cfg.Consultants
}

// HasConsultants reports declaration authority, never a seat's handle.
func (cfg ProjectConfig) HasConsultants() bool {
	return len(cfg.consultantDeclarations()) != 0
}

// HasLegacyConsultant reports the one no-n declaration, whose handle remains
// stable even when numbered consultants coexist with it.
func (cfg ProjectConfig) HasLegacyConsultant() bool {
	return slices.ContainsFunc(cfg.consultantDeclarations(), func(consultant ProjectConsultantConfig) bool {
		return consultant.N == 0
	})
}

// ConsultantNs returns the explicit identities declared for this launch.
// The legacy no-n form returns nil and keeps its legacy placement encoding.
func (cfg ProjectConfig) ConsultantNs() []int {
	declarations := cfg.consultantDeclarations()
	var ns []int
	for _, consultant := range declarations {
		if consultant.N > 0 {
			ns = append(ns, consultant.N)
		}
	}
	return ns
}

func (cfg ProjectConfig) consultantAgents() ([]ProjectAgentConfig, error) {
	declarations := cfg.consultantDeclarations()
	agents := make([]ProjectAgentConfig, 0, len(declarations))
	for _, consultant := range declarations {
		handle := cfg.DefaultSession + "-consultant"
		if consultant.N > 0 {
			handle = fmt.Sprintf("%s-consultant-%d", cfg.DefaultSession, consultant.N)
		}
		command := []string{consultant.Program, "--model", consultant.Model}
		effortArgs, err := seatEffortArgs(consultant.Program, consultant.Effort)
		if err != nil {
			return nil, err
		}
		command = append(command, effortArgs...)
		agents = append(agents, ProjectAgentConfig{
			Handle: handle, Adapter: consultant.Program, Command: command, ResumePolicy: ResumeEnabled,
		})
	}
	return agents, nil
}

// withConsultantAgents inserts seats derived only from the consultant fields.
// An exact derived prefix makes normalization idempotent without name matching.
func (cfg ProjectConfig) withConsultantAgents() (ProjectConfig, error) {
	consultants, err := cfg.consultantAgents()
	if err != nil || len(consultants) == 0 {
		return cfg, err
	}
	if len(cfg.Agents) > len(consultants) && reflect.DeepEqual(cfg.Agents[1:1+len(consultants)], consultants) {
		return cfg, nil
	}
	cfg.Agents = slices.Insert(slices.Clone(cfg.Agents), 1, consultants...)
	return cfg, nil
}

// DeclaredAgents removes only the exact seats derived from consultant config.
// Ordinary agents with consultant-like handles remain ordinary agents.
func (cfg ProjectConfig) DeclaredAgents() ([]ProjectAgentConfig, error) {
	agents := slices.Clone(cfg.Agents)
	consultants, err := cfg.consultantAgents()
	if err != nil || len(consultants) == 0 {
		return agents, err
	}
	if len(agents) > len(consultants) && reflect.DeepEqual(agents[1:1+len(consultants)], consultants) {
		agents = slices.Delete(agents, 1, 1+len(consultants))
	}
	return agents, nil
}

// ValidateLayoutIntent rejects a layout outside the committed grammar.
// It is shared by the committed declaration and the setup command.
func ValidateLayoutIntent(layout string) error {
	if layout != LayoutColumns && layout != LayoutMain {
		return fmt.Errorf("unsupported --layout %q; accepted layouts: %s, %s", layout, LayoutColumns, LayoutMain)
	}
	return nil
}

func adapterExecutableMatches(adapter, executable string) bool {
	if executable == adapter {
		return true
	}
	return cursorExecutableAlias(adapter) && cursorExecutableAlias(executable)
}

func cursorExecutableAlias(executable string) bool {
	if filepath.Base(executable) != executable {
		return false
	}
	return ProviderForExecutable(executable) == CursorProvider
}

func (cfg LocalConfig) Validate() error {
	if cfg.Schema != LocalConfigSchema {
		return fmt.Errorf("unsupported local launch config schema %d", cfg.Schema)
	}
	if len(cfg.LauncherPreference) == 0 {
		return fmt.Errorf("local launch config requires a launcher preference")
	}
	seen := make(map[string]struct{}, len(cfg.LauncherPreference))
	for _, launcher := range cfg.LauncherPreference {
		if !slices.Contains(knownLaunchers(), launcher) {
			return fmt.Errorf("unsupported launcher preference %q", launcher)
		}
		if _, ok := seen[launcher]; ok {
			return fmt.Errorf("duplicate launcher preference %q", launcher)
		}
		seen[launcher] = struct{}{}
	}
	if _, ok := seen[LauncherCommands]; !ok {
		return fmt.Errorf("launcher preference must include %q fallback", LauncherCommands)
	}
	return nil
}

// MarshalProjectConfig writes the declaration form of cfg: a seat that names a
// role is written without the fields its role supplies, so the role file stays
// the one place they are declared. Validate requires adapter, command and
// resume_policy on every seat, so their omitempty tags drop them only here.
func MarshalProjectConfig(cfg ProjectConfig) ([]byte, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	declared := cfg
	var err error
	declared.Agents, err = cfg.DeclaredAgents()
	if err != nil {
		return nil, err
	}
	for i := range declared.Agents {
		if agent := &declared.Agents[i]; agent.Role != "" {
			agent.Adapter, agent.Command, agent.Env, agent.ResumePolicy = "", nil, nil, ""
			agent.InitialInput, agent.ResumeInput, agent.Wrapper = nil, nil, nil
		}
	}
	return marshalConfig(declared)
}

func MarshalLocalConfig(cfg LocalConfig) ([]byte, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return marshalConfig(cfg)
}

func marshalConfig(value any) ([]byte, error) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func decodeStrictJSON(data []byte, target any) error {
	return decodeStrictJSONWithTrailingError(data, target, "trailing JSON value")
}

func decodeStrict(data []byte, target any) error {
	return decodeStrictJSONWithTrailingError(data, target, "multiple JSON values")
}

func decodeStrictJSONWithTrailingError(data []byte, target any, trailingError string) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return fmt.Errorf("%s", trailingError)
		}
		return err
	}
	return nil
}
