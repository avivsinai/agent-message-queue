package launch

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/seatstatus"
)

const CodexNotifyV1 CaptureEvidenceSource = "codex_notify_v1"

// codexCaptureMinimumVersion is the oldest codex-cli release on which the
// legacy notify capture contract was verified. Capture accepts this release
// and every newer strict MAJOR.MINOR.PATCH release.
const codexCaptureMinimumVersion = "0.147.0"

// codexCaptureVerifiedVersion is the newest codex-cli release on which the
// notify capture contract was verified. It is informational only and never
// gates capture.
const codexCaptureVerifiedVersion = "0.163.0"

// codexCaptureVersionSupported reports whether version is a strict decimal
// MAJOR.MINOR.PATCH release at or above codexCaptureMinimumVersion. Any other
// form, including a "v" prefix, a pre-release or build suffix, or surrounding
// whitespace, fails closed.
func codexCaptureVersionSupported(version string) bool {
	return releaseAtLeast(version, codexCaptureMinimumVersion)
}

// releaseAtLeast reports whether version is a strict MAJOR.MINOR.PATCH release
// at or above floor.
func releaseAtLeast(version, floor string) bool {
	got, ok := parseReleaseVersion(version)
	if !ok {
		return false
	}
	minimum, ok := parseReleaseVersion(floor)
	if !ok {
		return false
	}
	for i := range got {
		if got[i] != minimum[i] {
			return got[i] > minimum[i]
		}
	}
	return true
}

func parseReleaseVersion(version string) ([3]uint64, bool) {
	var result [3]uint64
	parts := strings.Split(version, ".")
	if len(parts) != len(result) {
		return result, false
	}
	for i, part := range parts {
		if part == "" || len(part) > 9 {
			return result, false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return result, false
			}
		}
		value, err := strconv.ParseUint(part, 10, 64)
		if err != nil {
			return result, false
		}
		result[i] = value
	}
	return result, true
}

type CodexAdapter struct {
	executable string
	probe      commandProbe
}

func NewCodexAdapter(executable string) *CodexAdapter {
	return &CodexAdapter{executable: executable, probe: systemCommandProbe{}}
}

func (adapter *CodexAdapter) Name() string      { return CodexProvider }
func (adapter *CodexAdapter) Mode() AdapterMode { return AdapterModeCapture }

func (adapter *CodexAdapter) ValidateCommittedConfig(request CommittedConfigRequest) error {
	if err := validateSeatStatusProvider(request.EnvOverlay, CodexProvider); err != nil {
		return err
	}
	return validateCommittedConfig(request, codexEnvRules(), codexArgRules(), codexBypassArgs())
}

// probe returns the Codex CLI's standard capability report, plus the
// `codex resume --help` text its daemon-attach grammar check reads once;
// the help is reused so no subprocess is called twice. Capabilities ignores
// the help text; DaemonSeatReason reads it.
func (adapter *CodexAdapter) probeCapabilities(ctx context.Context) (AdapterCapabilities, []byte) {
	result := AdapterCapabilities{Provider: CodexProvider, Mode: adapter.Mode()}
	executable, err := adapter.probe.LookPath(adapter.executable)
	if err != nil {
		result.Reason = "executable_not_found"
		return result, nil
	}
	version, err := adapter.probe.Output(ctx, executable, "--version")
	if err != nil {
		result.Reason = "version_probe_failed"
		return result, nil
	}
	help, helpErr := adapter.probe.Output(ctx, executable, "--help")
	resumeHelp, resumeErr := adapter.probe.Output(ctx, executable, "resume", "--help")
	if helpErr != nil || resumeErr != nil ||
		!strings.Contains(string(help), "resume") ||
		!strings.Contains(string(resumeHelp), "[SESSION_ID]") {
		result.Reason = "identity_contract_unsupported"
		return result, nil
	}
	result.Available = true
	result.Executable = executable
	result.ProviderVersion = codexVersion(string(version))
	if result.ProviderVersion == "" {
		result.Available = false
		result.Reason = "version_probe_failed"
		return result, nil
	}
	result.Fresh = true
	result.Resume = true
	if !codexCaptureVersionSupported(result.ProviderVersion) {
		result.Reason = "capture_version_unsupported"
		return result, resumeHelp
	}
	result.Capture = true
	return result, resumeHelp
}

