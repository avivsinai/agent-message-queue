// Package launch defines the versioned contracts shared by launch
// orchestration, harness adapters, and terminal backends.
package launch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const PlanVersion = 1

const preSpawnConversationPlaceholder = "__AMQ_CONVERSATION_ID__"

// StartupSignalPlaceholder reserves a launch-private signal file path.
const StartupSignalPlaceholder = "__AMQ_STARTUP_SIGNAL__"

type AdapterMode string

const (
	AdapterModeMint        AdapterMode = "mint"
	AdapterModeCapture     AdapterMode = "capture"
	AdapterModeUnsupported AdapterMode = "unsupported"
)

type ResumePolicy string

const (
	ResumeEnabled  ResumePolicy = "resume"
	ResumeFresh    ResumePolicy = "fresh"
	ResumeDisabled ResumePolicy = "disabled"
)

type DynamicArgKind string

const (
	DynamicArgLaunchNonce    DynamicArgKind = "launch_nonce"
	DynamicArgConversationID DynamicArgKind = "conversation_id"
	// DynamicArgCodexIdentity is one AMQ identity variable in a Codex
	// shell_environment_policy.set override; the slot names the variable.
	DynamicArgCodexIdentity DynamicArgKind = "codex_identity"
	// DynamicArgCodexMailboxesPath is the writable_roots value of a Codex seat;
	// the slot is filled with <session root>/agents and the trust digest binds the kind.
	DynamicArgCodexMailboxesPath DynamicArgKind = "codex_mailboxes_path"
	// Startup-signal slots resolve to launch-private Claude settings or Pi
	// extension files. Readers accept them before any adapter writes them.
	DynamicArgClaudeStartupSettings DynamicArgKind = "claude_startup_settings"
	DynamicArgPiStartupExtension    DynamicArgKind = "pi_startup_extension"
)

type InitialInputKind string

const (
	InitialInputArgument InitialInputKind = "argument"
	InitialInputStdin    InitialInputKind = "stdin"
	InitialInputFile     InitialInputKind = "file"
)

// InputSource identifies which declared input the adapter appended.
type InputSource string

const (
	InputSourceInitial InputSource = "initial"
	InputSourceResume  InputSource = "resume"
)

// ValidateInputSource accepts an absent source for compatibility with
// hand-built plans, but refuses unknown non-empty sources.
func ValidateInputSource(s InputSource) error {
	switch s {
	case "", InputSourceInitial, InputSourceResume:
		return nil
	default:
		return fmt.Errorf("unknown input source %q", s)
	}
}

type PlannedInitialInput struct {
	Kind      InitialInputKind `json:"kind"`
	SHA256    string           `json:"sha256"`
	ArgvIndex int              `json:"argv_index"`
	// Source records which declared input the adapter appended.
	Source InputSource `json:"source,omitempty"`
}

// Plan is the public, backend-independent execution contract. Nonce and
// ConversationID are per-launch values and are deliberately not trusted.
type Plan struct {
	RecoverExitedSeats bool        `json:"recover_exited_seats,omitempty"`
	Version            int         `json:"version"`
	Agents             []AgentPlan `json:"agents"`
}

type AgentPlan struct {
	Handle             string            `json:"handle"`
	Argv               []string          `json:"argv"`
	EnvOverlay         map[string]string `json:"env_overlay,omitempty"`
	Cwd                string            `json:"cwd"`
	Worktree           *WorktreePlan     `json:"worktree,omitempty"`
	AdapterMode        AdapterMode       `json:"adapter_mode"`
	ResumePolicy       ResumePolicy      `json:"resume_policy"`
	LaunchNonce        string            `json:"launch_nonce,omitempty"`
	ConversationID     string            `json:"conversation_id,omitempty"`
	DynamicArgv        []DynamicArg      `json:"dynamic_argv,omitempty"`
	ConversationEnv    []string          `json:"conversation_env,omitempty"`
	PreSpawnAcquire    bool              `json:"pre_spawn_acquire,omitempty"`
	TerminalOnlyReason string            `json:"terminal_only_reason,omitempty"`
	// ApprovalReviewer is the automatic Codex approvals reviewer a daemon
	// seat runs under. It answers approvals itself, so none reach Buzz.
	ApprovalReviewer string `json:"approval_reviewer,omitempty"`
	// Execution is the normalized coop-exec wrapper policy. Keeping it in the
	// plan makes journal recovery lossless before the wrapper consumes it.
	Execution    *PrepareExecutionOptions `json:"execution,omitempty"`
	InitialInput *PlannedInitialInput     `json:"initial_input,omitempty"`
	Wrapper      *Wrapper                 `json:"wrapper,omitempty"`
	// Provider supplies the adapter identity used by the authority renderer.
	// SeatStatusWarning is runtime diagnostics only. Neither enters JSON, a
	// plan digest, an execution ticket, or a journal.
	Provider          string `json:"-"`
	SeatStatusWarning string `json:"-"`
}

