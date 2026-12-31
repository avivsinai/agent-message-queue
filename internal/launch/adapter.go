package launch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
)

// Provider names are stored in launch.json, launch records, tickets and trust
// digests, so they never change. They are a separate namespace from harness
// discovery names: Cursor's provider is "cursor-agent", its harness "cursor".
const (
	ClaudeProvider = "claude"
	CodexProvider  = "codex"
	CursorProvider = "cursor-agent"
	GrokProvider   = "grok"
	PiProvider     = "pi"
	AgyProvider    = "agy"
)

// mintSessionID derives a provider-scoped session ID from the launch nonce and its
// validated lowercase handle as an RFC 9562 version 8 UUID. It is stable for one launch
// generation, so a recovered launch plans the same ID.
func mintSessionID(provider, nonce, handle string) string {
	sum := sha256.Sum256([]byte("amq-" + provider + "-session\x00" + nonce + "\x00" + handle))
	sum[6] = sum[6]&0x0f | 0x80
	sum[8] = sum[8]&0x3f | 0x80
	id := hex.EncodeToString(sum[:16])
	return id[0:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:32]
}

// providerHarness maps each built-in adapter's provider name to its harness.
var providerHarness = map[string]string{
	ClaudeProvider:   harness.Claude,
	CodexProvider:    harness.Codex,
	CursorProvider:   harness.Cursor,
	GrokProvider:     harness.Grok,
	PiProvider:       harness.Pi,
	AgyProvider:      harness.Agy,
	OpenCodeProvider: harness.OpenCode,
}

// ProviderForExecutable maps a configured executable to the stable
// adapter/provider identity, or "" when no built-in adapter serves it. The
// harness table recognizes the executable; a harness without an adapter, such
// as agy, stays "".
func ProviderForExecutable(executable string) string {
	facts, _ := harness.ForExecutable(executable)
	for provider, name := range providerHarness {
		if name == facts.Name {
			return provider
		}
	}
	return ""
}

// ManagedProvider resolves the adapter for a launch input. Only Pi can verify
// a user-declared executable by observing its live conversation at dispatch.
func ManagedProvider(executable string) (string, error) {
	if provider := ProviderForExecutable(executable); provider != "" {
		return provider, nil
	}
	key, err := harness.AliasKey(filepath.Base(executable))
	if err != nil {
		return "", nil
	}
	aliases, err := harness.UserAliases()
	if err != nil {
		return "", err
	}
	if aliases[key] == harness.Pi {
		return PiProvider, nil
	}
	return "", nil
}

// HarnessForProvider returns the harness name of a provider name, or
// harness.Other for a provider no built-in adapter serves.
func HarnessForProvider(provider string) string {
	if name, ok := providerHarness[provider]; ok {
		return name
	}
	return harness.Other
}

// HarnessAdapter owns conversation identity and produces backend-ready plans.
// It must not create, inspect, focus, or close terminal resources.
type HarnessAdapter interface {
	Name() string
	Mode() AdapterMode
	Capabilities(context.Context) AdapterCapabilities
	PlanFresh(PlanRequest) (AgentPlan, error)
	PlanResume(ResumeRequest) (AgentPlan, error)
	CaptureIdentity(CaptureRequest) CaptureResult
}

type AdapterCapabilities struct {
	Provider        string      `json:"provider"`
	Mode            AdapterMode `json:"mode"`
	Available       bool        `json:"available"`
	Executable      string      `json:"executable,omitempty"`
	ProviderVersion string      `json:"provider_version,omitempty"`
	Fresh           bool        `json:"fresh"`
	Resume          bool        `json:"resume"`
	Capture         bool        `json:"capture"`
	PreSpawnAcquire bool        `json:"pre_spawn_acquire"`
	Reason          string      `json:"reason,omitempty"`
}

type ConfigOverrideCapability struct {
	Key           string
	AllowedValues []string
}

type StaticInputCapabilities struct {
	GrammarVersion          int
	VerifiedProviderVersion string
	AllowedArgumentForms    []string
	ConfigOverrides         []ConfigOverrideCapability
	InitialInputKinds       []InitialInputKind
}

