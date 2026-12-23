package launch

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

// piMinimumVersion is the oldest pi release whose --session-id flag uses an
// exact project session ID, reopening it when present and creating it when
// missing. Older or non-release versions are refused.
const piMinimumVersion = "1.2.0"

// piVerifiedVersion is the newest pi release on which the mint and resume
// contract was verified live. It is informational only.
const piVerifiedVersion = "1.2.0"

type PiAdapter struct {
	executable string
	probe      commandProbe
	logf       func(string, ...any)
}

func NewPiAdapter(executable string) *PiAdapter {
	return &PiAdapter{executable: executable, probe: systemCommandProbe{}, logf: log.Printf}
}

func (adapter *PiAdapter) Name() string      { return PiProvider }
func (adapter *PiAdapter) Mode() AdapterMode { return AdapterModeMint }

func (adapter *PiAdapter) ValidateCommittedConfig(request CommittedConfigRequest) error {
	return validateCommittedConfig(request, piEnvRules(), piArgRules(), piBypassArgs())
}

func (adapter *PiAdapter) Capabilities(ctx context.Context) AdapterCapabilities {
	result := AdapterCapabilities{Provider: PiProvider, Mode: adapter.Mode()}
	executable, err := adapter.probe.LookPath(adapter.executable)
	if err != nil {
		result.Reason = "executable_not_found"
		return result
	}
	if ProviderForExecutable(adapter.executable) != PiProvider {
		provider, err := ManagedProvider(adapter.executable)
		if err != nil {
			result.Reason = err.Error()
			return result
		}
		if provider != PiProvider {
			result.Reason = "executable_not_declared_as_pi"
			return result
		}
	} else {
		version, err := adapter.probe.Output(ctx, executable, "--version")
		if err != nil {
			result.Reason = "version_probe_failed"
			return result
		}
		result.ProviderVersion = strings.TrimSpace(string(version))
		if !releaseAtLeast(result.ProviderVersion, piMinimumVersion) {
			result.Reason = "provider_version_unsupported"
			return result
		}
		help, err := adapter.probe.Output(ctx, executable, "--help")
		if err != nil || !grokHelpHasFlag(string(help), "--session-id") {
			result.Reason = "identity_flags_unsupported"
			return result
		}
	}
	result.Available = true
	result.Executable = executable
	result.Fresh = true
	result.Resume = true
	return result
}

// PlanFresh mints a session ID for this seat from the launch nonce and the
// handle, so seats of one launch never share a pi session. pi persists the
// session only after its first turn.
func (adapter *PiAdapter) PlanFresh(request PlanRequest) (AgentPlan, error) {
	executable, err := validatePlanRequest(request, adapter.executable, PiProvider, piEnvRules(), piArgRules(), piBypassArgs())
	if err != nil {
		return AgentPlan{}, err
	}
	// pi reads an argument that begins with @ as a file to attach, so such
	// initial input would not be the approved text.
	if request.InitialInput != nil && strings.HasPrefix(request.InitialInput.Value, "@") {
		return AgentPlan{}, fmt.Errorf("pi initial input must not begin with '@'")
	}
	sessionID := mintSessionID(PiProvider, request.LaunchNonce, request.Handle)
	argv := append([]string{executable}, request.CommittedArgs...)
	argv, approval, err := adapter.appendPiApproval(argv, request)
	if err != nil {
		return AgentPlan{}, err
	}
	if request.ApprovePi && !piUserTrustOverride(request.BypassArgs) {
		request.EnvOverlay = pinPiAgentDir(request.EnvOverlay, approval.configDir)
	}
	argv = append(argv, request.BypassArgs...)
	argv = append(argv, "--extension", StartupSignalPlaceholder)
	extensionIndex := len(argv) - 1
	argv = append(argv, "--session-id", sessionID)
	plan := AgentPlan{
		Handle: request.Handle, Argv: argv, EnvOverlay: piAgentEnvironment(request.EnvOverlay, sessionID), Cwd: request.Cwd,
		AdapterMode: AdapterModeMint, ResumePolicy: request.ResumePolicy,
		LaunchNonce: request.LaunchNonce, ConversationID: sessionID,
		DynamicArgv: []DynamicArg{
			{Index: extensionIndex, Kind: DynamicArgPiStartupExtension},
			{Index: len(argv) - 1, Kind: DynamicArgConversationID},
		},
		ConversationEnv: []string{sessionguard.PiSessionEnv},
	}
	if err := appendInitialInput(&plan, request.InitialInput, InputSourceInitial); err != nil {
		return AgentPlan{}, err
	}
	if err := ValidateAdapterPlan(adapter, plan); err != nil {
		return AgentPlan{}, err
	}
	return plan, nil
}