// DynamicArg marks one runtime-generated argv value. Unmarked argv values are
// always trust-bearing. ConversationEnv explicitly names the environment keys
// an adapter derives from that same runtime conversation value.
type DynamicArg struct {
	Index int            `json:"index"`
	Kind  DynamicArgKind `json:"kind"`
}

func (p Plan) Validate() error {
	if p.Version != PlanVersion {
		return fmt.Errorf("unsupported launch plan version %d", p.Version)
	}
	if len(p.Agents) == 0 {
		return fmt.Errorf("launch plan has no agents")
	}
	seen := make(map[string]struct{}, len(p.Agents))
	seenWorktrees := make(map[string]struct{})
	for i, agent := range p.Agents {
		if err := agent.validate(); err != nil {
			return fmt.Errorf("agents[%d]: %w", i, err)
		}
		if _, ok := seen[agent.Handle]; ok {
			return fmt.Errorf("duplicate agent handle %q", agent.Handle)
		}
		seen[agent.Handle] = struct{}{}
		if agent.Worktree != nil {
			if _, duplicate := seenWorktrees[agent.Worktree.Path]; duplicate {
				return fmt.Errorf("duplicate worktree path %q", agent.Worktree.Path)
			}
			seenWorktrees[agent.Worktree.Path] = struct{}{}
		}
	}
	return nil
}