func (adapter *CodexAdapter) Capabilities(ctx context.Context) AdapterCapabilities {
	result, _ := adapter.probeCapabilities(ctx)
	return result
}

func (adapter *CodexAdapter) PlanFresh(request PlanRequest) (AgentPlan, error) {
	executable, err := validatePlanRequest(request, adapter.executable, CodexProvider, codexEnvRules(), codexArgRules(), codexBypassArgs())
	if err != nil {
		return AgentPlan{}, err
	}
	notify, err := codexNotifyOverride(request)
	if err != nil {
		return AgentPlan{}, err
	}
	argv := append([]string{executable}, request.CommittedArgs...)
	argv = append(argv, request.BypassArgs...)
	argv = append(argv, "-c", notify, "-c", CodexNoUpdatePromptOverride)
	argv, identity := codexIdentitySlots(argv)
	plan := AgentPlan{
		Handle: request.Handle, Argv: argv, EnvOverlay: cloneEnv(request.EnvOverlay), Cwd: request.Cwd,
		AdapterMode: AdapterModeCapture, ResumePolicy: request.ResumePolicy, LaunchNonce: request.LaunchNonce,
		DynamicArgv: identity, SeatStatusWarning: codexSeatStatusWarning(request),
	}
	if err := appendInitialInput(&plan, request.InitialInput, InputSourceInitial); err != nil {
		return AgentPlan{}, err
	}
	if err := ValidateAdapterPlan(adapter, plan); err != nil {
		return AgentPlan{}, err
	}
	return plan, nil
}

// ValidatePlanRequest is the static admission of a Codex plan: containment,
// arguments, environment, and directory. It runs nothing, so it precedes every
// provider or daemon probe.
func (adapter *CodexAdapter) ValidatePlanRequest(request PlanRequest) error {
	_, err := validatePlanRequest(request, adapter.executable, CodexProvider, codexEnvRules(), codexArgRules(), codexBypassArgs())
	return err
}

// ValidateResumeRequest is ValidatePlanRequest for a resume of one conversation.
func (adapter *CodexAdapter) ValidateResumeRequest(request ResumeRequest) error {
	_, err := adapter.admitResume(request)
	return err
}

func (adapter *CodexAdapter) admitResume(request ResumeRequest) (string, error) {
	if err := validateResumeInput(request.PlanRequest, CodexProvider); err != nil {
		return "", err
	}
	if request.ResumePolicy != ResumeEnabled {
		return "", fmt.Errorf("resume plan requires resume policy %q", ResumeEnabled)
	}
	if err := validateConversation(request.Conversation, CodexProvider); err != nil {
		return "", err
	}
	return validatePlanRequest(request.PlanRequest, adapter.executable, CodexProvider, codexEnvRules(), codexArgRules(), codexBypassArgs())
}

func (adapter *CodexAdapter) PlanResume(request ResumeRequest) (AgentPlan, error) {
	executable, err := adapter.admitResume(request)
	if err != nil {
		return AgentPlan{}, err
	}
	notify, err := codexNotifyOverride(request.PlanRequest)
	if err != nil {
		return AgentPlan{}, err
	}
	argv := append([]string{executable, "resume"}, request.CommittedArgs...)
	argv = append(argv, request.BypassArgs...)
	argv = append(argv, "-c", notify, "-c", CodexNoUpdatePromptOverride)
	argv, identity := codexIdentitySlots(argv)
	argv = append(argv, request.Conversation.ID)
	plan := AgentPlan{
		Handle: request.Handle, Argv: argv, EnvOverlay: cloneEnv(request.EnvOverlay), Cwd: request.Cwd,
		AdapterMode: AdapterModeCapture, ResumePolicy: request.ResumePolicy,
		LaunchNonce: request.LaunchNonce, ConversationID: request.Conversation.ID,
		DynamicArgv:       append(identity, DynamicArg{Index: len(argv) - 1, Kind: DynamicArgConversationID}),
		SeatStatusWarning: codexSeatStatusWarning(request.PlanRequest),
	}
	if err := appendInitialInput(&plan, request.ResumeInput, InputSourceResume); err != nil {
		return AgentPlan{}, err
	}
	if err := ValidateAdapterPlan(adapter, plan); err != nil {
		return AgentPlan{}, err
	}
	return plan, nil
}