// PlanResume reopens the exact session ID in the seat's cwd. pi's
// --session-id never matches a prefix; a seat that took no turn has no
// session file yet, and pi creates it under the same ID.
func (adapter *PiAdapter) PlanResume(request ResumeRequest) (AgentPlan, error) {
	if err := validateResumeInput(request.PlanRequest, PiProvider); err != nil {
		return AgentPlan{}, err
	}
	if request.ResumePolicy != ResumeEnabled {
		return AgentPlan{}, fmt.Errorf("resume plan requires resume policy %q", ResumeEnabled)
	}
	if err := validateConversation(request.Conversation, PiProvider); err != nil {
		return AgentPlan{}, err
	}
	executable, err := validatePlanRequest(request.PlanRequest, adapter.executable, PiProvider, piEnvRules(), piArgRules(), piBypassArgs())
	if err != nil {
		return AgentPlan{}, err
	}
	argv := append([]string{executable}, request.CommittedArgs...)
	argv, approval, err := adapter.appendPiApproval(argv, request.PlanRequest)
	if err != nil {
		return AgentPlan{}, err
	}
	if request.ApprovePi && !piUserTrustOverride(request.BypassArgs) {
		request.EnvOverlay = pinPiAgentDir(request.EnvOverlay, approval.configDir)
	}
	argv = append(argv, request.BypassArgs...)
	argv = append(argv, "--extension", StartupSignalPlaceholder)
	extensionIndex := len(argv) - 1
	argv = append(argv, "--session-id", request.Conversation.ID)
	plan := AgentPlan{
		Handle: request.Handle, Argv: argv, EnvOverlay: piAgentEnvironment(request.EnvOverlay, request.Conversation.ID), Cwd: request.Cwd,
		AdapterMode: AdapterModeMint, ResumePolicy: request.ResumePolicy,
		LaunchNonce: request.LaunchNonce, ConversationID: request.Conversation.ID,
		DynamicArgv: []DynamicArg{
			{Index: extensionIndex, Kind: DynamicArgPiStartupExtension},
			{Index: len(argv) - 1, Kind: DynamicArgConversationID},
		},
		ConversationEnv: []string{sessionguard.PiSessionEnv},
	}
	if err := appendInitialInput(&plan, request.ResumeInput, InputSourceResume); err != nil {
		return AgentPlan{}, err
	}
	if err := ValidateAdapterPlan(adapter, plan); err != nil {
		return AgentPlan{}, err
	}
	return plan, nil
}

func (adapter *PiAdapter) CaptureIdentity(CaptureRequest) CaptureResult {
	return CaptureResult{State: CaptureUnsupported, Reason: CaptureReasonAdapterMintsIdentity}
}

func piAgentEnvironment(overlay map[string]string, sessionID string) map[string]string {
	env := cloneEnv(overlay)
	if env == nil {
		env = map[string]string{}
	}
	env[sessionguard.PiSessionEnv] = sessionID
	return env
}

func piEnvRules() map[string]valueRule { return seatStatusEnvRules() }

var piModelValue = regexp.MustCompile(`^[A-Za-z0-9_.@+:/-]{1,128}$`).MatchString

func validPiModel(value string) bool {
	return !strings.HasPrefix(value, "-") && piModelValue(value)
}

func piArgRules() map[string]argumentRule {
	return map[string]argumentRule{"--model": {value: true, validate: validPiModel}}
}

type piApprovalRequiresOperatorError struct{ arg string }

func (err *piApprovalRequiresOperatorError) Error() string {
	return fmt.Sprintf("pi %s cannot approve project code; use operator --approve-pi", err.arg)
}

func validatePiStaticApprovalArgs(args []string) error {
	for _, arg := range args {
		if arg == "--approve" || arg == "-a" {
			return &piApprovalRequiresOperatorError{arg: arg}
		}
	}
	return nil
}

// Only denial flags are declarative. Approval comes from --approve-pi or
// approve_pi so AMQ can check the operator's saved trust decision.
func piBypassArgs() map[string]struct{} {
	return map[string]struct{}{"--no-approve": {}, "-na": {}}
}