func (a AgentPlan) validate() error {
	if err := fsq.ValidateHandle(a.Handle); err != nil {
		return fmt.Errorf("invalid handle: %w", err)
	}
	if len(a.Argv) == 0 || strings.TrimSpace(a.Argv[0]) == "" {
		return fmt.Errorf("argv must name an executable")
	}
	if strings.TrimSpace(a.Cwd) == "" {
		return fmt.Errorf("cwd is required")
	}
	if err := a.Worktree.Validate(a.Cwd); err != nil {
		return err
	}
	switch a.AdapterMode {
	case AdapterModeMint, AdapterModeCapture, AdapterModeUnsupported:
	default:
		return fmt.Errorf("invalid adapter mode %q", a.AdapterMode)
	}
	switch a.ResumePolicy {
	case ResumeEnabled, ResumeFresh, ResumeDisabled:
	default:
		return fmt.Errorf("invalid resume policy %q", a.ResumePolicy)
	}
	for key := range a.EnvOverlay {
		if !validPOSIXEnvironmentKey(key) {
			return fmt.Errorf("invalid environment key %q", key)
		}
	}
	seenConversationEnv := make(map[string]struct{}, len(a.ConversationEnv))
	for _, key := range a.ConversationEnv {
		if !validPOSIXEnvironmentKey(key) {
			return fmt.Errorf("invalid conversation environment key %q", key)
		}
		if _, duplicate := seenConversationEnv[key]; duplicate {
			return fmt.Errorf("duplicate conversation environment key %q", key)
		}
		seenConversationEnv[key] = struct{}{}
		if _, ok := a.EnvOverlay[key]; !ok {
			return fmt.Errorf("conversation environment key %q is missing from env overlay", key)
		}
	}
	if a.PreSpawnAcquire && a.AdapterMode != AdapterModeCapture {
		return fmt.Errorf("pre-spawn acquisition requires capture mode")
	}
	seenDynamic := make(map[int]struct{}, len(a.DynamicArgv))
	// The digest names only a slot's kind, so each identity slot must name
	// its own variable for the digest to bind which variables are set.
	identityKeys := make(map[string]bool)
	conversationSlots := 0
	startupSignalSlots := 0
	for i, dynamic := range a.DynamicArgv {
		if dynamic.Index < 0 || dynamic.Index >= len(a.Argv) {
			return fmt.Errorf("dynamic_argv[%d]: index %d is outside argv", i, dynamic.Index)
		}
		if dynamic.Index == 0 {
			return fmt.Errorf("dynamic_argv[%d]: argv[0] executable must be static", i)
		}
		if _, ok := seenDynamic[dynamic.Index]; ok {
			return fmt.Errorf("dynamic_argv[%d]: duplicate index %d", i, dynamic.Index)
		}
		seenDynamic[dynamic.Index] = struct{}{}
		var expected string
		switch dynamic.Kind {
		case DynamicArgLaunchNonce:
			expected = a.LaunchNonce
		case DynamicArgConversationID:
			conversationSlots++
			expected = a.ConversationID
		case DynamicArgCodexIdentity:
			key, ok := codexIdentitySlotKey(a.Argv, dynamic.Index)
			if !ok || identityKeys[key] {
				return fmt.Errorf("dynamic_argv[%d]: argv value is not a distinct codex identity slot", i)
			}
			identityKeys[key] = true
			continue
		case DynamicArgCodexMailboxesPath:
			if a.Argv[dynamic.Index] != codexMailboxesArgPrefix+codexMailboxesToken {
				return fmt.Errorf("dynamic_argv[%d]: mailbox slot does not hold the token", i)
			}
			continue
		case DynamicArgClaudeStartupSettings, DynamicArgPiStartupExtension:
			startupSignalSlots++
			if startupSignalSlots > 1 {
				return fmt.Errorf("dynamic_argv[%d]: duplicate startup signal slot", i)
			}
			flag := "--settings"
			if dynamic.Kind == DynamicArgPiStartupExtension {
				flag = "--extension"
			}
			if dynamic.Index < 2 || a.Argv[dynamic.Index-1] != flag {
				return fmt.Errorf("dynamic_argv[%d]: startup signal slot lacks %s", i, flag)
			}
			expected = StartupSignalPlaceholder
		default:
			return fmt.Errorf("dynamic_argv[%d]: invalid kind %q", i, dynamic.Kind)
		}
		if dynamic.Kind == DynamicArgConversationID && a.PreSpawnAcquire && a.AdapterMode == AdapterModeCapture &&
			a.ConversationID == "" && a.Argv[dynamic.Index] == preSpawnConversationPlaceholder {
			continue
		}
		if expected == "" || a.Argv[dynamic.Index] != expected {
			return fmt.Errorf("dynamic_argv[%d]: argv value does not match %s", i, dynamic.Kind)
		}
	}
	if a.PreSpawnAcquire && conversationSlots != 1 {
		return fmt.Errorf("pre-spawn acquisition requires exactly one dynamic conversation slot")
	}
	if a.Wrapper != nil {
		if err := a.Wrapper.Validate(); err != nil {
			return fmt.Errorf("wrapper: %w", err)
		}
		prefix := append([]string{a.Wrapper.Executable}, a.Wrapper.Args...)
		if len(a.Argv) <= len(prefix) || !slices.Equal(a.Argv[:len(prefix)], prefix) {
			return fmt.Errorf("wrapper does not match argv prefix")
		}
	}
	if a.InitialInput != nil {
		if err := ValidateInputSource(a.InitialInput.Source); err != nil {
			return err
		}
		if a.ResumePolicy == ResumeFresh && a.InitialInput.Source == InputSourceResume {
			return fmt.Errorf("fresh plan cannot contain resume input")
		}
		if a.InitialInput.Kind != InitialInputArgument {
			return fmt.Errorf("invalid initial input kind %q", a.InitialInput.Kind)
		}
		if !validDigest(a.InitialInput.SHA256) {
			return fmt.Errorf("initial input digest is invalid")
		}
		if a.InitialInput.ArgvIndex <= 0 || a.InitialInput.ArgvIndex >= len(a.Argv) {
			return fmt.Errorf("initial input argv index is invalid")
		}
		if _, dynamic := seenDynamic[a.InitialInput.ArgvIndex]; dynamic {
			return fmt.Errorf("initial input argv index is dynamic")
		}
		if err := validateInitialInputText(a.Argv[a.InitialInput.ArgvIndex]); err != nil {
			return err
		}
		sum := sha256.Sum256([]byte(a.Argv[a.InitialInput.ArgvIndex]))
		if "sha256:"+hex.EncodeToString(sum[:]) != a.InitialInput.SHA256 {
			return fmt.Errorf("initial input digest does not match argument")
		}
	}
	return nil
}