// ProviderStaticInputCapabilities is the single public-compiler projection of
// the same deny-by-default tables used by validation. The advertised argument
// forms are the keys of the provider's validation table, so they change only
// when validation changes, and GrammarVersion changes with them.
func ProviderStaticInputCapabilities(provider string) StaticInputCapabilities {
	switch provider {
	case ClaudeProvider:
		return StaticInputCapabilities{
			GrammarVersion: 3, VerifiedProviderVersion: "2.1.233",
			AllowedArgumentForms: argumentForms(claudeArgRules()), ConfigOverrides: []ConfigOverrideCapability{},
			InitialInputKinds: []InitialInputKind{InitialInputArgument},
		}
	case CodexProvider:
		reasoningValues := slices.Clone(codexReasoningEffortValues)
		reviewerValues := slices.Clone(codexApprovalsReviewerValues)
		return StaticInputCapabilities{
			GrammarVersion: 5, VerifiedProviderVersion: codexCaptureVerifiedVersion,
			AllowedArgumentForms: argumentForms(codexArgRules()),
			ConfigOverrides: []ConfigOverrideCapability{
				{Key: "model_reasoning_effort", AllowedValues: reasoningValues},
				{Key: "approvals_reviewer", AllowedValues: reviewerValues},
				{Key: "sandbox_workspace_write.writable_roots", AllowedValues: slices.Clone(codexWritableRootsValues)},
				{Key: "sandbox_workspace_write.network_access", AllowedValues: slices.Clone(codexNetworkAccessValues)},
			},
			InitialInputKinds: []InitialInputKind{InitialInputArgument},
		}
	case GrokProvider:
		return StaticInputCapabilities{
			GrammarVersion: 2, VerifiedProviderVersion: grokBuildVersion,
			AllowedArgumentForms: argumentForms(grokArgRules()), ConfigOverrides: []ConfigOverrideCapability{},
			InitialInputKinds: []InitialInputKind{InitialInputArgument},
		}
	case CursorProvider:
		return StaticInputCapabilities{
			GrammarVersion: 1, VerifiedProviderVersion: cursorCaptureVersion,
			AllowedArgumentForms: argumentForms(cursorArgRules()), ConfigOverrides: []ConfigOverrideCapability{},
			InitialInputKinds: []InitialInputKind{},
		}
	case AgyProvider:
		return StaticInputCapabilities{
			GrammarVersion: 1, VerifiedProviderVersion: AgyInitVerifiedVersion,
			AllowedArgumentForms: argumentForms(agyArgRules()), ConfigOverrides: []ConfigOverrideCapability{},
			InitialInputKinds: []InitialInputKind{},
		}
	case PiProvider:
		return StaticInputCapabilities{
			GrammarVersion: 2, VerifiedProviderVersion: piVerifiedVersion,
			AllowedArgumentForms: argumentForms(piArgRules()), ConfigOverrides: []ConfigOverrideCapability{},
			InitialInputKinds: []InitialInputKind{InitialInputArgument},
		}
	default:
		return StaticInputCapabilities{AllowedArgumentForms: []string{}, ConfigOverrides: []ConfigOverrideCapability{}, InitialInputKinds: []InitialInputKind{}}
	}
}

// argumentForms lists a validation table's argument forms in sorted order.
func argumentForms(rules map[string]argumentRule) []string {
	return slices.Sorted(maps.Keys(rules))
}

type PlanRequest struct {
	Handle        string
	Session       string
	ProjectRoot   string
	SessionRoot   string
	AMQExecutable string
	// ProviderVersion is the admitted provider release for a new plan, or
	// the journal release during replay. Adapters render version-gated args
	// from this value, never from a call-order-dependent probe cache.
	ProviderVersion string
	Cwd             string
	// AllowExternalCwd is reserved for the public intent compiler. Public
	// intents can name an absolute sibling worktree after that path is
	// canonicalized and physically identified. Committed project config keeps
	// the historical project-contained rule.
	AllowExternalCwd bool
	// Worktree ties a not-yet-created cwd to the inspected creation plan.
	// Other working-directory checks keep their existing behavior.
	Worktree     *WorktreePlan
	LaunchNonce  string
	Named        bool
	ResumePolicy ResumePolicy
	// ApprovePi is an operator-only request to pass pi's per-process --approve
	// flag. Committed project configuration cannot set it.
	ApprovePi bool
	// logDecisions is true only while building argv for an actual start.
	// Prepare and dry-run planning must not claim that approval was added.
	logDecisions bool
	// nativeAdoptionBase is the same opened base root guarded by the
	// adoption lock. It is never persisted or sent to a provider.
	nativeAdoptionBase *fsq.DeliveryRoot
	// Command is the committed command, executable first. An adapter that
	// is not selected by its executable (acp) plans from it.
	Command       []string
	CommittedArgs []string
	BypassArgs    []string
	EnvOverlay    map[string]string
	InitialInput  *InitialInputRequest
	ResumeInput   *InitialInputRequest
	Wrapper       *Wrapper
}

