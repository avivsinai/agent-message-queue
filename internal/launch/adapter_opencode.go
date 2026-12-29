package launch

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// OpenCodeProvider names the first-class launch adapter for OpenCode served
// through amq-acp host (`amq-acp host -- <opencode-or-wrapper> acp`).
const OpenCodeProvider = "opencode"

// openCodeACPSubcommand is the OpenCode subcommand that speaks ACP over stdio.
const openCodeACPSubcommand = "acp"

// OpenCodeAdapter plans `amq-acp host -- <invocation>` for OpenCode,
// preserving any configured wrapper argv prefix (for example
// `fury-agent opencode acp` or `fury-opencode acp`) identically during both
// capability detection and launch planning.
type OpenCodeAdapter struct {
	amq     string
	command []string
	probe   commandProbe
	// host and projectRoot are set by prepareCompanion before any probe runs
	// in launch reconciliation; nothing executes or plans another companion.
	host              string
	projectRoot       string
	companionPrepared bool
}

// NewOpenCodeAdapter builds an OpenCode launch adapter. amqExecutable is the
// running amq binary (the sibling amq-acp is preferred over PATH). Optional
// command args preserve a configured wrapper/invocation prefix; omitting them
// defaults to `opencode acp`.
func NewOpenCodeAdapter(amqExecutable string, command ...string) *OpenCodeAdapter {
	return &OpenCodeAdapter{
		amq:     amqExecutable,
		command: NormalizeOpenCodeCommand(command),
		probe:   systemCommandProbe{},
	}
}

// NormalizeOpenCodeCommand preserves a configured OpenCode invocation
// (including any wrapper argv prefix) and appends the `acp` subcommand only
// when no `acp` argument is already present after the executable.
func NormalizeOpenCodeCommand(command []string) []string {
	if len(command) == 0 {
		return []string{OpenCodeProvider, openCodeACPSubcommand}
	}
	normalized := slices.Clone(command)
	if !slices.Contains(normalized[1:], openCodeACPSubcommand) {
		normalized = append(normalized, openCodeACPSubcommand)
	}
	return normalized
}

func (adapter *OpenCodeAdapter) Name() string      { return OpenCodeProvider }
func (adapter *OpenCodeAdapter) Mode() AdapterMode { return AdapterModeUnsupported }

// ValidateCommittedConfig admits OpenCode invocations (including configured
// wrapper prefixes, which the plan trust digest binds byte for byte) plus the
// common environment and cwd rules.
func (adapter *OpenCodeAdapter) ValidateCommittedConfig(request CommittedConfigRequest) error {
	if err := validateSeatStatusProvider(request.EnvOverlay, OpenCodeProvider); err != nil {
		return err
	}
	return validateCommittedConfig(CommittedConfigRequest{ProjectRoot: request.ProjectRoot, Cwd: request.Cwd, EnvOverlay: request.EnvOverlay}, commonCommittedEnvRules(), nil, nil)
}

// prepareCompanion resolves amq-acp beside the amq executable (else through
// PATH) and refuses one inside the project, before anything executes it.
func (adapter *OpenCodeAdapter) prepareCompanion(projectRoot, amqExecutable string) error {
	adapter.host = ""
	adapter.projectRoot = projectRoot
	adapter.companionPrepared = true
	if strings.TrimSpace(amqExecutable) == "" {
		amqExecutable = adapter.amq
	}
	path, err := acpHostPath(amqExecutable, adapter.probe)
	if err != nil {
		return err
	}
	host, err := resolveExternalExecutable(path, projectRoot, acpHostCommand, false)
	if err != nil {
		return err
	}
	adapter.host = host
	return nil
}

// prepareSeatCommand binds the current seat's declared command before
// Capabilities runs so detection and launch always probe the exact same
// invocation (including per-seat wrapper prefixes).
func (adapter *OpenCodeAdapter) prepareSeatCommand(command []string) {
	if len(command) > 0 {
		adapter.command = NormalizeOpenCodeCommand(command)
	}
}

