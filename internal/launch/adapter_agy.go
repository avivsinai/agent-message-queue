package launch

import (
	"context"
	"fmt"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/harness"
)

// AgyInitVerifiedVersion is the installed release whose headless init and
// exact interactive --conversation reopen were exercised end to end.
const AgyInitVerifiedVersion = "1.5.20"

type AgyAdapter struct {
	executable string
	probe      commandProbe
}

func NewAgyAdapter(executable string) *AgyAdapter {
	return &AgyAdapter{executable: executable, probe: systemCommandProbe{}}
}

func (adapter *AgyAdapter) Name() string      { return harness.Agy }
func (adapter *AgyAdapter) Mode() AdapterMode { return AdapterModeCapture }

func (adapter *AgyAdapter) ValidateCommittedConfig(request CommittedConfigRequest) error {
	if err := validateSeatStatusProvider(request.EnvOverlay, AgyProvider); err != nil {
		return err
	}
	return validateCommittedConfig(request, agyEnvRules(), agyArgRules(), agyBypassArgs())
}

func (adapter *AgyAdapter) Capabilities(ctx context.Context) AdapterCapabilities {
	result := AdapterCapabilities{Provider: harness.Agy, Mode: AdapterModeCapture}
	executable, err := adapter.probe.LookPath(adapter.executable)
	if err != nil {
		result.Reason = "executable_not_found"
		return result
	}
	version, err := adapter.probe.Output(ctx, executable, "--version")
	if err != nil {
		result.Reason = "version_probe_failed"
		return result
	}
	if fields := strings.Fields(string(version)); len(fields) == 1 && isStrictRelease(fields[0]) {
		result.ProviderVersion = fields[0]
	} else {
		result.Reason = "identity_contract_unsupported"
		return result
	}
	help, err := adapter.probe.Output(ctx, executable, "--help")
	if err != nil || !grokHelpHasFlag(string(help), "--conversation") ||
		!grokHelpHasFlag(string(help), "--input-format") || !grokHelpHasFlag(string(help), "--output-format") {
		result.Reason = "identity_contract_unsupported"
		return result
	}
	result.Available = true
	result.Executable = executable
	// The generic headless parser is the acquisition implementation. Its
	// evidence is recorded only after launch has actually run it.
	result.Capture = result.ProviderVersion != ""
	result.Resume = releaseAtLeast(result.ProviderVersion, AgyInitVerifiedVersion)
	result.Fresh = result.Resume
	return result
}

func (adapter *AgyAdapter) PlanFresh(request PlanRequest) (AgentPlan, error) {
	executable, err := validatePlanRequest(request, adapter.executable, harness.Agy, agyEnvRules(), agyArgRules(), agyBypassArgs())
	if err != nil {
		return AgentPlan{}, err
	}
	argv := append([]string{executable}, request.CommittedArgs...)
	argv = append(argv, request.BypassArgs...)
	argv = append(argv, "--conversation", preSpawnConversationPlaceholder)
	plan := AgentPlan{
		Handle: request.Handle, Argv: argv, EnvOverlay: cloneEnv(request.EnvOverlay), Cwd: request.Cwd,
		AdapterMode: AdapterModeCapture, ResumePolicy: request.ResumePolicy, LaunchNonce: request.LaunchNonce,
		DynamicArgv: []DynamicArg{{Index: len(argv) - 1, Kind: DynamicArgConversationID}}, PreSpawnAcquire: true,
	}
	if err := ValidateAdapterPlan(adapter, plan); err != nil {
		return AgentPlan{}, err
	}
	return plan, nil
}

func (adapter *AgyAdapter) PlanResume(request ResumeRequest) (AgentPlan, error) {
	if request.ResumePolicy != ResumeEnabled {
		return AgentPlan{}, fmt.Errorf("resume plan requires resume policy %q", ResumeEnabled)
	}
	if err := validateConversation(request.Conversation, harness.Agy); err != nil {
		return AgentPlan{}, err
	}
	executable, err := validatePlanRequest(request.PlanRequest, adapter.executable, harness.Agy, agyEnvRules(), agyArgRules(), agyBypassArgs())
	if err != nil {
		return AgentPlan{}, err
	}
	argv := append([]string{executable}, request.CommittedArgs...)
	argv = append(argv, request.BypassArgs...)
	argv = append(argv, "--conversation", request.Conversation.ID)
	plan := AgentPlan{
		Handle: request.Handle, Argv: argv, EnvOverlay: cloneEnv(request.EnvOverlay), Cwd: request.Cwd,
		AdapterMode: AdapterModeCapture, ResumePolicy: request.ResumePolicy,
		LaunchNonce: request.LaunchNonce, ConversationID: request.Conversation.ID,
		DynamicArgv: []DynamicArg{{Index: len(argv) - 1, Kind: DynamicArgConversationID}},
	}
	if err := ValidateAdapterPlan(adapter, plan); err != nil {
		return AgentPlan{}, err
	}
	return plan, nil
}

func (adapter *AgyAdapter) CaptureIdentity(request CaptureRequest) CaptureResult {
	return captureAgyIdentity(request)
}

func isStrictRelease(version string) bool { _, ok := parseReleaseVersion(version); return ok }

var agyModeValues = []string{"accept-edits", "auto", "plan"}

func agyArgRules() map[string]argumentRule {
	return map[string]argumentRule{
		"--model":  {value: true, validate: safeArgumentValue},
		"--mode":   {value: true, validate: oneOf(agyModeValues...)},
		"--effort": {value: true, validate: oneOf("low", "medium", "high", "xhigh", "max")},
	}
}

func agyEnvRules() map[string]valueRule {
	return committedProviderGrammars[AgyProvider].envRules()
}

// Bypass flags are explicit owner-trusted input. Adapter grammar owns protocol.
func agyBypassArgs() map[string]struct{} {
	return map[string]struct{}{"--dangerously-skip-permissions": {}}
}