type InitialInputRequest struct {
	Kind   InitialInputKind
	Value  string
	SHA256 string
}

var errResumeInputInvalid = errors.New(ReasonResumeInputInvalid)

// SupportsResumeInput reports whether a seat of the provider can declare
// resume_input.
func SupportsResumeInput(provider string) bool {
	return provider == ClaudeProvider || provider == CodexProvider || provider == PiProvider
}

// validateResumeInput rejects the whole declaration even when a particular
// resume would select the one-time initial input instead. Reconcile maps the
// sentinel to its own refusal rather than retrying the seat as fresh.
func validateResumeInput(request PlanRequest, provider string) error {
	input := request.ResumeInput
	if input == nil {
		return nil
	}
	if input.Kind != InitialInputArgument {
		return fmt.Errorf("%w: resume input kind %q is unsupported", errResumeInputInvalid, input.Kind)
	}
	if !validDigest(input.SHA256) || input.SHA256 != initialInputDigest(input.Value) {
		return fmt.Errorf("%w: resume input digest is invalid", errResumeInputInvalid)
	}
	if err := validateInitialInputText(input.Value); err != nil {
		return fmt.Errorf("%w: %v", errResumeInputInvalid, err)
	}
	if provider == PiProvider && strings.HasPrefix(input.Value, "@") {
		return fmt.Errorf("%w: pi resume input must not begin with '@'", errResumeInputInvalid)
	}
	return nil
}

func appendInitialInput(plan *AgentPlan, input *InitialInputRequest, source InputSource) error {
	if input == nil {
		return nil
	}
	if input.Kind != InitialInputArgument {
		return fmt.Errorf("initial input kind %q is unsupported", input.Kind)
	}
	if !validDigest(input.SHA256) {
		return fmt.Errorf("initial input is invalid")
	}
	if err := validateInitialInputText(input.Value); err != nil {
		return err
	}
	plan.Argv = append(plan.Argv, input.Value)
	plan.InitialInput = &PlannedInitialInput{Kind: input.Kind, SHA256: input.SHA256, ArgvIndex: len(plan.Argv) - 1, Source: source}
	return nil
}

func validateInitialInputText(value string) error {
	if strings.HasPrefix(value, "-") {
		return fmt.Errorf("initial input must not begin with '-'")
	}
	for _, r := range value {
		if r <= 0x1f || r == 0x7f {
			return fmt.Errorf("initial input contains control character")
		}
	}
	return nil
}

type ResumeRequest struct {
	PlanRequest
	Conversation ConversationIdentity
	// Capture is the evidence that made the conversation resumable, which
	// fixes the backend and endpoint the conversation runs on.
	Capture ConversationCapture
}

type ConversationIdentity struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
}

// CommittedConfigRequest is the static, repository-controlled subset of an
// adapter plan. Validation does not require the provider executable to be
// installed, so setup can reject unsafe committed carriers on any machine.
type CommittedConfigRequest struct {
	ProjectRoot string
	Cwd         string
	Args        []string
	EnvOverlay  map[string]string
}

// CommittedConfigValidator is implemented by adapters that can own committed
// argv, environment, and cwd validation independently from live capability
// probing and per-launch identity generation.
type CommittedConfigValidator interface {
	ValidateCommittedConfig(CommittedConfigRequest) error
}

func ValidateCommittedConfig(adapter HarnessAdapter, request CommittedConfigRequest) error {
	validator, ok := adapter.(CommittedConfigValidator)
	if !ok {
		return fmt.Errorf("adapter %s does not validate committed configuration", adapter.Name())
	}
	return validator.ValidateCommittedConfig(request)
}