type openCodeACPCheckResult struct {
	ProtocolVersion int `json:"protocol_version"`
	AgentInfo       struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"agent_info"`
	LoadSession bool `json:"load_session"`
}

func (adapter *OpenCodeAdapter) Capabilities(ctx context.Context) AdapterCapabilities {
	result := AdapterCapabilities{Provider: OpenCodeProvider, Mode: adapter.Mode()}
	host := adapter.host
	if host == "" {
		if adapter.companionPrepared {
			result.Reason = "companion_unvalidated"
			return result
		}
		path, err := acpHostPath(adapter.amq, adapter.probe)
		if err != nil {
			result.Reason = "companion_not_found"
			return result
		}
		host = path
	}

	cmd := NormalizeOpenCodeCommand(adapter.command)
	executable, err := adapter.resolveCommandExecutable(cmd[0])
	if err != nil {
		result.Reason = "executable_not_found"
		return result
	}

	checkArgs := append([]string{"host", "--check", "--", executable}, cmd[1:]...)
	raw, err := adapter.probe.Output(ctx, host, checkArgs...)
	if err != nil {
		result.Reason = "acp_check_failed"
		return result
	}
	var check openCodeACPCheckResult
	if err := json.Unmarshal(raw, &check); err != nil || check.ProtocolVersion != 1 {
		result.Reason = "acp_protocol_unsupported"
		return result
	}
	result.Available = true
	result.Executable = executable
	result.ProviderVersion = strings.TrimSpace(check.AgentInfo.Version)
	result.Fresh = true
	return result
}

func (adapter *OpenCodeAdapter) resolveCommandExecutable(executable string) (string, error) {
	if adapter.projectRoot != "" {
		return resolveExternalExecutable(executable, adapter.projectRoot, OpenCodeProvider, false)
	}
	return adapter.probe.LookPath(executable)
}

func (adapter *OpenCodeAdapter) PlanFresh(request PlanRequest) (AgentPlan, error) {
	if !validUUID(request.LaunchNonce) {
		return AgentPlan{}, fmt.Errorf("launch nonce must be a UUID")
	}
	if request.ResumePolicy != ResumeFresh && request.ResumePolicy != ResumeDisabled {
		return AgentPlan{}, fmt.Errorf("the ACP host resumes its own session; use resume_policy %q", ResumeFresh)
	}
	if len(request.BypassArgs) != 0 {
		return AgentPlan{}, fmt.Errorf("opencode seat takes no operator bypass arguments")
	}
	if request.InitialInput != nil {
		return AgentPlan{}, fmt.Errorf("initial input is unsupported for an opencode seat")
	}
	if request.ResumeInput != nil {
		return AgentPlan{}, fmt.Errorf("resume input is unsupported for an opencode seat")
	}
	if adapter.host == "" {
		return AgentPlan{}, fmt.Errorf("%s is not validated for this project", acpHostCommand)
	}
	cmd := request.Command
	if len(cmd) == 0 {
		cmd = adapter.command
	}
	cmd = NormalizeOpenCodeCommand(cmd)
	agent, err := resolveExternalExecutable(cmd[0], request.ProjectRoot, OpenCodeProvider, false)
	if err != nil {
		return AgentPlan{}, err
	}
	if err := validateCommittedEnv(request.EnvOverlay, commonCommittedEnvRules()); err != nil {
		return AgentPlan{}, err
	}
	if err := validatePlanWorkingDirectory(request); err != nil {
		return AgentPlan{}, err
	}
	plan := AgentPlan{
		Handle: request.Handle, Argv: append([]string{agent}, cmd[1:]...), EnvOverlay: cloneEnv(request.EnvOverlay),
		Cwd: request.Cwd, AdapterMode: AdapterModeUnsupported, ResumePolicy: request.ResumePolicy, LaunchNonce: request.LaunchNonce,
	}
	plan, err = applyWrapper(plan, acpHostWrapper(adapter.host))
	if err != nil {
		return AgentPlan{}, err
	}
	if err := ValidateAdapterPlan(adapter, plan); err != nil {
		return AgentPlan{}, err
	}
	return plan, nil
}

func (adapter *OpenCodeAdapter) PlanResume(ResumeRequest) (AgentPlan, error) {
	return AgentPlan{}, fmt.Errorf("the ACP host resumes its own session; use resume_policy %q", ResumeFresh)
}

func (adapter *OpenCodeAdapter) CaptureIdentity(CaptureRequest) CaptureResult {
	return CaptureResult{State: CaptureUnsupported, Reason: CaptureReasonEvidenceSource}
}

// inboxReason marks a seat whose process consumes its own inbox: launch runs
// it with wake disabled and this audit reason.
func (adapter *OpenCodeAdapter) inboxReason() string { return acpNoWakeReason }