func codexSeatStatusWarning(request PlanRequest) string {
	if request.EnvOverlay["AMQ_SEAT_STATUS"] != "1" {
		return ""
	}
	home, err := harness.UserCodexHome()
	if err != nil {
		return fmt.Sprintf("seat status disabled: resolve Codex home: %v", err)
	}
	installed, err := seatstatus.CodexCoopStatusHooksInstalled(filepath.Join(home, "hooks.json"))
	if err != nil {
		return fmt.Sprintf("seat status disabled: read Codex co-op hooks: %v", err)
	}
	if !installed {
		return "seat status disabled: Codex co-op UserPromptSubmit and Stop hooks are not installed in $CODEX_HOME/hooks.json; run amq coop install-hooks --harness codex"
	}
	return ""
}

func codexNotifyOverride(request PlanRequest) (string, error) {
	if strings.TrimSpace(request.AMQExecutable) == "" || strings.TrimSpace(request.SessionRoot) == "" {
		return "", fmt.Errorf("codex notify capture requires an AMQ executable and session root")
	}
	amqExecutable, err := filepath.EvalSymlinks(request.AMQExecutable)
	if err != nil {
		return "", fmt.Errorf("resolve codex notify AMQ executable: %w", err)
	}
	amqExecutable, err = filepath.Abs(amqExecutable)
	if err != nil {
		return "", fmt.Errorf("make codex notify AMQ executable absolute: %w", err)
	}
	sessionRoot, err := resolvedPath(request.SessionRoot)
	if err != nil {
		return "", fmt.Errorf("resolve codex notify session root: %w", err)
	}
	command := []string{
		amqExecutable, "__codex-notify", "--root", sessionRoot,
		"--handle", request.Handle,
	}
	encoded, err := json.Marshal(command)
	if err != nil {
		return "", fmt.Errorf("encode codex notify override: %w", err)
	}
	return "notify=" + string(encoded), nil
}

func (adapter *CodexAdapter) CaptureIdentity(request CaptureRequest) CaptureResult {
	return captureCodexIdentity(request)
}

func codexEnvRules() map[string]valueRule {
	return committedProviderGrammars[CodexProvider].envRules()
}

func codexArgRules() map[string]argumentRule {
	return map[string]argumentRule{
		"-c":                 {value: true, validate: validCodexConfigOverride},
		"--ask-for-approval": {value: true, validate: oneOf(codexAskForApprovalValues...)},
		"--model":            {value: true, validate: safeArgumentValue},
		"--no-alt-screen":    {},
		"--sandbox":          {value: true, validate: oneOf(codexSandboxValues...)},
		"--search":           {},
	}
}

var codexAskForApprovalValues = []string{"on-request"}

var codexSandboxValues = []string{"read-only", "workspace-write"}

var codexReasoningEffortValues = []string{"minimal", "low", "medium", "high", "xhigh"}

// codexApprovalsReviewerValues is the allowlist for the `-c approvals_reviewer`
// config override. codex-cli 0.149.1 parses the value as TOML and accepts
// exactly these variants; an unknown value errors with `unknown variant '<x>',
// expected one of 'user', 'auto_review', 'guardian_subagent'`. Both quoted
// (`approvals_reviewer="auto_review"`) and bare
// (`approvals_reviewer=auto_review`) forms parse, so validCodexConfigOverride
// strips one surrounding quote pair before the allowlist lookup.
var codexApprovalsReviewerValues = []string{"user", "auto_review", "guardian_subagent"}