type committedProviderGrammar struct {
	envRules   func() map[string]valueRule
	argRules   func() map[string]argumentRule
	bypassArgs func() map[string]struct{}
}

var committedProviderGrammars = map[string]committedProviderGrammar{
	ClaudeProvider:   {envRules: seatStatusEnvRules, argRules: claudeArgRules, bypassArgs: claudeBypassArgs},
	CodexProvider:    {envRules: seatStatusEnvRules, argRules: codexArgRules, bypassArgs: codexBypassArgs},
	CursorProvider:   {envRules: commonCommittedEnvRules, argRules: cursorArgRules, bypassArgs: cursorBypassArgs},
	GrokProvider:     {envRules: commonCommittedEnvRules, argRules: grokArgRules, bypassArgs: grokBypassArgs},
	PiProvider:       {envRules: seatStatusEnvRules, argRules: piArgRules, bypassArgs: piBypassArgs},
	AgyProvider:      {envRules: commonCommittedEnvRules, argRules: agyArgRules, bypassArgs: agyBypassArgs},
	ACPProvider:      {envRules: commonCommittedEnvRules},
	OpenCodeProvider: {envRules: commonCommittedEnvRules},
}

// ValidateStaticProviderInput validates caller-owned provider argv and
// environment without resolving runtime identity or generating a plan. The
// executable selects one built-in adapter by basename. Operator bypass flags
// remain explicit static input, but are accepted only from that adapter's
// fixed allow-list.
func ValidateStaticProviderInput(executable string, args []string, env map[string]string) (string, error) {
	if executable == "" || strings.TrimSpace(executable) != executable || strings.ContainsRune(executable, 0) {
		return "", fmt.Errorf("executable is invalid")
	}
	provider, err := ManagedProvider(executable)
	if err != nil {
		return "", err
	}
	grammar, ok := committedProviderGrammars[provider]
	if !ok || grammar.argRules == nil {
		return "", fmt.Errorf("executable %q does not select an adapter-known provider", executable)
	}
	envRules, argRules, bypassAllowed := grammar.envRules(), grammar.argRules(), grammar.bypassArgs()
	if err := validateSeatStatusProvider(env, provider); err != nil {
		return "", err
	}
	if err := validateStaticProviderArgs(args, argRules, bypassAllowed); err != nil {
		return "", err
	}
	switch provider {
	case ClaudeProvider:
		if err := validateSingleStaticArgument(args, "--allowedTools"); err != nil {
			return "", err
		}
	case CodexProvider:
		if err := validateCodexConfigOverrides(args); err != nil {
			return "", err
		}
	case GrokProvider:
		for _, name := range []string{"--tools", "--disallowed-tools"} {
			if err := validateSingleStaticArgument(args, name); err != nil {
				return "", err
			}
		}
	}
	if provider == CursorProvider {
		if err := validateCursorBypassArgs(args, true); err != nil {
			return "", err
		}
	}
	if err := validateCommittedEnv(env, envRules); err != nil {
		return "", err
	}
	return provider, nil
}

func validateSingleStaticArgument(args []string, name string) error {
	count := 0
	for _, arg := range args {
		if arg == name {
			count++
		}
	}
	if count > 1 {
		return fmt.Errorf("static argument %q is duplicated", name)
	}
	return nil
}

