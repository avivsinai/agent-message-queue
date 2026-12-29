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

// OpenCodeAdapter plans `amq-acp host -- <invocation>` for OpenCode. A
// configured wrapper argv prefix is bound by the plan trust digest and is never
// executed by a capability probe before that trust decision.
type OpenCodeAdapter struct {
	amq     string
	command []string
	probe   commandProbe
	// host and projectRoot are set by prepareCompanion before any probe runs
	// in launch reconciliation; nothing executes or plans another companion.
	host        string
	projectRoot string
}

// DefaultOpenCodeCommand returns the invocation AMQ writes for a new OpenCode
// seat. A command read from a user declaration is never normalized or rewritten.
func DefaultOpenCodeCommand() []string {
	return []string{OpenCodeProvider, openCodeACPSubcommand}
}

// NewOpenCodeAdapter builds an OpenCode launch adapter. amqExecutable is the
// running amq binary (the sibling amq-acp is preferred over PATH). Optional
// command args preserve a configured wrapper/invocation prefix; omitting them
// uses AMQ's default invocation.
func NewOpenCodeAdapter(amqExecutable string, command ...string) *OpenCodeAdapter {
	if len(command) == 0 {
		command = DefaultOpenCodeCommand()
	}
	return &OpenCodeAdapter{
		amq:     amqExecutable,
		command: slices.Clone(command),
		probe:   systemCommandProbe{},
	}
}

func validateOpenCodeCommand(command []string) error {
	if len(command) == 0 || command[len(command)-1] != openCodeACPSubcommand {
		return fmt.Errorf("opencode command is missing the acp subcommand; command must end with %q", openCodeACPSubcommand)
	}
	return nil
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
	if err := validateOpenCodeCommand(request.Args); err != nil {
		return err
	}
	return validateCommittedConfig(CommittedConfigRequest{ProjectRoot: request.ProjectRoot, Cwd: request.Cwd, EnvOverlay: request.EnvOverlay}, commonCommittedEnvRules(), nil, nil)
}

// prepareCompanion resolves amq-acp beside the amq executable (else through
// PATH) and refuses one inside the project, before anything executes it.
func (adapter *OpenCodeAdapter) prepareCompanion(projectRoot, amqExecutable string) error {
	adapter.host = ""
	adapter.projectRoot = projectRoot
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
// Capabilities looks it up. The declaration is cloned without normalization.
func (adapter *OpenCodeAdapter) prepareSeatCommand(command []string) {
	adapter.command = slices.Clone(command)
}

// Capabilities validates only AMQ's companion and the declared executable's
// presence. The ACP handshake belongs to amq-acp host after launch trust.
func (adapter *OpenCodeAdapter) Capabilities(ctx context.Context) AdapterCapabilities {
	result := AdapterCapabilities{Provider: OpenCodeProvider, Mode: adapter.Mode()}
	if adapter.host == "" {
		result.Reason = "companion_unvalidated"
		return result
	}
	if err := validateOpenCodeCommand(adapter.command); err != nil {
		result.Reason = err.Error()
		return result
	}
	executable, err := adapter.resolveCommandExecutable(adapter.command[0])
	if err != nil {
		result.Reason = "executable_not_found"
		return result
	}
	version, err := adapter.probe.Output(ctx, adapter.host, "--version")
	if err != nil || strings.TrimSpace(string(version)) == "" {
		result.Reason = "version_probe_failed"
		return result
	}
	result.Available = true
	result.Executable = executable
	result.ProviderVersion = strings.TrimSpace(string(version))
	result.Fresh = true
	return result
}

// SetupCapabilities may handshake AMQ's own default OpenCode invocation after
// validating both executables against the project. A configured command never
// takes this path: launch.json is not setup's command authority.
func (adapter *OpenCodeAdapter) SetupCapabilities(ctx context.Context, projectRoot string) AdapterCapabilities {
	result := AdapterCapabilities{Provider: OpenCodeProvider, Mode: adapter.Mode()}
	if err := adapter.prepareCompanion(projectRoot, adapter.amq); err != nil {
		result.Reason = err.Error()
		return result
	}
	if !slices.Equal(adapter.command, DefaultOpenCodeCommand()) {
		return adapter.Capabilities(ctx)
	}
	executable, err := adapter.resolveCommandExecutable(adapter.command[0])
	if err != nil {
		result.Reason = err.Error()
		return result
	}
	raw, err := adapter.probe.Output(ctx, adapter.host, "host", "--check", "--", executable, openCodeACPSubcommand)
	if err != nil {
		result.Reason = "acp_check_failed"
		return result
	}
	var check struct {
		ProtocolVersion int `json:"protocol_version"`
		AgentInfo       struct {
			Version string `json:"version"`
		} `json:"agent_info"`
	}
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
	if err := validateOpenCodeCommand(cmd); err != nil {
		return AgentPlan{}, err
	}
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