// Codex applies -c overrides above config.toml, so these pins keep a project
// or user config from widening a --sandbox workspace-write seat. Writable
// roots admit the empty array and one fixed token array with the marker
// __AMQ_MAILBOXES__. The marker is filled with <session root>/agents at exec
// time. A path list would widen the sandbox through argv; only the empty
// array and the token are admitted. Both network values are admitted.
var (
	codexWritableRootsValues = []string{"[]", codexMailboxesToken}
	codexNetworkAccessValues = []string{"true", "false"}
)

// codexMailboxesToken is the admitted writable_roots array literal.
const codexMailboxesToken = `["__AMQ_MAILBOXES__"]`

// codexMailboxesArgPrefix is the -c key of the writable_roots setting.
const codexMailboxesArgPrefix = "sandbox_workspace_write.writable_roots="

// codexConfigOverrideRule is the fixed value set of one admitted -c key.
// Codex parses each value as TOML. A quoted value is a TOML string, so only a
// string-typed key admits one surrounding quote pair; for an array or boolean
// key the quoted form would be admitted here and then refused by Codex.
type codexConfigOverrideRule struct {
	values      map[string]struct{}
	stringTyped bool
}

// CodexNoUpdatePromptOverride asks Codex to disable its startup update
// check. Higher managed requirements can override this setting.
const CodexNoUpdatePromptOverride = "check_for_update_on_startup=false"

var codexConfigOverrideValues = map[string]codexConfigOverrideRule{
	"check_for_update_on_startup":            {values: valueSet([]string{"false"})},
	"model_reasoning_effort":                 {values: valueSet(codexReasoningEffortValues), stringTyped: true},
	"approvals_reviewer":                     {values: valueSet(codexApprovalsReviewerValues), stringTyped: true},
	"sandbox_workspace_write.writable_roots": {values: valueSet(codexWritableRootsValues)},
	"sandbox_workspace_write.network_access": {values: valueSet(codexNetworkAccessValues)},
}

func valueSet(values []string) map[string]struct{} {
	result := make(map[string]struct{}, len(values))
	for _, value := range values {
		result[value] = struct{}{}
	}
	return result
}

func validCodexConfigOverride(value string) bool {
	key, configured, ok := strings.Cut(value, "=")
	if !ok || key == "" || configured == "" {
		return false
	}
	rule, ok := codexConfigOverrideValues[key]
	if !ok {
		return false
	}
	// A string-typed value may carry one literal surrounding quote pair
	// (`approvals_reviewer="auto_review"`). Normalize exactly one pair: a
	// value with unbalanced or inner quotes rejects rather than being
	// silently trimmed. Other keys match their exact TOML spelling.
	if rule.stringTyped {
		configured = stripOneSurroundingQuotePair(configured)
	}
	_, ok = rule.values[configured]
	return ok
}

// stripOneSurroundingQuotePair removes a single leading and trailing double
// quote from value when both are present and no inner quote remains. It leaves
// unbalanced quotes and embedded quotes intact so the allowlist lookup fails
// for those cases.
func stripOneSurroundingQuotePair(value string) string {
	if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
		return value
	}
	body := value[1 : len(value)-1]
	if strings.ContainsRune(body, '"') {
		return value
	}
	return body
}

func validateCodexConfigOverrides(args []string) error {
	seen := make(map[string]struct{})
	for i := 0; i < len(args); i++ {
		if args[i] != "-c" {
			continue
		}
		if i+1 >= len(args) {
			return fmt.Errorf("%s requires a value", argumentLabel(i+1, args[i]))
		}
		key, _, ok := strings.Cut(args[i+1], "=")
		if !ok || !validCodexConfigOverride(args[i+1]) {
			return fmt.Errorf("%s has a value that is not allowed", argumentLabel(i+1, args[i]))
		}
		if _, duplicate := seen[key]; duplicate {
			return fmt.Errorf("codex configuration key %q is duplicated", key)
		}
		seen[key] = struct{}{}
		i++
	}
	return nil
}

func codexBypassArgs() map[string]struct{} {
	return map[string]struct{}{
		"--dangerously-bypass-approvals-and-sandbox": {},
		"--yolo": {},
	}
}

func codexVersion(output string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(output), "codex-cli "))
}