// Validate checks one backend-ready agent plan independently of its parent.
func (a AgentPlan) Validate() error {
	return a.validate()
}

type canonicalArgument struct {
	Value   string         `json:"value,omitempty"`
	Dynamic DynamicArgKind `json:"dynamic,omitempty"`
}

type staticAgentPlan struct {
	Handle          string                   `json:"handle"`
	Argv            []canonicalArgument      `json:"argv"`
	EnvOverlay      map[string]string        `json:"env_overlay,omitempty"`
	ConversationEnv []string                 `json:"conversation_env,omitempty"`
	Cwd             string                   `json:"cwd"`
	Worktree        *staticWorktreePlan      `json:"worktree,omitempty"`
	AdapterMode     AdapterMode              `json:"adapter_mode"`
	ResumePolicy    ResumePolicy             `json:"resume_policy"`
	PreSpawnAcquire bool                     `json:"pre_spawn_acquire,omitempty"`
	Execution       *PrepareExecutionOptions `json:"execution,omitempty"`
	InitialInput    *canonicalInitialInput   `json:"initial_input,omitempty"`
	Wrapper         *Wrapper                 `json:"wrapper,omitempty"`
}

type staticWorktreePlan struct {
	Path    string `json:"path"`
	BaseRef string `json:"base_ref,omitempty"`
}

func canonicalWorktreePlan(worktree *WorktreePlan) *staticWorktreePlan {
	if worktree == nil {
		return nil
	}
	return &staticWorktreePlan{Path: worktree.Path, BaseRef: worktree.DeclaredBase}
}

func cloneWorktreePlan(worktree *WorktreePlan) *WorktreePlan {
	if worktree == nil {
		return nil
	}
	cloned := *worktree
	if worktree.Facts != nil {
		facts := *worktree.Facts
		cloned.Facts = &facts
	}
	return &cloned
}

func cloneWorktreeDeclaration(declaration *WorktreeDeclaration) *WorktreeDeclaration {
	if declaration == nil {
		return nil
	}
	cloned := *declaration
	return &cloned
}

type canonicalInitialInput struct {
	Kind      InitialInputKind `json:"kind"`
	SHA256    string           `json:"sha256,omitempty"`
	ArgvIndex int              `json:"argv_index"`
}

// SemanticDigest hashes the adapter-normalized static execution template.
// Fresh and resume argv shapes have different digests because only the resume
// shape carries a conversation slot; each shape therefore requires trust once.
func (p Plan) SemanticDigest() (string, error) {
	return p.semanticDigest(false, false)
}

// TrustSemanticDigest excludes caller-generated initial-input content while
// retaining the selected carrier kind and argv position.
func (p Plan) TrustSemanticDigest() (string, error) {
	return p.semanticDigest(false, true)
}

// PreparePlanDigest hashes the nonce-free static plan used by Prepare. Unlike
// a backend execution Plan, it permits zero runnable agents so a participant-
// only session still has one deterministic plan subject.
func PreparePlanDigest(p Plan) (string, error) {
	return p.semanticDigest(true, false)
}

func PrepareTrustPlanDigest(p Plan) (string, error) {
	return p.semanticDigest(true, true)
}