// ProviderArgsContainBypass reports whether final provider argv contains an
// exact adapter bypass form. It does not reject other arguments: managed
// plans append AMQ-owned arguments after the operator's static input.
func ProviderArgsContainBypass(provider string, args []string) (bool, error) {
	if IsACPHostProvider(provider) {
		return false, nil
	}
	grammar, ok := committedProviderGrammars[provider]
	if !ok || grammar.bypassArgs == nil {
		return false, fmt.Errorf("unknown provider %q", provider)
	}
	bypassAllowed := grammar.bypassArgs()
	for i := range args {
		if staticBypassArgCount(args, i, bypassAllowed) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// PartitionStaticProviderArgs separates ordinary committed arguments from the
// adapter's explicit operator-bypass arguments. Callers must first validate the
// complete input with ValidateStaticProviderInput.
func PartitionStaticProviderArgs(provider string, args []string) (committed, bypass []string, err error) {
	if IsACPHostProvider(provider) {
		// The agent argv has no AMQ grammar; the trust digest binds it.
		return append([]string(nil), args...), nil, nil
	}
	grammar, ok := committedProviderGrammars[provider]
	if !ok || grammar.argRules == nil {
		return nil, nil, fmt.Errorf("unknown provider %q", provider)
	}
	argRules, bypassAllowed := grammar.argRules(), grammar.bypassArgs()
	if err := validateStaticProviderArgs(args, argRules, bypassAllowed); err != nil {
		return nil, nil, err
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if count := staticBypassArgCount(args, i, bypassAllowed); count > 0 {
			bypass = append(bypass, args[i:i+count]...)
			i += count - 1
			continue
		}
		rule, _, inline, ok := argumentRuleFor(arg, argRules)
		if !ok {
			return nil, nil, fmt.Errorf("%s is not allowed", argumentLabel(i+1, arg))
		}
		committed = append(committed, arg)
		if rule.value && !inline {
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("%s requires a value", argumentLabel(i+1, arg))
			}
			i++
			committed = append(committed, args[i])
		}
	}
	return committed, bypass, nil
}

// staticBypassArgCount recognizes one exact token or an allow-listed
// two-token form such as "--permission-mode bypassPermissions".
func staticBypassArgCount(args []string, index int, allowed map[string]struct{}) int {
	if _, ok := allowed[args[index]]; ok && !strings.Contains(args[index], " ") {
		return 1
	}
	if index+1 < len(args) {
		if _, ok := allowed[args[index]+" "+args[index+1]]; ok {
			return 2
		}
	}
	return 0
}

func validateStaticProviderArgs(args []string, rules map[string]argumentRule, bypassAllowed map[string]struct{}) error {
	if _, pi := bypassAllowed["--no-approve"]; pi {
		if err := validatePiStaticApprovalArgs(args); err != nil {
			return err
		}
	}
	if _, ok := rules["--permission-mode"]; ok {
		if err := validateSingleStaticArgument(args, "--permission-mode"); err != nil {
			return err
		}
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if count := staticBypassArgCount(args, i, bypassAllowed); count > 0 {
			i += count - 1
			continue
		}
		rule, inlineValue, inline, ok := argumentRuleFor(arg, rules)
		if !ok {
			return fmt.Errorf("%s is not allowed", argumentLabel(i+1, arg))
		}
		if !rule.value {
			continue
		}
		if inline {
			if rule.validate != nil && !rule.validate(inlineValue) {
				return fmt.Errorf("%s has a value that is not allowed", argumentLabel(i+1, arg))
			}
			continue
		}
		if i+1 >= len(args) {
			return fmt.Errorf("%s requires a value", argumentLabel(i+1, arg))
		}
		if rule.validate != nil && !rule.validate(args[i+1]) {
			return fmt.Errorf("%s has a value that is not allowed", argumentLabel(i+1, arg))
		}
		i++
	}
	return nil
}

type commandProbe interface {
	LookPath(string) (string, error)
	Output(context.Context, string, ...string) ([]byte, error)
}

type claudeTranscriptProbe interface {
	claudeSaved(string) bool
}

type systemCommandProbe struct{}

func (systemCommandProbe) LookPath(name string) (string, error) {
	return exec.LookPath(name)
}

func (systemCommandProbe) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func (systemCommandProbe) claudeSaved(id string) bool {
	dir, err := harness.UserClaudeConfigDir()
	return err != nil || claudeSaved(id, dir)
}

// claudeSaved proves persistence only after reading projects. Every lookup
// uses the ID already validated as a UUID, so the exact filename cannot grow
// a path. Tests supply a store through this same production reader.
func claudeSaved(id, dir string) bool {
	entries, err := os.ReadDir(filepath.Join(dir, "projects"))
	if err != nil {
		return true
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		info, err := os.Stat(filepath.Join(dir, "projects", entry.Name(), id+".jsonl"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return true
		}
		if err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

func ValidateAdapterPlan(adapter HarnessAdapter, plan AgentPlan) error {
	if adapter == nil {
		return fmt.Errorf("missing harness adapter")
	}
	if plan.AdapterMode != adapter.Mode() {
		return fmt.Errorf("adapter %s declares %q but built %q plan", adapter.Name(), adapter.Mode(), plan.AdapterMode)
	}
	return plan.Validate()
}

func ValidateAdapterCapabilities(adapter HarnessAdapter, capabilities AdapterCapabilities) error {
	if adapter == nil {
		return fmt.Errorf("missing harness adapter")
	}
	if capabilities.Provider != adapter.Name() {
		return fmt.Errorf("adapter %s reported provider %q", adapter.Name(), capabilities.Provider)
	}
	if capabilities.Mode != adapter.Mode() {
		return fmt.Errorf("adapter %s declares %q but reported %q mode", adapter.Name(), adapter.Mode(), capabilities.Mode)
	}
	if capabilities.Capture && adapter.Mode() != AdapterModeCapture {
		return fmt.Errorf("adapter %s capture capability conflicts with %q mode", adapter.Name(), adapter.Mode())
	}
	if capabilities.PreSpawnAcquire && (!capabilities.Capture || adapter.Mode() != AdapterModeCapture) {
		return fmt.Errorf("adapter %s pre-spawn acquisition requires capture mode", adapter.Name())
	}
	return nil
}

func validatePlanRequest(request PlanRequest, executable, provider string, envRules map[string]valueRule, argRules map[string]argumentRule, bypassAllowed map[string]struct{}) (string, error) {
	if err := validateSeatStatusProvider(request.EnvOverlay, provider); err != nil {
		return "", err
	}
	if err := validateResumeInput(request, provider); err != nil {
		return "", err
	}
	if err := fsq.ValidateHandle(request.Handle); err != nil {
		return "", err
	}
	if !validUUID(request.LaunchNonce) {
		return "", fmt.Errorf("launch nonce must be a UUID")
	}
	if request.ResumePolicy != ResumeEnabled && request.ResumePolicy != ResumeFresh && request.ResumePolicy != ResumeDisabled {
		return "", fmt.Errorf("invalid resume policy %q", request.ResumePolicy)
	}
	if request.ResumeInput != nil && !SupportsResumeInput(provider) {
		return "", fmt.Errorf("resume input is unsupported for %s", provider)
	}
	resolvedExecutable, err := validateKnownExecutable(executable, request.ProjectRoot, provider)
	if err != nil {
		return "", err
	}
	if provider == CodexProvider {
		if err := validateCodexConfigOverrides(request.CommittedArgs); err != nil {
			return "", err
		}
	}
	if err := validateCommittedArgs(request.CommittedArgs, argRules); err != nil {
		return "", err
	}
	for i := 0; i < len(request.BypassArgs); {
		count := staticBypassArgCount(request.BypassArgs, i, bypassAllowed)
		if count == 0 {
			return "", fmt.Errorf("unrecognized operator bypass %s", argumentLabel(i+1, request.BypassArgs[i]))
		}
		i += count
	}
	if err := validateCommittedEnv(request.EnvOverlay, envRules); err != nil {
		return "", err
	}
	if err := validatePlanWorkingDirectory(request); err != nil {
		return "", err
	}
	return resolvedExecutable, nil
}

func validatePlanWorkingDirectory(request PlanRequest) error {
	if request.Worktree != nil && request.Worktree.Action == WorktreeCreate {
		if err := request.Worktree.Validate(request.Cwd); err != nil {
			return err
		}
		if request.AllowExternalCwd {
			return nil
		}
		projectRoot, err := resolvedPath(request.ProjectRoot)
		if err != nil {
			return fmt.Errorf("resolve project root: %w", err)
		}
		worktreePath, err := resolvedPath(request.Worktree.Path)
		if err != nil || !pathWithin(worktreePath, projectRoot) {
			return fmt.Errorf("planned worktree must be inside the project")
		}
		return nil
	}
	if !request.AllowExternalCwd {
		return validateWorkingDirectory(request.Cwd, request.ProjectRoot)
	}
	if !filepath.IsAbs(request.Cwd) {
		return fmt.Errorf("external working directory must be absolute")
	}
	resolved, err := resolvedPath(request.Cwd)
	if err != nil {
		return fmt.Errorf("resolve working directory: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return fmt.Errorf("stat working directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("working directory is not a directory")
	}
	return nil
}

func validateCommittedConfig(request CommittedConfigRequest, envRules map[string]valueRule, argRules map[string]argumentRule, operatorArgs map[string]struct{}) error {
	if err := validateStaticProviderArgs(request.Args, argRules, operatorArgs); err != nil {
		return err
	}
	if err := validateCommittedEnv(request.EnvOverlay, envRules); err != nil {
		return err
	}
	cwd := request.Cwd
	if strings.TrimSpace(cwd) == "" {
		cwd = request.ProjectRoot
	} else if !filepath.IsAbs(cwd) {
		cwd = filepath.Join(request.ProjectRoot, cwd)
	}
	return validateWorkingDirectory(cwd, request.ProjectRoot)
}

func cloneEnv(overlay map[string]string) map[string]string {
	if overlay == nil {
		return nil
	}
	clone := make(map[string]string, len(overlay))
	for key, value := range overlay {
		clone[key] = value
	}
	return clone
}

func validateKnownExecutable(executable, projectRoot, provider string) (string, error) {
	return resolveExternalExecutable(executable, projectRoot, provider, true)
}

// resolveExternalExecutable resolves executable to an absolute path that is
// an executable regular file outside the project. With matchProvider, its
// basename must also select provider; label names it in errors.
func resolveExternalExecutable(executable, projectRoot, label string, matchProvider bool) (string, error) {
	provider := label
	if !filepath.IsAbs(executable) {
		lookedUp, err := exec.LookPath(executable)
		if err != nil {
			return "", fmt.Errorf("resolve %s executable: %w", provider, err)
		}
		executable, err = filepath.Abs(lookedUp)
		if err != nil {
			return "", fmt.Errorf("make %s executable absolute: %w", provider, err)
		}
	} else {
		executable = filepath.Clean(executable)
	}
	resolvedExecutable, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return "", fmt.Errorf("resolve %s executable: %w", provider, err)
	}
	if matchProvider {
		selected, err := ManagedProvider(executable)
		if err != nil {
			return "", err
		}
		if selected != provider {
			return "", fmt.Errorf("adapter %s cannot execute %q", provider, resolvedExecutable)
		}
	}
	if strings.TrimSpace(projectRoot) == "" {
		return "", fmt.Errorf("project root is required for executable validation")
	}
	resolvedProject, err := resolvedPath(projectRoot)
	if err != nil {
		return "", fmt.Errorf("resolve project root: %w", err)
	}
	if raw, rawErr := rawExecutablePath(executable); rawErr != nil {
		return "", fmt.Errorf("resolve %s executable: %w", provider, rawErr)
	} else if pathWithin(raw, resolvedProject) {
		return "", &LaunchPathError{Code: ProviderProjectContainedCode, Path: executable}
	}
	if pathWithin(resolvedExecutable, resolvedProject) {
		return "", &LaunchPathError{Code: ProviderProjectContainedCode, Path: resolvedExecutable}
	}
	info, err := os.Stat(resolvedExecutable)
	if err != nil {
		return "", fmt.Errorf("stat %s executable: %w", provider, err)
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0) {
		return "", fmt.Errorf("%s executable is not an executable regular file", provider)
	}
	// Keep the stable pre-resolution path in the plan and semantic digest. The
	// physical target is used only for the security and executability checks
	// above; persisting it would freeze version-manager symlink targets and
	// change trust digests on every tool update.
	return executable, nil
}

// ValidateExecutableContainment checks the property that must be established
// before an adapter capability probe: a provider executable must not resolve
// into the project. Availability and executable shape remain capability/plan
// concerns; a missing command cannot be a project-contained process.
func ValidateExecutableContainment(executable, projectRoot, provider string) error {
	if strings.TrimSpace(executable) == "" || strings.TrimSpace(projectRoot) == "" {
		return nil
	}
	if _, err := resolvedPath(projectRoot); err != nil {
		return fmt.Errorf("resolve project root for %s executable: %w", provider, err)
	}
	candidate := executable
	if !filepath.IsAbs(candidate) {
		lookedUp, lookupErr := exec.LookPath(candidate)
		if lookupErr != nil {
			return nil
		}
		candidate = lookedUp
	}
	requested, err := filepath.Abs(candidate)
	if err != nil {
		return fmt.Errorf("make %s executable absolute: %w", provider, err)
	}
	resolved, err := resolvedPath(requested)
	if err != nil {
		// An unavailable executable is reported by the adapter capability
		// probe. There is no executable identity to classify as contained.
		return nil
	}
	return rejectProjectContained(projectRoot, requested, resolved, ProviderProjectContainedCode)
}

func validateWorkingDirectory(cwd, projectRoot string) error {
	resolvedProject, err := resolvedPath(projectRoot)
	if err != nil {
		return fmt.Errorf("resolve project root: %w", err)
	}
	resolvedCwd, err := resolvedPath(cwd)
	if err != nil {
		return fmt.Errorf("resolve working directory: %w", err)
	}
	if !pathWithin(resolvedCwd, resolvedProject) {
		return fmt.Errorf("working directory must be inside the project")
	}
	info, err := os.Stat(resolvedCwd)
	if err != nil {
		return fmt.Errorf("stat working directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("working directory is not a directory")
	}
	return nil
}

type argumentRule struct {
	value    bool
	validate valueRule
}

var argumentOptionPattern = regexp.MustCompile(`^(-[A-Za-z0-9]|--[A-Za-z0-9][A-Za-z0-9-]*)$`)

func argumentLabel(position int, arg string) string {
	label := fmt.Sprintf("argument %d", position)
	option, _, _ := strings.Cut(arg, "=")
	if !argumentOptionPattern.MatchString(option) {
		return label
	}
	return fmt.Sprintf("%s (%s)", label, option)
}

func argumentRuleFor(arg string, rules map[string]argumentRule) (rule argumentRule, inlineValue string, inline bool, ok bool) {
	if rule, ok := rules[arg]; ok {
		return rule, "", false, true
	}
	if value, found := strings.CutPrefix(arg, "--name="); found {
		rule, ok := rules["--name"]
		if ok && rule.value {
			return rule, value, true, true
		}
	}
	return argumentRule{}, "", false, false
}

func validateCommittedArgs(args []string, rules map[string]argumentRule) error {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		rule, inlineValue, inline, ok := argumentRuleFor(arg, rules)
		if !ok {
			return fmt.Errorf("%s is not allowed", argumentLabel(i+1, arg))
		}
		if !rule.value {
			continue
		}
		if inline {
			if rule.validate != nil && !rule.validate(inlineValue) {
				return fmt.Errorf("%s has a value that is not allowed", argumentLabel(i+1, arg))
			}
			continue
		}
		if i+1 >= len(args) {
			return fmt.Errorf("%s requires a value", argumentLabel(i+1, arg))
		}
		if rule.validate != nil && !rule.validate(args[i+1]) {
			return fmt.Errorf("%s has a value that is not allowed", argumentLabel(i+1, arg))
		}
		i++
	}
	return nil
}

var uuidPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func safeArgumentValue(value string) bool {
	return !strings.HasPrefix(value, "-") && safeEnvironmentValue(value)
}

func validSessionLabel(value string) bool {
	parts := strings.Split(value, "/")
	if len(parts) > 2 {
		return false
	}
	for _, part := range parts {
		if !canonicalSessionPattern.MatchString(part) || strings.HasPrefix(part, "-") {
			return false
		}
	}
	return value != ""
}

func supportsManagedPlanNaming(provider string) bool {
	// Claude names through --name at plan time; codex names through the
	// existing TUI naming sidecar when the managed wrapper execs the provider.
	return provider == ClaudeProvider || provider == CodexProvider
}

func validUUID(value string) bool {
	return uuidPattern.MatchString(value)
}

func validUUIDv7(value string) bool {
	if !validUUID(value) || value[14] != '7' {
		return false
	}
	variant := value[19]
	return variant == '8' || variant == '9' || variant == 'a' || variant == 'A' || variant == 'b' || variant == 'B'
}

func validateConversation(identity ConversationIdentity, provider string) error {
	if identity.Provider != provider {
		return fmt.Errorf("conversation provider %q does not match adapter %q", identity.Provider, provider)
	}
	if !validUUID(identity.ID) {
		return fmt.Errorf("conversation ID must be a UUID")
	}
	return nil
}