func (p Plan) semanticDigest(allowEmpty, trustProjection bool) (string, error) {
	if err := p.validateForDigest(allowEmpty); err != nil {
		return "", err
	}
	agents := p.staticAgents(trustProjection)
	canonical, err := json.Marshal(struct {
		RecoverExitedSeats bool              `json:"recover_exited_seats,omitempty"`
		Version            int               `json:"version"`
		Agents             []staticAgentPlan `json:"agents"`
	}{RecoverExitedSeats: p.RecoverExitedSeats, Version: p.Version, Agents: agents})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func (p Plan) staticAgents(trustProjection bool) []staticAgentPlan {
	agents := make([]staticAgentPlan, len(p.Agents))
	for i, agent := range p.Agents {
		argv := make([]canonicalArgument, len(agent.Argv))
		for j, value := range agent.Argv {
			argv[j].Value = value
		}
		for _, dynamic := range agent.DynamicArgv {
			argv[dynamic.Index] = canonicalArgument{Dynamic: dynamic.Kind}
		}
		var initial *canonicalInitialInput
		if agent.InitialInput != nil {
			initial = &canonicalInitialInput{Kind: agent.InitialInput.Kind, SHA256: agent.InitialInput.SHA256, ArgvIndex: agent.InitialInput.ArgvIndex}
			if trustProjection {
				argv[agent.InitialInput.ArgvIndex] = canonicalArgument{Value: "${initial_input:" + string(agent.InitialInput.Kind) + "}"}
				initial.SHA256 = ""
			}
		}
		environment := cloneEnv(agent.EnvOverlay)
		var conversationEnv []string
		if agent.ConversationID != "" && slices.ContainsFunc(agent.DynamicArgv, func(dynamic DynamicArg) bool {
			return dynamic.Kind == DynamicArgConversationID
		}) {
			// Only adapter-declared keys can duplicate the dynamic conversation ID.
			// Every other value stays literal, even when it equals that ID.
			for _, key := range agent.ConversationEnv {
				if environment[key] == agent.ConversationID {
					conversationEnv = append(conversationEnv, key)
					delete(environment, key)
				}
			}
			slices.Sort(conversationEnv)
		}
		agents[i] = staticAgentPlan{
			Handle: agent.Handle, Argv: argv, EnvOverlay: environment, ConversationEnv: conversationEnv,
			Cwd: agent.Cwd, Worktree: canonicalWorktreePlan(agent.Worktree), AdapterMode: agent.AdapterMode, ResumePolicy: agent.ResumePolicy,
			PreSpawnAcquire: agent.PreSpawnAcquire, Execution: canonicalPlanExecution(agent.Execution),
			InitialInput: initial, Wrapper: cloneWrapper(agent.Wrapper),
		}
		agents[i].dropStartupSignalPair()
	}
	slices.SortFunc(agents, func(a, b staticAgentPlan) int { return strings.Compare(a.Handle, b.Handle) })
	return agents
}

// dropStartupSignalPair removes AMQ-owned launch mechanics from semantic,
// prepare, and trust digests. The AMQ executable identity binds that behavior.
// Adjust a trailing initial-input index to preserve the pre-signal subject.
func (a *staticAgentPlan) dropStartupSignalPair() {
	for i, arg := range a.Argv {
		if arg.Dynamic != DynamicArgClaudeStartupSettings && arg.Dynamic != DynamicArgPiStartupExtension {
			continue
		}
		a.Argv = append(append([]canonicalArgument(nil), a.Argv[:i-1]...), a.Argv[i+1:]...)
		if a.InitialInput != nil && a.InitialInput.ArgvIndex > i {
			a.InitialInput.ArgvIndex -= 2
		}
		return
	}
}

func canonicalPlanExecution(options *PrepareExecutionOptions) *PrepareExecutionOptions {
	if options == nil {
		return nil
	}
	canonical := CanonicalExecutionOptions(options)
	defaults := CanonicalExecutionOptions(nil)
	if reflect.DeepEqual(canonical, defaults) {
		return nil
	}
	return &canonical
}

func (p Plan) validateForDigest(allowEmpty bool) error {
	if !allowEmpty || len(p.Agents) != 0 {
		return p.Validate()
	}
	if p.Version != PlanVersion {
		return fmt.Errorf("unsupported launch plan version %d", p.Version)
	}
	return nil
}
