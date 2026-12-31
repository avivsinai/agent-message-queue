package launch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const ExecutionTicketVersion = 1

const executionDirectory = "meta/launch/executions"

// A sibling execution of the same launch holds the lease through its bounded
// identity acquisition: about 85 seconds for a Codex seat (a 60-second thread
// start, two 5-second admissions, a 10-second thread read, and daemon process
// checks). The wait allows each live holder that budget with margin and
// starts again when the lease passes to another holder, so a batch of seats
// queues behind one another instead of timing out behind the first.
const (
	executionLeaseRetryInterval = 50 * time.Millisecond
	executionLeaseHolderBudget  = 120 * time.Second
)

type ExecutionState string

const (
	ExecutionPending           ExecutionState = "pending"
	ExecutionIdentityRequested ExecutionState = "identity_requested"
	ExecutionIdentityAcquired  ExecutionState = "identity_acquired"
	ExecutionSpawnAttempted    ExecutionState = "spawn_attempted"
	ExecutionAcknowledged      ExecutionState = "acknowledged"
)

// ExecutionTicket is the durable, nonce-bound handoff between planning and
// the process which actually starts a command. It is evidence, not execution
// authority: writes require the live launch lease and the matching handle lock.
type ghosttyExecution struct {
	Layout   string          `json:"layout"`
	Terminal string          `json:"terminal,omitempty"`
	Holder   *HolderIdentity `json:"holder,omitempty"`
}

// rexExecution anchors a Rex seat. Layout is the launch nonce of the bound
// layout. Window, Block and Instance name the tab, the pane and the server
// generation the exec runs in: the wrapper records them from REX_BLOCK, and a
// replacement ticket carries them before its wrapper starts. Holder is the
// process that execs the provider.
type rexExecution struct {
	Layout   string          `json:"layout"`
	Window   string          `json:"window,omitempty"`
	Block    string          `json:"block,omitempty"`
	Instance string          `json:"instance,omitempty"`
	Holder   *HolderIdentity `json:"holder,omitempty"`
}

// cmuxExecution anchors a cmux seat. Layout is the launch nonce of the bound
// layout; Workspace and Surface name the workspace and surface for replacement
// verification; Holder is the process that execs the provider.
type cmuxExecution struct {
	Layout    string          `json:"layout"`
	Workspace string          `json:"workspace,omitempty"`
	Surface   string          `json:"surface,omitempty"`
	Holder    *HolderIdentity `json:"holder,omitempty"`
}

type ExecutionTicket struct {
	GhosttySeat       *ghosttyExecution  `json:"ghostty_seat,omitempty"`
	RexSeat           *rexExecution      `json:"rex_seat,omitempty"`
	CmuxSeat          *cmuxExecution     `json:"cmux_seat,omitempty"`
	RecoveryIssue     *TmuxRecoveryIssue `json:"recovery_issue,omitempty"`
	RecoveryAttempt   *TmuxSeatAttempt   `json:"recovery_attempt,omitempty"`
	RecoverExitedSeat bool               `json:"recover_exited_seat,omitempty"`
	TmuxPane          *TmuxSeatProcess   `json:"tmux_pane,omitempty"`
	// SeatLayoutNonce and SeatResource associate a replaced or joined seat's
	// ticket with its immutable layout LaunchNonce and bound resource when
	// no retained TmuxPane anchor was bound. A joined seat has no SeatResource:
	// its ticket exists before its pane, which only the binding names.
	SeatLayoutNonce string `json:"seat_layout_nonce,omitempty"`
	SeatResource    string `json:"seat_resource,omitempty"`
	Version         int    `json:"version"`

	Handle             string                     `json:"handle"`
	LaunchNonce        string                     `json:"launch_nonce"`
	Mode               AdapterMode                `json:"mode"`
	Provider           string                     `json:"provider"`
	ProviderVersion    string                     `json:"provider_version,omitempty"`
	ConversationID     string                     `json:"conversation_id,omitempty"`
	PreSpawnAcquire    bool                       `json:"pre_spawn_acquire,omitempty"`
	TerminalOnlyReason string                     `json:"terminal_only_reason,omitempty"`
	EvidenceRefs       []string                   `json:"evidence_refs,omitempty"`
	Launch             *agentidentity.LaunchFacts `json:"launch,omitempty"`
	Backend            string                     `json:"backend,omitempty"`
	Profile            string                     `json:"profile,omitempty"`

	ProjectRoot     string `json:"project_root"`
	ProjectIdentity string `json:"project_identity"`
	SessionRoot     string `json:"session_root"`
	SessionIdentity string `json:"session_identity"`
	Cwd             string `json:"cwd"`
	CwdIdentity     string `json:"cwd_identity"`

	ProviderExecutable         string   `json:"provider_executable"`
	ProviderExecutableIdentity string   `json:"provider_executable_identity"`
	AMQExecutable              string   `json:"amq_executable"`
	AMQExecutableIdentity      string   `json:"amq_executable_identity"`
	InjectorExecutable         string   `json:"injector_executable,omitempty"`
	InjectorExecutableIdentity string   `json:"injector_executable_identity,omitempty"`
	Wrapper                    *Wrapper `json:"wrapper,omitempty"`
	WrapperExecutableIdentity  string   `json:"wrapper_executable_identity,omitempty"`

	TargetArgv     []string                    `json:"target_argv"`
	DynamicArgv    []DynamicArg                `json:"dynamic_argv,omitempty"`
	InitialInput   *PlannedInitialInput        `json:"initial_input,omitempty"`
	DeclaredInputs *DeclaredConversationInputs `json:"declared_inputs,omitempty"`
	TargetEnv      map[string]string           `json:"target_env,omitempty"`
	EnvDigest      string                      `json:"env_digest"`
	State          ExecutionState              `json:"state"`
	Reason         string                      `json:"reason,omitempty"`
	Execution      *PrepareExecutionOptions    `json:"execution,omitempty"`
	CallerContext  map[string]string           `json:"caller_context,omitempty"`

	// PiDispatchedAt starts this execution’s bounded bridge observation.
	PiDispatchedAt *time.Time `json:"pi_dispatched_at,omitempty"`

	// ProviderProcess is the process that execs a post-spawn capture provider,
	// recorded at spawn_attempted. Only that process and its descendants may
	// report the provider's identity for this ticket.
	ProviderProcess *HolderIdentity `json:"provider_process,omitempty"`
	// ExecutionProcess and LauncherExecutableIdentity identify the wrapper
	// that acknowledged immediately before Unix exec. The outcome reporter
	// accepts that acknowledgement only after this process changes image.
	ExecutionProcess *HolderIdentity `json:"execution_process,omitempty"`
	// ExecutionLock is the identity of the lifetime lock file that the seat's
	// program inherited, or empty when it inherited none.
	ExecutionLock              string `json:"execution_lock,omitempty"`
	LauncherExecutableIdentity string `json:"launcher_executable_identity,omitempty"`
}

type ExecutionTicketRequest struct {
	Handle, LaunchNonce               string
	Mode                              AdapterMode
	Provider, ProviderVersion         string
	ConversationID                    string
	PreSpawnAcquire                   bool
	TerminalOnlyReason                string
	EvidenceRefs                      []string
	Launch                            *agentidentity.LaunchFacts
	Backend, Profile                  string
	ProjectRoot, SessionRoot, Cwd     string
	ProviderExecutable, AMQExecutable string
	TargetArgv                        []string
	DynamicArgv                       []DynamicArg
	InitialInput                      *PlannedInitialInput
	DeclaredInputs                    *DeclaredConversationInputs
	TargetEnv                         map[string]string
	State                             ExecutionState
	Reason                            string
	Execution                         *PrepareExecutionOptions
	CallerContext                     map[string]string
	Wrapper                           *Wrapper
}

type ExecutionEnvelope struct {
	Cwd, AMQExecutable, ProviderExecutable string
	TargetArgv, Environment                []string
	Execution                              *PrepareExecutionOptions
	ExecutionLock                          *ExecutionLock
	// AcquireIdentity supplies the provider protocol at the execution boundary.
	// Nil retains the built-in command-based acquisition.
	AcquireIdentity func(ExecutionTicket) (CaptureEvidence, error)
	// RecordIdentity publishes provider tool routing while the exact ticket is locked.
	RecordIdentity func(ExecutionTicket) error
	// ProviderCallbacks derives pre-spawn identity callbacks from the
	// lease-validated ExecutionTicket (after acquiring the execution lease and
	// handle lock and verifying ticket.LaunchNonce == nonce).
	ProviderCallbacks func(ExecutionTicket) (acquire func(ExecutionTicket) (CaptureEvidence, error), record func(ExecutionTicket) error)
}

// NewExecutionTicket canonicalizes every filesystem input and snapshots its
// physical identity before the ticket can be persisted.
func NewExecutionTicket(request ExecutionTicketRequest) (ExecutionTicket, error) {
	if err := fsq.ValidateHandle(request.Handle); err != nil {
		return ExecutionTicket{}, err
	}
	if !validUUID(request.LaunchNonce) {
		return ExecutionTicket{}, fmt.Errorf("launch nonce must be a UUID")
	}
	if request.Mode != AdapterModeMint && request.Mode != AdapterModeCapture && request.Mode != AdapterModeUnsupported {
		return ExecutionTicket{}, fmt.Errorf("invalid execution mode %q", request.Mode)
	}
	project, projectID, err := canonicalDirectory(request.ProjectRoot)
	if err != nil {
		return ExecutionTicket{}, fmt.Errorf("project root: %w", err)
	}
	session, sessionID, err := canonicalDirectory(request.SessionRoot)
	if err != nil {
		return ExecutionTicket{}, fmt.Errorf("session root: %w", err)
	}
	cwd, cwdID, err := canonicalDirectory(request.Cwd)
	if err != nil {
		return ExecutionTicket{}, fmt.Errorf("cwd: %w", err)
	}
	if err := rejectProjectContained(project, request.ProviderExecutable, "", ProviderProjectContainedCode); err != nil {
		return ExecutionTicket{}, fmt.Errorf("provider executable: %w", err)
	}
	provider, providerID, err := canonicalFile(request.ProviderExecutable)
	if err != nil {
		return ExecutionTicket{}, fmt.Errorf("provider executable: %w", err)
	}
	if pathWithin(provider, project) {
		return ExecutionTicket{}, &LaunchPathError{Code: ProviderProjectContainedCode, Path: provider}
	}
	amq, amqID, err := canonicalFile(request.AMQExecutable)
	if err != nil {
		return ExecutionTicket{}, fmt.Errorf("amq executable: %w", err)
	}
	if err := rejectProjectContained(project, request.AMQExecutable, amq, AMQProjectContainedCode); err != nil {
		return ExecutionTicket{}, fmt.Errorf("AMQ executable: %w", err)
	}
	execution := clonePrepareExecutionOptions(request.Execution)
	if execution != nil {
		canonical := CanonicalExecutionOptions(execution)
		execution = &canonical
	}
	var injector, injectorID string
	if execution != nil && execution.InjectorVia != "" {
		injector, injectorID, err = canonicalFile(execution.InjectorVia)
		if err != nil {
			return ExecutionTicket{}, fmt.Errorf("injector executable: %w", err)
		}
	}
	var wrapperIdentity string
	if request.Wrapper != nil {
		if err := validateWrapperFileForProject(request.Wrapper, request.ProjectRoot); err != nil {
			return ExecutionTicket{}, fmt.Errorf("wrapper: %w", err)
		}
		wrapperIdentity, err = probeExecutableIdentityJSON(request.Wrapper.Executable)
		if err != nil {
			return ExecutionTicket{}, fmt.Errorf("wrapper executable: %w", err)
		}
	}
	env := cloneExecutionEnv(request.TargetEnv)
	digest, err := executionEnvDigest(env)
	if err != nil {
		return ExecutionTicket{}, err
	}
	var launchFacts *agentidentity.LaunchFacts
	if request.Launch != nil {
		launchFacts = &agentidentity.LaunchFacts{Role: request.Launch.Role, Model: request.Launch.Model}
		// Display metadata must not make the bounded identity record unreadable.
		if err := (&agentidentity.LaunchFacts{Model: launchFacts.Model}).Validate(); err != nil {
			launchFacts.Model = ""
		}
		// Empty facts stay absent for older strict ticket decoders.
		if launchFacts.Role == "" && launchFacts.Model == "" {
			launchFacts = nil
		}
	}
	ticket := ExecutionTicket{
		Version: ExecutionTicketVersion, Handle: request.Handle, LaunchNonce: request.LaunchNonce, Mode: request.Mode,
		Provider: request.Provider, ProviderVersion: request.ProviderVersion, ConversationID: request.ConversationID,
		PreSpawnAcquire: request.PreSpawnAcquire, TerminalOnlyReason: request.TerminalOnlyReason, EvidenceRefs: append([]string(nil), request.EvidenceRefs...),
		Backend: request.Backend, Profile: request.Profile, Launch: launchFacts,
		ProjectRoot: project, ProjectIdentity: projectID, SessionRoot: session, SessionIdentity: sessionID,
		Cwd: cwd, CwdIdentity: cwdID, ProviderExecutable: provider, ProviderExecutableIdentity: providerID,
		AMQExecutable: amq, AMQExecutableIdentity: amqID, TargetArgv: append([]string(nil), request.TargetArgv...),
		DynamicArgv:    append([]DynamicArg(nil), request.DynamicArgv...),
		InitialInput:   clonePlannedInitialInput(request.InitialInput),
		DeclaredInputs: cloneDeclaredConversationInputs(request.DeclaredInputs),
		TargetEnv:      env, EnvDigest: digest, State: request.State, Reason: request.Reason,
		Execution: execution, InjectorExecutable: injector, InjectorExecutableIdentity: injectorID,
		WrapperExecutableIdentity: wrapperIdentity,
		CallerContext:             cloneCallerContext(request.CallerContext), Wrapper: cloneWrapper(request.Wrapper),
	}
	if ticket.State == "" {
		ticket.State = ExecutionPending
	}
	if err := ticket.Validate(); err != nil {
		return ExecutionTicket{}, err
	}
	if ticket.Provider == CodexProvider && ticket.PreSpawnAcquire {
		if err := ValidateProviderExecutable(ticket); err != nil {
			return ExecutionTicket{}, err
		}
	}
	return ticket, nil
}

func (ticket ExecutionTicket) Validate() error {
	if ticket.Version != ExecutionTicketVersion {
		return fmt.Errorf("unsupported execution ticket version %d", ticket.Version)
	}
	if err := fsq.ValidateHandle(ticket.Handle); err != nil {
		return err
	}
	if !validUUID(ticket.LaunchNonce) {
		return fmt.Errorf("launch nonce must be a UUID")
	}
	for _, seat := range ticket.seatExecutions() {
		if err := seat.validate(ticket); err != nil {
			return err
		}
	}
	if issue := ticket.RecoveryIssue; issue != nil {
		if ticket.RecoveryAttempt != nil || ticket.TmuxPane == nil || !validUUID(issue.PreviousGeneration) ||
			issue.PreviousGeneration == ticket.LaunchNonce || issue.Detail == "" {
			return errors.New("invalid tmux recovery outcome")
		}
	}
	if a := ticket.RecoveryAttempt; a != nil {
		if !ticket.RecoverExitedSeat || !validUUID(a.PreviousGeneration) || a.PreviousGeneration == ticket.LaunchNonce || !validDigest(a.Authority) {
			return fmt.Errorf("invalid tmux recovery attempt")
		}
		if _, err := strconv.ParseUint(a.ExitedAt, 10, 64); err != nil {
			return fmt.Errorf("invalid retained pane exit time")
		}
		if err := a.validateNeighbors(ticket.Handle); err != nil {
			return err
		}
		if err := a.Previous.validate(); err != nil {
			return err
		}
		if a.FreshReplace {
			if a.BaselineBinding == nil {
				return fmt.Errorf("fresh seat replace attempt requires baseline binding")
			}
			if err := a.BaselineBinding.Validate(); err != nil {
				return fmt.Errorf("fresh seat replace baseline binding: %w", err)
			}
			if !validUUID(a.TargetRevision) || a.TargetRevision == a.BaselineBinding.EffectiveGeneration() {
				return fmt.Errorf("fresh seat replace requires a distinct target revision")
			}
			if a.PriorTicket != nil {
				if a.PriorTicket.Handle != ticket.Handle || a.PriorTicket.RecoveryAttempt != nil {
					return fmt.Errorf("invalid prior execution ticket snapshot")
				}
				if err := a.PriorTicket.Validate(); err != nil {
					return fmt.Errorf("prior execution ticket snapshot: %w", err)
				}
			}
			if a.PriorConversation != nil {
				if a.PriorConversation.Handle != ticket.Handle {
					return fmt.Errorf("invalid prior conversation snapshot")
				}
				if err := a.PriorConversation.Validate(); err != nil {
					return fmt.Errorf("prior conversation snapshot: %w", err)
				}
			}
		}
		if a.KeepConversation && !a.FreshReplace {
			return fmt.Errorf("keep conversation requires a fresh seat replace recovery attempt")
		}
		if !a.FreshReplace && (a.BaselineBinding != nil || a.TargetRevision != "" || a.PriorTicket != nil || a.PriorConversation != nil) {
			return fmt.Errorf("unexpected fresh seat replace fields on ordinary recovery attempt")
		}
	}
	if ticket.TmuxPane != nil {
		if !ticket.RecoverExitedSeat && ticket.Backend != LauncherTMux {
			return fmt.Errorf("unexpected tmux seat identity")
		}
		if err := ticket.TmuxPane.validate(); err != nil {
			return err
		}
	}
	if ticket.SeatLayoutNonce != "" || ticket.SeatResource != "" {
		if ticket.Backend != LauncherTMux || !validUUID(ticket.SeatLayoutNonce) {
			return fmt.Errorf("invalid seat layout association")
		}
		if _, ok := parseTmuxPaneResource(ticket.SeatResource); ticket.SeatResource != "" && !ok {
			return fmt.Errorf("invalid seat resource association")
		}
		if ticket.TmuxPane != nil && (ticket.TmuxPane.LayoutNonce != ticket.SeatLayoutNonce ||
			ticket.SeatResource != "" && tmuxPaneResource(ticket.TmuxPane.Pane) != ticket.SeatResource) {
			return fmt.Errorf("seat layout association conflicts with tmux pane anchor")
		}
	}
	if ticket.Mode != AdapterModeMint && ticket.Mode != AdapterModeCapture && ticket.Mode != AdapterModeUnsupported {
		return fmt.Errorf("invalid execution mode %q", ticket.Mode)
	}
	if strings.TrimSpace(ticket.Provider) == "" {
		return fmt.Errorf("provider is required")
	}
	if ticket.ConversationID != "" && !validUUID(ticket.ConversationID) {
		return fmt.Errorf("conversation identity must be a UUID")
	}
	if ticket.PreSpawnAcquire {
		if ticket.Mode != AdapterModeCapture ||
			((ticket.Provider != CursorProvider && ticket.Provider != AgyProvider) || ticket.ProviderVersion == "") &&
				(ticket.Provider != CodexProvider || !codexDaemonVersionReadable(ticket.ProviderVersion)) ||
			strings.TrimSpace(ticket.Backend) == "" || strings.TrimSpace(ticket.Profile) == "" {
			return fmt.Errorf("pre-spawn identity acquisition requires a versioned provider capture ticket")
		}
	} else if (ticket.Backend == "") != (ticket.Profile == "") {
		return fmt.Errorf("execution backend identity is incomplete")
	} else if ticket.Mode == AdapterModeCapture && ticket.Provider == CodexProvider && codexCaptureVersionSupported(ticket.ProviderVersion) && ticket.Backend == "" {
		return fmt.Errorf("codex notify capture requires execution backend identity")
	} else if ticket.Backend != "" && ticket.Mode != AdapterModeMint &&
		(ticket.Mode != AdapterModeCapture || ticket.Provider != CursorProvider &&
			(ticket.Provider != CodexProvider || !codexCaptureVersionSupported(ticket.ProviderVersion))) {
		return fmt.Errorf("execution backend identity is unsupported without pre-spawn acquisition")
	}
	for name, value := range map[string]string{"project root": ticket.ProjectRoot, "project identity": ticket.ProjectIdentity, "session root": ticket.SessionRoot, "session identity": ticket.SessionIdentity, "cwd": ticket.Cwd, "cwd identity": ticket.CwdIdentity, "provider executable": ticket.ProviderExecutable, "provider executable identity": ticket.ProviderExecutableIdentity, "amq executable": ticket.AMQExecutable, "amq executable identity": ticket.AMQExecutableIdentity, "environment digest": ticket.EnvDigest} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s is required", name)
		}
	}
	if ticket.Execution != nil && ticket.Execution.InjectorVia != "" {
		if ticket.InjectorExecutable == "" || ticket.InjectorExecutableIdentity == "" {
			return fmt.Errorf("injector executable identity is required")
		}
	} else if ticket.InjectorExecutable != "" || ticket.InjectorExecutableIdentity != "" {
		return fmt.Errorf("injector executable identity exists without injector via")
	}
	if ticket.Wrapper == nil && ticket.WrapperExecutableIdentity != "" {
		return fmt.Errorf("wrapper executable identity exists without wrapper")
	}
	if len(ticket.TargetArgv) == 0 || strings.TrimSpace(ticket.TargetArgv[0]) == "" {
		return fmt.Errorf("target argv is required")
	}
	if ticket.Wrapper != nil {
		if err := ticket.Wrapper.Validate(); err != nil {
			return fmt.Errorf("wrapper: %w", err)
		}
		if strings.TrimSpace(ticket.WrapperExecutableIdentity) == "" {
			return fmt.Errorf("wrapper executable identity is required")
		}
		prefix := append([]string{ticket.Wrapper.Executable}, ticket.Wrapper.Args...)
		providerIndex := len(prefix)
		if len(ticket.TargetArgv) <= providerIndex || !slices.Equal(ticket.TargetArgv[:providerIndex], prefix) {
			return fmt.Errorf("wrapper does not match target argv")
		}
	}
	for i, arg := range ticket.TargetArgv {
		if strings.ContainsRune(arg, 0) || (arg == "" && !ticketInitialInputOwnsArg(ticket, i)) {
			return fmt.Errorf("target argv[%d] is invalid", i)
		}
	}
	if err := validateTicketInitialInput(ticket); err != nil {
		return err
	}
	if err := ValidateCallerContext(ticket.CallerContext); err != nil {
		return err
	}
	if ticket.Mode == AdapterModeCapture && ticket.Provider == CodexProvider && codexCaptureVersionSupported(ticket.ProviderVersion) {
		if ticket.PreSpawnAcquire {
			if err := validateCodexDaemonTargetArgv(ticket); err != nil {
				return err
			}
		} else if err := validateCodexNotifyTargetArgv(ticket); err != nil {
			return err
		}
	}
	seenDynamic := make(map[int]struct{}, len(ticket.DynamicArgv))
	identityKeys := make(map[string]bool)
	conversationSlots := 0
	startupSignalSlots := 0
	for i, dynamic := range ticket.DynamicArgv {
		if dynamic.Index <= 0 || dynamic.Index >= len(ticket.TargetArgv) {
			return fmt.Errorf("dynamic argv[%d] index is invalid", i)
		}
		if _, exists := seenDynamic[dynamic.Index]; exists {
			return fmt.Errorf("dynamic argv[%d] index is duplicated", i)
		}
		seenDynamic[dynamic.Index] = struct{}{}
		switch dynamic.Kind {
		case DynamicArgLaunchNonce:
			if ticket.TargetArgv[dynamic.Index] != ticket.LaunchNonce {
				return fmt.Errorf("dynamic launch nonce slot does not match ticket")
			}
		case DynamicArgConversationID:
			conversationSlots++
			expected := ticket.ConversationID
			if ticket.PreSpawnAcquire && !CodexDaemonResume(ticket) {
				expected = preSpawnConversationPlaceholder
			}
			if expected == "" || ticket.TargetArgv[dynamic.Index] != expected {
				return fmt.Errorf("dynamic conversation slot does not match ticket")
			}
		case DynamicArgCodexIdentity:
			key, ok := codexIdentitySlotKey(ticket.TargetArgv, dynamic.Index)
			if !ok || identityKeys[key] {
				return fmt.Errorf("dynamic codex identity slot is invalid")
			}
			identityKeys[key] = true
		case DynamicArgCodexMailboxesPath:
			if ticket.TargetArgv[dynamic.Index] != codexMailboxesArgPrefix+codexMailboxesToken {
				return fmt.Errorf("dynamic codex mailbox slot does not hold the token")
			}
		case DynamicArgClaudeStartupSettings, DynamicArgPiStartupExtension:
			startupSignalSlots++
			if startupSignalSlots > 1 {
				return fmt.Errorf("duplicate startup signal slot")
			}
			provider, flag := ClaudeProvider, "--settings"
			if dynamic.Kind == DynamicArgPiStartupExtension {
				provider, flag = PiProvider, "--extension"
			}
			if ticket.Provider != provider || dynamic.Index < 2 || ticket.TargetArgv[dynamic.Index-1] != flag {
				return fmt.Errorf("startup signal slot does not match %s", provider)
			}
			if ticket.TargetArgv[dynamic.Index] != StartupSignalPlaceholder {
				return fmt.Errorf("dynamic startup signal slot does not hold the token")
			}
		default:
			return fmt.Errorf("dynamic argv[%d] kind is invalid", i)
		}
	}
	if ticket.PreSpawnAcquire && conversationSlots != 1 {
		return fmt.Errorf("pre-spawn execution requires exactly one dynamic conversation slot")
	}
	seenEvidence := make(map[string]struct{}, len(ticket.EvidenceRefs))
	for _, id := range ticket.EvidenceRefs {
		if !validDigest(id) {
			return fmt.Errorf("execution evidence ref is invalid")
		}
		if _, exists := seenEvidence[id]; exists {
			return fmt.Errorf("execution evidence ref is duplicated")
		}
		seenEvidence[id] = struct{}{}
	}
	if digest, err := executionEnvDigest(ticket.TargetEnv); err != nil || digest != ticket.EnvDigest {
		if err != nil {
			return err
		}
		return fmt.Errorf("environment digest does not match target environment")
	}
	switch ticket.State {
	case ExecutionPending:
		if ticket.PreSpawnAcquire && (ticket.ConversationID != "" && !CodexDaemonResume(ticket) || len(ticket.EvidenceRefs) != 0) {
			return fmt.Errorf("pending pre-spawn ticket must not contain acquired identity")
		}
	case ExecutionIdentityRequested:
		if !ticket.PreSpawnAcquire || ticket.Provider != CodexProvider || ticket.ConversationID != "" || len(ticket.EvidenceRefs) != 0 || ticket.Reason == "" {
			return fmt.Errorf("identity-requested execution requires an unbound Codex daemon ticket")
		}
	case ExecutionIdentityAcquired, ExecutionSpawnAttempted, ExecutionAcknowledged:
		if strings.TrimSpace(ticket.Reason) == "" {
			return fmt.Errorf("reason is required for execution state %q", ticket.State)
		}
		if ticket.PreSpawnAcquire && (!validUUID(ticket.ConversationID) || len(ticket.EvidenceRefs) != 1) {
			return fmt.Errorf("pre-spawn execution state %q requires one acquired identity evidence ref", ticket.State)
		}
	default:
		return fmt.Errorf("invalid execution state %q", ticket.State)
	}
	return nil
}

// DeclaredInputDigest binds one declared prompt input (initial_input or
// resume_input) by kind and SHA-256 without storing plaintext.
type DeclaredInputDigest struct {
	Kind   InitialInputKind `json:"kind"`
	SHA256 string           `json:"sha256"`
}

// DeclaredConversationInputs records both declared inputs from the launch
// declaration that produced an execution ticket, including explicit absence.
type DeclaredConversationInputs struct {
	Initial *DeclaredInputDigest `json:"initial,omitempty"`
	Resume  *DeclaredInputDigest `json:"resume,omitempty"`
}

func declaredConversationInputs(initial, resume *InitialInputRequest) *DeclaredConversationInputs {
	var out DeclaredConversationInputs
	if initial != nil {
		out.Initial = &DeclaredInputDigest{Kind: initial.Kind, SHA256: initial.SHA256}
	}
	if resume != nil {
		out.Resume = &DeclaredInputDigest{Kind: resume.Kind, SHA256: resume.SHA256}
	}
	return &out
}

func cloneDeclaredConversationInputs(inputs *DeclaredConversationInputs) *DeclaredConversationInputs {
	if inputs == nil {
		return nil
	}
	var cloned DeclaredConversationInputs
	if inputs.Initial != nil {
		v := *inputs.Initial
		cloned.Initial = &v
	}
	if inputs.Resume != nil {
		v := *inputs.Resume
		cloned.Resume = &v
	}
	return &cloned
}

func clonePlannedInitialInput(input *PlannedInitialInput) *PlannedInitialInput {
	if input == nil {
		return nil
	}
	cloned := *input
	cloned.Source = "" // Source is display-only; not part of the execution ticket.
	return &cloned
}

func ticketInitialInputOwnsArg(ticket ExecutionTicket, index int) bool {
	return ticket.InitialInput != nil && ticket.InitialInput.Kind == InitialInputArgument &&
		ticket.InitialInput.ArgvIndex == index
}

func validateTicketInitialInput(ticket ExecutionTicket) error {
	input := ticket.InitialInput
	if input != nil {
		if input.Kind != InitialInputArgument {
			return fmt.Errorf("execution ticket initial input kind %q is unsupported", input.Kind)
		}
		if input.ArgvIndex != len(ticket.TargetArgv)-1 || input.ArgvIndex <= 0 {
			return fmt.Errorf("execution ticket initial input must be the final provider argument")
		}
		if !validDigest(input.SHA256) {
			return fmt.Errorf("execution ticket initial input digest is invalid")
		}
		sum := sha256.Sum256([]byte(ticket.TargetArgv[input.ArgvIndex]))
		if "sha256:"+hex.EncodeToString(sum[:]) != input.SHA256 {
			return fmt.Errorf("execution ticket initial input digest does not match argument")
		}
		for _, dynamic := range ticket.DynamicArgv {
			if dynamic.Index == input.ArgvIndex {
				return fmt.Errorf("execution ticket initial input cannot use a dynamic argv slot")
			}
		}
	}
	if ticket.DeclaredInputs != nil {
		for _, declared := range []*DeclaredInputDigest{ticket.DeclaredInputs.Initial, ticket.DeclaredInputs.Resume} {
			if declared == nil {
				continue
			}
			if declared.Kind != InitialInputArgument {
				return fmt.Errorf("execution ticket declared input kind %q is unsupported", declared.Kind)
			}
			if !validDigest(declared.SHA256) {
				return fmt.Errorf("execution ticket declared input digest is invalid")
			}
		}
		switch ticket.Provider {
		case ClaudeProvider, GrokProvider, CodexProvider:
			active := ticket.DeclaredInputs.Initial
			if ticketUsedResumeInput(ticket) {
				active = ticket.DeclaredInputs.Resume
			}
			if !samePlannedAndDeclaredInput(ticket.InitialInput, active) {
				return fmt.Errorf("execution ticket declared inputs do not match active input")
			}
		default:
			if !samePlannedAndDeclaredInput(ticket.InitialInput, ticket.DeclaredInputs.Initial) &&
				!samePlannedAndDeclaredInput(ticket.InitialInput, ticket.DeclaredInputs.Resume) {
				return fmt.Errorf("execution ticket declared inputs do not match active input")
			}
		}
	}
	return nil
}

func samePlannedAndDeclaredInput(planned *PlannedInitialInput, declared *DeclaredInputDigest) bool {
	return planned == nil && declared == nil ||
		planned != nil && declared != nil && planned.Kind == declared.Kind && planned.SHA256 == declared.SHA256
}

func validateCodexNotifyTargetArgv(ticket ExecutionTicket) error {
	expected, err := codexNotifyOverride(PlanRequest{
		AMQExecutable: ticket.AMQExecutable,
		SessionRoot:   ticket.SessionRoot,
		Handle:        ticket.Handle,
		LaunchNonce:   ticket.LaunchNonce,
	})
	if err != nil {
		return err
	}
	identitySlots := make(map[int]bool)
	mailboxesSlots := make(map[int]bool)
	for _, dynamic := range ticket.DynamicArgv {
		switch dynamic.Kind {
		case DynamicArgCodexIdentity:
			identitySlots[dynamic.Index] = true
		case DynamicArgCodexMailboxesPath:
			mailboxesSlots[dynamic.Index] = true
		}
	}
	count := 0
	for i := 1; i < len(ticket.TargetArgv); i++ {
		arg := ticket.TargetArgv[i]
		if arg == "--config" || strings.HasPrefix(arg, "--config=") || strings.HasPrefix(arg, "notify=") {
			return fmt.Errorf("codex notify override uses an unpinned configuration carrier")
		}
		if arg != "-c" {
			continue
		}
		if i+1 >= len(ticket.TargetArgv) {
			return fmt.Errorf("codex notify override does not match the execution ticket")
		}
		value := ticket.TargetArgv[i+1]
		switch {
		case value == expected:
			count++
		case identitySlots[i+1]:
		case mailboxesSlots[i+1]:
			// Mailbox slots must hold the un-filled token in the ticket;
			// `ResolveExecutionArgv` fills a copy, never mutates the ticket.
			if value != codexMailboxesArgPrefix+codexMailboxesToken {
				return fmt.Errorf("codex mailboxes slot %d does not hold the token", i+1)
			}
		case value == codexMailboxesArgPrefix+codexMailboxesToken:
			return fmt.Errorf("codex writable-roots token at argv %d has no slot", i+1)
		case !validCodexConfigOverride(value):
			return fmt.Errorf("codex notify execution ticket contains unsupported configuration override")
		}
		i++
	}
	if count != 1 {
		return fmt.Errorf("codex execution ticket requires exactly one notify override")
	}
	return nil
}

func WriteExecutionTicket(root *fsq.DeliveryRoot, lease *Lease, ticket ExecutionTicket) error {
	return writeExecutionTicket(root, lease, ticket, true)
}

func writeExecutionTicket(root *fsq.DeliveryRoot, lease *Lease, ticket ExecutionTicket, preserveProgress bool) error {
	return writeExecutionTicketMode(root, lease, ticket, preserveProgress, false)
}

func writeExecutionTicketMode(root *fsq.DeliveryRoot, lease *Lease, ticket ExecutionTicket, preserveProgress, rearm bool) error {
	if root == nil {
		return fmt.Errorf("missing pinned session root")
	}
	if err := lease.authorizeWrite(root); err != nil {
		return err
	}
	if ticket.LaunchNonce != lease.LaunchNonce() {
		return fmt.Errorf("execution ticket nonce does not match launch lease")
	}
	if !lease.holdsHandle(ticket.Handle) {
		return fmt.Errorf("launch lease does not hold handle %q", ticket.Handle)
	}
	if ticket.SessionRoot != canonicalOrRaw(root.Base()) {
		return fmt.Errorf("execution ticket session root does not match pinned root")
	}
	if err := ticket.Validate(); err != nil {
		return err
	}
	if current, err := LoadExecutionTicket(root, ticket.Handle); err == nil && current.Provider == CodexProvider && current.PreSpawnAcquire {
		if current.State != ExecutionPending && current.State != ExecutionAcknowledged && current.LaunchNonce != ticket.LaunchNonce {
			return codexExecutionRecoveryRequired(current)
		}
		if preserveProgress && current.LaunchNonce == ticket.LaunchNonce && current.State != ExecutionPending && ticket.State == ExecutionPending {
			template := current
			template.State, template.Reason = ExecutionPending, ""
			template.ExecutionProcess, template.LauncherExecutableIdentity, template.ExecutionLock = nil, "", ""
			template.TargetEnv = cloneExecutionEnv(template.TargetEnv)
			template.EvidenceRefs = nil
			if seat := template.seatExecution(); seat != nil {
				seat.authorize(&template, ticket)
			}
			if !CodexDaemonResume(template) {
				template.ConversationID = ""
			}
			if !reflect.DeepEqual(template, ticket) {
				return fmt.Errorf("codex daemon execution template changed during recovery")
			}
			if !rearm {
				return nil
			}
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := json.MarshalIndent(ticket, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = root.WriteFileAtomic(executionDirectory, ticket.Handle+".json", data, 0o600)
	return err
}

func LoadExecutionTicket(root *fsq.DeliveryRoot, handle string) (ExecutionTicket, error) {
	ticket, _, _, err := readExecutionTicket(root, handle)
	return ticket, err
}

func readExecutionTicket(root *fsq.DeliveryRoot, handle string) (ExecutionTicket, []byte, os.FileInfo, error) {
	if root == nil {
		return ExecutionTicket{}, nil, nil, fmt.Errorf("missing pinned session root")
	}
	if err := fsq.ValidateHandle(handle); err != nil {
		return ExecutionTicket{}, nil, nil, err
	}
	file, info, err := root.OpenRegularNoFollow(filepath.Join(executionDirectory, handle+".json"))
	if err != nil {
		return ExecutionTicket{}, nil, nil, err
	}
	defer func() { _ = file.Close() }()
	if info.Mode().Perm() != 0o600 {
		return ExecutionTicket{}, nil, nil, fmt.Errorf("execution ticket permissions are %04o, want 0600", info.Mode().Perm())
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return ExecutionTicket{}, nil, nil, err
	}
	var ticket ExecutionTicket
	if err := decodeExecutionJSON(data, &ticket); err != nil {
		return ExecutionTicket{}, nil, nil, fmt.Errorf("decode execution ticket: %w", err)
	}
	if ticket.Handle != handle {
		return ExecutionTicket{}, nil, nil, fmt.Errorf("execution ticket handle mismatch")
	}
	if err := ticket.Validate(); err != nil {
		return ExecutionTicket{}, nil, nil, err
	}
	if ticket.SessionRoot != canonicalOrRaw(root.Base()) {
		return ExecutionTicket{}, nil, nil, fmt.Errorf("execution ticket session root does not match pinned root")
	}
	return ticket, data, info, nil
}

func ExecutionTicketPath(sessionRoot, handle string) string {
	return filepath.Join(sessionRoot, executionDirectory, handle+".json")
}

// RemoveExecutionTicket removes only the exact pending generation while the
// caller still holds both the launch lease and the handle lock.
func RemoveExecutionTicket(root *fsq.DeliveryRoot, lease *Lease, handle, nonce string) error {
	if err := lease.authorizeWrite(root); err != nil {
		return err
	}
	if !lease.holdsHandle(handle) {
		return fmt.Errorf("launch lease does not hold handle %q", handle)
	}
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if ticket.LaunchNonce != nonce || nonce != lease.LaunchNonce() {
		return fmt.Errorf("execution ticket generation changed before removal")
	}
	if ticket.Provider == CodexProvider && ticket.PreSpawnAcquire && ticket.State != ExecutionPending {
		return fmt.Errorf("codex thread acquisition has progressed; preserve its execution ticket")
	}
	return root.Remove(filepath.Join(executionDirectory, handle+".json"))
}

// ErrTicketChanged reports that an execution ticket drifted from its preflight
// snapshot before retirement.
var ErrTicketChanged = errors.New("execution ticket changed")

// RetireRemovedSeatTicket atomically unlinks executions/<handle>.json for an
// exited, globally absent removed seat after verifying exact identity match
// against the preflight-observed expected ticket. Preserves evidence blobs and
// conversations/<handle>.json untouched, and skips cleanly when absent.
func RetireRemovedSeatTicket(root *fsq.DeliveryRoot, lease *Lease, handle string, expected *ExecutionTicket) (bool, error) {
	if err := lease.authorizeWrite(root); err != nil {
		return false, err
	}
	if !lease.holdsHandle(handle) {
		return false, fmt.Errorf("launch lease does not hold handle %q", handle)
	}
	current, err := LoadExecutionTicket(root, handle)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if expected == nil {
		return false, fmt.Errorf("%w: unexpected execution ticket appeared for %s", ErrTicketChanged, handle)
	}
	if current.Provider == CodexProvider && current.PreSpawnAcquire && current.State != ExecutionAcknowledged {
		return false, fmt.Errorf("codex pre-spawn acquisition is still in progress for %s", handle)
	}
	if !removedSeatTicketMatches(current, *expected) {
		return false, fmt.Errorf("%w: execution ticket for %s drifted before retirement", ErrTicketChanged, handle)
	}
	if err := root.Remove(filepath.Join(executionDirectory, handle+".json")); err != nil {
		return false, err
	}
	return true, nil
}

func removedSeatTicketMatches(current, expected ExecutionTicket) bool {
	return current.Handle == expected.Handle &&
		current.LaunchNonce == expected.LaunchNonce &&
		current.State == expected.State &&
		current.Provider == expected.Provider &&
		current.SeatLayoutNonce == expected.SeatLayoutNonce &&
		current.SeatResource == expected.SeatResource &&
		reflect.DeepEqual(current.TmuxPane, expected.TmuxPane)
}

// CompareAndSwapExecutionTicket changes one ticket state while the caller's
// live lease and handle lock exclude competing launch/reconcile operations.
func CompareAndSwapExecutionTicket(root *fsq.DeliveryRoot, lease *Lease, handle string, expected ExecutionState, next ExecutionState, reason string) (ExecutionTicket, error) {
	return compareAndSwapExecutionTicket(root, lease, handle, expected, next, reason, nil)
}

// compareAndSwapExecutionTicket applies update to the ticket in the same write
// as the state change.
func compareAndSwapExecutionTicket(root *fsq.DeliveryRoot, lease *Lease, handle string, expected ExecutionState, next ExecutionState, reason string, update func(*ExecutionTicket)) (ExecutionTicket, error) {
	if err := lease.authorizeWrite(root); err != nil {
		return ExecutionTicket{}, err
	}
	if !lease.holdsHandle(handle) {
		return ExecutionTicket{}, fmt.Errorf("launch lease does not hold handle %q", handle)
	}
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		return ExecutionTicket{}, err
	}
	if ticket.LaunchNonce != lease.LaunchNonce() {
		return ExecutionTicket{}, fmt.Errorf("execution ticket nonce does not match launch lease")
	}
	if ticket.State != expected {
		return ticket, fmt.Errorf("execution ticket state is %q, want %q", ticket.State, expected)
	}
	if next != ExecutionIdentityRequested && next != ExecutionIdentityAcquired && next != ExecutionSpawnAttempted && next != ExecutionAcknowledged && next != ExecutionPending {
		return ticket, fmt.Errorf("invalid execution state %q", next)
	}
	if next == ExecutionAcknowledged {
		proof, err := currentLauncherExecutionProof()
		if err != nil {
			return ticket, err
		}
		ticket.ExecutionProcess = &proof.holder
		ticket.LauncherExecutableIdentity = proof.executableIdentity
	} else if expected == ExecutionAcknowledged {
		ticket.ExecutionProcess, ticket.LauncherExecutableIdentity = nil, ""
	}
	validTransition := expected == ExecutionPending && next == ExecutionSpawnAttempted
	validTransition = validTransition || expected == ExecutionPending && next == ExecutionIdentityRequested && ticket.Provider == CodexProvider && ticket.PreSpawnAcquire
	validTransition = validTransition || expected == ExecutionIdentityRequested && next == ExecutionPending && ticket.Provider == CodexProvider && ticket.PreSpawnAcquire
	validTransition = validTransition || expected == ExecutionPending && next == ExecutionIdentityAcquired
	validTransition = validTransition || expected == ExecutionIdentityAcquired && next == ExecutionSpawnAttempted
	validTransition = validTransition || expected == ExecutionSpawnAttempted && next == ExecutionAcknowledged
	validTransition = validTransition || expected == ExecutionAcknowledged && next == ExecutionPending
	// A provider can fail exec after acknowledging its spawn. Keep its
	// attempt and original launcher proof so the reporter cannot call it created.
	validTransition = validTransition || expected == ExecutionAcknowledged && next == ExecutionSpawnAttempted
	validTransition = validTransition || expected == ExecutionSpawnAttempted && next == ExecutionPending
	validTransition = validTransition || expected == ExecutionSpawnAttempted && next == ExecutionIdentityAcquired
	validTransition = validTransition || expected == ExecutionAcknowledged && next == ExecutionIdentityAcquired
	if !validTransition {
		return ticket, fmt.Errorf("invalid execution state transition %q -> %q", expected, next)
	}
	if seat := ticket.seatExecution(); seat != nil {
		switch next {
		case ExecutionSpawnAttempted:
			holder, err := HolderOf(os.Getpid())
			if err != nil {
				return ticket, err
			}
			seat.setHolder(&holder)
		case ExecutionPending:
			seat.setHolder(nil)
		}
	}
	ticket.State, ticket.Reason = next, reason
	if update != nil {
		update(&ticket)
	}
	if reason == "spawn_failed" {
		forgetLockWithoutProcess(&ticket)
	}
	if err := ticket.Validate(); err != nil {
		return ticket, err
	}
	if err := writeExecutionTicket(root, lease, ticket, false); err != nil {
		return ticket, err
	}
	return ticket, nil
}

// compareAndSwapExecutionIdentity publishes the provider-owned identity and
// its immutable evidence in the same pending-to-acquired ticket write.
func compareAndSwapExecutionIdentity(root *fsq.DeliveryRoot, lease *Lease, handle, conversationID, evidenceRef string) (ExecutionTicket, error) {
	if err := lease.authorizeWrite(root); err != nil {
		return ExecutionTicket{}, err
	}
	if !lease.holdsHandle(handle) {
		return ExecutionTicket{}, fmt.Errorf("launch lease does not hold handle %q", handle)
	}
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		return ExecutionTicket{}, err
	}
	if ticket.LaunchNonce != lease.LaunchNonce() {
		return ticket, fmt.Errorf("execution ticket nonce does not match launch lease")
	}
	expected := ExecutionPending
	if ticket.Provider == CodexProvider && ticket.PreSpawnAcquire && !CodexDaemonResume(ticket) {
		expected = ExecutionIdentityRequested
	}
	if ticket.State != expected {
		return ticket, fmt.Errorf("execution ticket state is %q, want %q", ticket.State, expected)
	}
	if CodexDaemonResume(ticket) && conversationID != ticket.ConversationID {
		return ticket, fmt.Errorf("codex daemon resume observed thread %s, want %s", conversationID, ticket.ConversationID)
	}
	ticket.ConversationID = conversationID
	ticket.EvidenceRefs = []string{evidenceRef}
	ticket.State, ticket.Reason = ExecutionIdentityAcquired, "identity_acquired"
	if err := ticket.Validate(); err != nil {
		return ticket, err
	}
	if err := validatePreSpawnExecutionEvidence(root, ticket); err != nil {
		return ticket, err
	}
	if err := WriteExecutionTicket(root, lease, ticket); err != nil {
		return ticket, err
	}
	return ticket, nil
}

// ErrIdentityNotRequested marks a provider failure proven to precede its identity-creation request.
var ErrIdentityNotRequested = errors.New("provider identity was not requested")

type preSpawnIdentityAcquirer interface {
	Acquire(ExecutionTicket, io.Writer) (CaptureEvidence, error)
}

type identityAcquireFunc func(ExecutionTicket, io.Writer) (CaptureEvidence, error)

func (acquire identityAcquireFunc) Acquire(ticket ExecutionTicket, stderrOutput io.Writer) (CaptureEvidence, error) {
	return acquire(ticket, stderrOutput)
}

type systemPreSpawnIdentityAcquirer struct{}

func (systemPreSpawnIdentityAcquirer) Acquire(ticket ExecutionTicket, stderrOutput io.Writer) (CaptureEvidence, error) {
	if ticket.Provider != CursorProvider && ticket.Provider != AgyProvider || ticket.ProviderVersion == "" {
		return CaptureEvidence{}, fmt.Errorf("pre-spawn identity acquisition is unsupported for provider %q", ticket.Provider)
	}
	if ticket.Provider == AgyProvider {
		return acquireAgyConversation(ticket, stderrOutput)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, ticket.ProviderExecutable, "create-chat")
	command.Dir = ticket.Cwd
	stdout, err := command.Output()
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return CaptureEvidence{}, fmt.Errorf("cursor create-chat timed out")
		}
		return CaptureEvidence{}, fmt.Errorf("cursor create-chat failed: %w", err)
	}
	return ParseCursorCreateChatEvidence(stdout, ticket.LaunchNonce, ticket.Handle, ticket.ProviderVersion)
}

type prepareExecutionHook func(string) error

// PrepareExecution performs the final envelope check and durable execution
// acknowledgement under the exact launch nonce and handle lock. It cannot
// receive operator-only provider terminal diagnostics.
func PrepareExecution(root *fsq.DeliveryRoot, handle, nonce string, envelope ExecutionEnvelope) (ticket ExecutionTicket, returnErr error) {
	return prepareExecution(root, handle, nonce, envelope, executionIdentityAcquirer(envelope), nil, nil)
}

// PrepareExecutionOnTerminal passes the real terminal output through only
// agy's failed acquisition path. Diagnostics never enter launch values.
func PrepareExecutionOnTerminal(root *fsq.DeliveryRoot, handle, nonce string, envelope ExecutionEnvelope, terminalStderr io.Writer) (ticket ExecutionTicket, returnErr error) {
	return prepareExecution(root, handle, nonce, envelope, executionIdentityAcquirer(envelope), nil, terminalStderr)
}

func executionIdentityAcquirer(envelope ExecutionEnvelope) preSpawnIdentityAcquirer {
	if envelope.AcquireIdentity != nil {
		return identityAcquireFunc(func(ticket ExecutionTicket, _ io.Writer) (CaptureEvidence, error) {
			return envelope.AcquireIdentity(ticket)
		})
	}
	return systemPreSpawnIdentityAcquirer{}
}

// ArgvResolutionError reports that the provider could not be started because
// a declared dynamic argv slot could not be resolved. No provider exec ran.
type ArgvResolutionError struct{ Err error }

func (err *ArgvResolutionError) Error() string { return "spawn_failed: " + err.Err.Error() }
func (err *ArgvResolutionError) Unwrap() error { return err.Err }

// IsArgvResolutionError identifies the terminal pre-acknowledgement argv
// failure for CLI exit-code mapping without classifying other preparation
// refusals as provider spawn failures.
func IsArgvResolutionError(err error) bool {
	var resolutionErr *ArgvResolutionError
	return errors.As(err, &resolutionErr)
}

// FailExecutionArgv records a wrapper's final argv resolution failure under
// the same launch lease as the initial preparation.
func FailExecutionArgv(root *fsq.DeliveryRoot, handle, nonce string, argvErr error) (returnErr error) {
	lease, err := acquireExecutionLease(root, nonce)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, lease.Release()) }()
	if err := lease.LockHandles(handle); err != nil {
		return err
	}
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil || ticket.LaunchNonce != nonce {
		return errors.Join(&ArgvResolutionError{Err: argvErr}, err)
	}
	return failExecutionArgv(root, lease, ticket, argvErr)
}

func failExecutionArgv(root *fsq.DeliveryRoot, lease *Lease, ticket ExecutionTicket, argvErr error) error {
	argvErr = &ArgvResolutionError{Err: argvErr}
	if ticket.State == ExecutionPending {
		if _, err := CompareAndSwapExecutionTicket(root, lease, ticket.Handle, ExecutionPending, ExecutionSpawnAttempted, "spawn_failed"); err != nil {
			return errors.Join(argvErr, err)
		}
		if ticket.Mode == AdapterModeCapture && !ticket.PreSpawnAcquire {
			_, err := compareAndSwapExecutionTicket(root, lease, ticket.Handle, ExecutionSpawnAttempted, ExecutionPending, "spawn_failed", func(ticket *ExecutionTicket) {
				ticket.ProviderProcess = nil
			})
			if err != nil {
				return errors.Join(argvErr, err)
			}
		}
		return nil
	}
	if ticket.State == ExecutionAcknowledged || ticket.State == ExecutionSpawnAttempted {
		if err := revertExecutionWithProof(root, lease, ticket.Handle, ticket.LaunchNonce, false); err != nil {
			return errors.Join(argvErr, err)
		}
		return nil
	}
	return errors.Join(argvErr, fmt.Errorf("execution ticket state is %q, cannot record spawn failure", ticket.State))
}

// recordPrepareArgvFailure keeps the public FailExecutionArgv contract (nil
// after a durable record) out of prepare: prepare must still fail. Success
// yields the typed argv error; a record failure yields an error that is NOT
// argv-typed so the CLI reports action-required (exit 6).
func recordPrepareArgvFailure(root *fsq.DeliveryRoot, lease *Lease, ticket ExecutionTicket, resolveErr error) error {
	if err := failExecutionArgv(root, lease, ticket, resolveErr); err != nil {
		// failExecutionArgv joins the argv error with the record error. Drop the
		// argv type so a partial record does not look like a clean argv failure
		// (which the CLI would map to exit 1 instead of action-required exit 6).
		return fmt.Errorf("record managed launch spawn failure: %w", errors.Join(nonArgvErrors(err)...))
	}
	return &ArgvResolutionError{Err: resolveErr}
}

// nonArgvErrors flattens a (possibly joined) error and drops any
// *ArgvResolutionError, leaving the underlying record failure.
func nonArgvErrors(err error) []error {
	var argvErr *ArgvResolutionError
	if !errors.As(err, &argvErr) {
		return []error{err}
	}
	type multiUnwrapper interface{ Unwrap() []error }
	if u, ok := err.(multiUnwrapper); ok {
		var out []error
		for _, e := range u.Unwrap() {
			out = append(out, nonArgvErrors(e)...)
		}
		if len(out) > 0 {
			return out
		}
	}
	// Only the argv error was present; keep a non-typed placeholder.
	return []error{errors.New("spawn failure record failed")}
}

func prepareExecution(root *fsq.DeliveryRoot, handle, nonce string, envelope ExecutionEnvelope, acquirer preSpawnIdentityAcquirer, hook prepareExecutionHook, terminalStderr io.Writer) (ticket ExecutionTicket, returnErr error) {
	lease, err := acquireExecutionLease(root, nonce)
	if err != nil {
		return ticket, err
	}
	defer func() { returnErr = errors.Join(returnErr, lease.Release()) }()
	if err := lease.LockHandles(handle); err != nil {
		return ticket, err
	}
	ticket, err = LoadExecutionTicket(root, handle)
	if err != nil {
		return ticket, err
	}
	if ticket.LaunchNonce != nonce {
		return ticket, fmt.Errorf("execution ticket nonce mismatch")
	}
	if err := ValidateExecutionEnvelope(root, ticket, envelope); err != nil {
		if ticket.Provider == CodexProvider && ticket.PreSpawnAcquire && (ticket.State == ExecutionIdentityRequested || ticket.State == ExecutionIdentityAcquired || ticket.State == ExecutionSpawnAttempted) {
			return ticket, errors.Join(err, codexExecutionRecoveryRequired(ticket))
		}
		return ticket, err
	}
	// Record the lifetime lock before the first state change, so no started
	// program runs with a ticket that does not name its lock.
	if held := envelope.ExecutionLock; held != nil && ticket.ExecutionLock != held.identity {
		ticket.ExecutionLock = held.identity
		if err := WriteExecutionTicket(root, lease, ticket); err != nil {
			return ticket, err
		}
	}
	if held := envelope.ExecutionLock; held != nil {
		defer func() {
			if returnErr == nil {
				return
			}
			if err := forgetLockOfFailedStart(root, lease, handle, held.identity); err != nil {
				// A record failure is not argv-typed; see recordPrepareArgvFailure.
				returnErr = errors.Join(append(nonArgvErrors(returnErr), err)...)
			}
		}()
	}
	resolveStartup := ticket.State != ExecutionPending
	var resolveErr error
	if ticket.State == ExecutionPending {
		_, resolveErr = resolveExecutionArgv(ticket, envelope.Environment, false)
		if resolveErr != nil {
			return ticket, recordPrepareArgvFailure(root, lease, ticket, resolveErr)
		}
	}
	if seat := ticket.seatExecution(); seat != nil {
		if err := seat.prepare(root, lease, &ticket); err != nil {
			return ticket, err
		}
	}
	if ticket.Backend == LauncherTMux && (ticket.RecoverExitedSeat || activeSeatOpReplaceMatches(root, ticket.Handle, ticket.LaunchNonce)) {
		if err := bindTmuxSeatProcess(root, lease, &ticket); err != nil {
			return ticket, err
		}
	}
	recordIdentity := envelope.RecordIdentity
	if envelope.ProviderCallbacks != nil {
		resolvedAcquire, resolvedRecord := envelope.ProviderCallbacks(ticket)
		if resolvedAcquire != nil && envelope.AcquireIdentity == nil {
			acquirer = identityAcquireFunc(func(t ExecutionTicket, _ io.Writer) (CaptureEvidence, error) {
				return resolvedAcquire(t)
			})
		}
		if resolvedRecord != nil && recordIdentity == nil {
			recordIdentity = resolvedRecord
		}
	}
	switch ticket.Mode {
	case AdapterModeCapture:
		if ticket.PreSpawnAcquire {
			prepared, err := preparePreSpawnCapture(root, lease, ticket, acquirer, hook, recordIdentity, terminalStderr, func(acquired ExecutionTicket) error {
				var resolveErr error
				_, resolveErr = resolveExecutionArgv(acquired, envelope.Environment, resolveStartup)
				if resolveErr != nil {
					return recordPrepareArgvFailure(root, lease, acquired, resolveErr)
				}
				return nil
			})
			return prepared, err
		}
		// This process execs the provider in place, so it is the provider process.
		provider, err := HolderOf(os.Getpid())
		if err != nil {
			return ticket, fmt.Errorf("identify provider process: %w", err)
		}
		if ticket.State == ExecutionSpawnAttempted && ticket.Provider == AgyProvider && ticket.ConversationID != "" {
			// A future agy seat backend must refresh its seat holder in this same write.
			// Rebind only this process or a holder proven dead after a crash.
			prior := ticket.ProviderProcess
			if prior == nil {
				return ticket, fmt.Errorf("agy resume replay has no recorded provider process; start a new launch")
			}
			if !sameProcessHolder(*prior, provider) {
				if state, detail := InspectHolder(*prior); state != LeaseStale {
					return ticket, fmt.Errorf("agy resume is still owned by process %d (%s); stop it, then retry", prior.PID, detail)
				}
			}
			ticket.ProviderProcess = &provider
			return acknowledgeAgyResume(root, lease, ticket)
		}
		ticket, err = compareAndSwapExecutionTicket(root, lease, handle, ExecutionPending, ExecutionSpawnAttempted, "spawn_attempted", func(ticket *ExecutionTicket) {
			ticket.ProviderProcess = &provider
		})
		if err != nil || ticket.Provider != AgyProvider || ticket.ConversationID == "" {
			return ticket, err
		}
		return acknowledgeAgyResume(root, lease, ticket)
	case AdapterModeMint:
		if ticket.PiAlias() != "" {
			return dispatchPiAlias(root, lease, ticket)
		}
		if ticket.State == ExecutionPending {
			ticket, err = CompareAndSwapExecutionTicket(root, lease, handle, ExecutionPending, ExecutionSpawnAttempted, "spawn_attempted")
			if err != nil {
				return ticket, err
			}
		} else if ticket.State != ExecutionSpawnAttempted {
			return ticket, fmt.Errorf("execution ticket state is %q, want pending", ticket.State)
		}
		record, err := LoadConversation(root, handle)
		if err != nil {
			return ticket, err
		}
		if record.State == CapturePending {
			if record.LaunchNonce != nonce || !validUUID(ticket.ConversationID) {
				return ticket, fmt.Errorf("pending conversation does not match execution generation")
			}
			markMintReady(&record, ticket)
			if err := WriteConversation(root, lease, record); err != nil {
				return ticket, err
			}
		} else if record.State != CaptureReady || record.Identity.Provider != ticket.Provider || record.Identity.ID != ticket.ConversationID {
			return ticket, fmt.Errorf("ready conversation does not match execution target")
		}
		return acknowledgeProviderExec(root, lease, handle)
	case AdapterModeUnsupported:
		// Launch owns no conversation identity for this seat; the process
		// keeps its own. Starting it is the whole acknowledgement.
		if ticket.State == ExecutionPending {
			ticket, err = CompareAndSwapExecutionTicket(root, lease, handle, ExecutionPending, ExecutionSpawnAttempted, "spawn_attempted")
			if err != nil {
				return ticket, err
			}
		} else if ticket.State != ExecutionSpawnAttempted {
			return ticket, fmt.Errorf("execution ticket state is %q, want pending", ticket.State)
		}
		return acknowledgeProviderExec(root, lease, handle)
	default:
		return ticket, fmt.Errorf("execution mode %q cannot acknowledge a provider process", ticket.Mode)
	}
}

// forgetLockWithoutProcess drops the lock record of a ticket that names no
// process, and reports whether it did. It is for a start that failed: a wrapper
// that returns an error never becomes the seat's program, so its lock proves
// nothing.
func forgetLockWithoutProcess(ticket *ExecutionTicket) bool {
	if len(ticket.seatProcesses()) != 0 {
		return false
	}
	ticket.ExecutionLock = ""
	return true
}

// forgetLockOfFailedStart applies that rule to a failure that left the ticket
// pending. The caller holds the launch lease and the handle lock.
func forgetLockOfFailedStart(root *fsq.DeliveryRoot, lease *Lease, handle, identity string) error {
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		return fmt.Errorf("forget execution lock of failed start: %w", err)
	}
	if ticket.LaunchNonce != lease.LaunchNonce() || ticket.State != ExecutionPending || ticket.ExecutionLock != identity || !forgetLockWithoutProcess(&ticket) {
		return nil
	}
	if err := WriteExecutionTicket(root, lease, ticket); err != nil {
		return fmt.Errorf("forget execution lock of failed start: %w", err)
	}
	return nil
}

// acceptExecAcknowledgement adds only the fields the wrapper writes at its
// final acknowledgement. Embedded Codex instead proves its spawn through the
// provider and backend holder. Replacement proof compares every other field.
func acceptExecAcknowledgement(sent, acknowledged ExecutionTicket, holder HolderIdentity) (ExecutionTicket, bool) {
	sent.ExecutionLock = acknowledged.ExecutionLock
	if embeddedCodexExecutionProven(acknowledged) && acknowledged.ExecutionProcess == nil && acknowledged.LauncherExecutableIdentity == "" {
		return sent, sameProcessHolder(*acknowledged.ProviderProcess, holder)
	}
	if acknowledged.ExecutionProcess == nil || !sameProcessHolder(*acknowledged.ExecutionProcess, holder) {
		return sent, false
	}
	sent.ExecutionProcess = acknowledged.ExecutionProcess
	sent.LauncherExecutableIdentity = acknowledged.LauncherExecutableIdentity
	return sent, true
}

type launcherExecutionProof struct {
	holder             HolderIdentity
	executableIdentity string
}

func currentLauncherExecutionProof() (launcherExecutionProof, error) {
	holder, err := executionProcessHolder(os.Getpid())
	if err != nil {
		return launcherExecutionProof{}, fmt.Errorf("identify acknowledging launcher: %w", err)
	}
	launcher, err := os.Executable()
	if err != nil {
		return launcherExecutionProof{}, fmt.Errorf("resolve acknowledging launcher: %w", err)
	}
	identity, err := probeExecutableIdentityJSON(launcher)
	if err != nil {
		return launcherExecutionProof{}, fmt.Errorf("identify acknowledging launcher executable: %w", err)
	}
	return launcherExecutionProof{holder: holder, executableIdentity: identity}, nil
}

func acknowledgeProviderExec(root *fsq.DeliveryRoot, lease *Lease, handle string) (ExecutionTicket, error) {
	return compareAndSwapExecutionTicket(root, lease, handle, ExecutionSpawnAttempted, ExecutionAcknowledged, "child_spawn_acknowledged", nil)
}

func acknowledgeAgyResume(root *fsq.DeliveryRoot, lease *Lease, ticket ExecutionTicket) (ExecutionTicket, error) {
	if ticket.Mode != AdapterModeCapture || ticket.PreSpawnAcquire || ticket.Provider != AgyProvider || ticket.ConversationID == "" || ticket.ProviderProcess == nil {
		return ticket, errors.New("agy resume acknowledgement requires an embedded ticket with a bound provider process")
	}
	record, err := LoadConversation(root, ticket.Handle)
	if err != nil {
		return ticket, err
	}
	if record.State == CapturePending {
		if record.LaunchNonce != ticket.LaunchNonce || !validUUID(ticket.ConversationID) {
			return ticket, errors.New("pending conversation does not match agy resume generation")
		}
		markMintReady(&record, ticket)
		if err := WriteConversation(root, lease, record); err != nil {
			return ticket, err
		}
	} else if record.State != CaptureReady || record.Identity.Provider != ticket.Provider || record.Identity.ID != ticket.ConversationID {
		return ticket, errors.New("ready conversation does not match agy resume target")
	}
	return compareAndSwapExecutionTicket(root, lease, ticket.Handle, ExecutionSpawnAttempted, ExecutionAcknowledged, "child_spawn_acknowledged", func(next *ExecutionTicket) {
		next.ProviderProcess = ticket.ProviderProcess
	})
}

func markMintReady(record *ConversationRecord, ticket ExecutionTicket) {
	// A ticket without a backend identity keeps the commands identity.
	backend, profile := ticket.Backend, ticket.Profile
	if backend == "" {
		backend, profile = CommandsBackendName, CommandsProfile().Identity()
	}
	record.State = CaptureReady
	record.Identity = ConversationIdentity{Provider: ticket.Provider, ID: ticket.ConversationID}
	record.ExecutionEvidence = &ConversationExecutionEvidence{
		Backend: backend, Profile: profile, Outcome: OutcomeCreated,
		LaunchNonce: ticket.LaunchNonce, ConversationID: ticket.ConversationID,
	}
	record.Reason = ""
	record.PiSession = nil
}

func preparePreSpawnCapture(root *fsq.DeliveryRoot, lease *Lease, ticket ExecutionTicket, acquirer preSpawnIdentityAcquirer, hook prepareExecutionHook, recordIdentity func(ExecutionTicket) error, terminalStderr io.Writer, resolveAcquired func(ExecutionTicket) error) (ExecutionTicket, error) {
	if ticket.State != ExecutionPending && ticket.State != ExecutionIdentityRequested && ticket.State != ExecutionIdentityAcquired && ticket.State != ExecutionSpawnAttempted {
		return ticket, fmt.Errorf("pre-spawn execution state %q cannot prepare", ticket.State)
	}
	if ticket.State == ExecutionPending || ticket.State == ExecutionIdentityRequested {
		evidence, refID, found, err := findProviderCaptureEvidence(root, ticket.Provider, ticket.Handle, ticket.LaunchNonce, ticket.ProviderVersion)
		if err != nil {
			return ticket, err
		}
		if !found {
			if ticket.State == ExecutionIdentityRequested {
				return ticket, uncertainCodexAcquisition(ticket)
			}
			// A resume asks the daemon to create nothing, so its attempt has
			// no uncertain window and stays pending until the thread is verified.
			if ticket.Provider == CodexProvider && !CodexDaemonResume(ticket) {
				ticket, err = CompareAndSwapExecutionTicket(root, lease, ticket.Handle, ExecutionPending, ExecutionIdentityRequested, "identity_requested")
				if err != nil {
					return ticket, err
				}
			}
			if acquirer == nil {
				return ticket, fmt.Errorf("provider pre-spawn identity acquirer is unavailable")
			}
			evidence, err = acquirer.Acquire(ticket, terminalStderr)
			if err != nil {
				if ticket.State == ExecutionIdentityRequested && errors.Is(err, ErrIdentityNotRequested) {
					_, resetErr := CompareAndSwapExecutionTicket(root, lease, ticket.Handle, ExecutionIdentityRequested, ExecutionPending, "")
					return ticket, errors.Join(err, resetErr)
				}
				if ticket.State == ExecutionIdentityRequested {
					return ticket, errors.Join(err, uncertainCodexAcquisition(ticket))
				}
				return ticket, err
			}
			capture := capturePreSpawnIdentity(ticket.Provider, CaptureRequest{
				LaunchNonce: ticket.LaunchNonce, ExpectedProviderVersion: ticket.ProviderVersion,
				Final: true, Evidence: []CaptureEvidence{evidence},
			})
			if !capture.CanPersist() || capture.Identity.Provider != ticket.Provider {
				return ticket, fmt.Errorf("provider acquisition did not yield persistable launch evidence")
			}
			refs, persistErr := persistProviderCaptureEvidenceWithContext(root, lease, ticket.Handle, ticket.CallerContext, []CaptureEvidence{evidence})
			if persistErr != nil {
				return ticket, persistErr
			}
			refID = refs[0]
		}
		if err := callPrepareExecutionHook(hook, "evidence_persisted"); err != nil {
			return ticket, err
		}
		ticket, err = compareAndSwapExecutionIdentity(root, lease, ticket.Handle, evidence.conversationID, refID)
		if err != nil {
			return ticket, err
		}
		if err := callPrepareExecutionHook(hook, "identity_acquired"); err != nil {
			return ticket, err
		}
	}
	if ticket.State == ExecutionIdentityAcquired || ticket.State == ExecutionSpawnAttempted {
		if err := validatePreSpawnExecutionEvidence(root, ticket); err != nil {
			return ticket, err
		}
	}
	if ticket.Provider == CodexProvider {
		if recordIdentity == nil {
			return ticket, fmt.Errorf("codex daemon identity recorder is unavailable")
		}
		if err := recordIdentity(ticket); err != nil {
			return ticket, errors.Join(err, codexExecutionRecoveryRequired(ticket))
		}
	}
	if ticket.State == ExecutionIdentityAcquired {
		var err error
		ticket, err = CompareAndSwapExecutionTicket(root, lease, ticket.Handle, ExecutionIdentityAcquired, ExecutionSpawnAttempted, "spawn_attempted")
		if err != nil {
			return ticket, err
		}
		if err := callPrepareExecutionHook(hook, "spawn_attempted"); err != nil {
			return ticket, err
		}
	}
	if err := resolveAcquired(ticket); err != nil {
		return ticket, err
	}
	if ticket.State == ExecutionSpawnAttempted {
		if err := promotePreSpawnConversation(root, lease, ticket); err != nil {
			return ticket, err
		}
		var err error
		ticket, err = CompareAndSwapExecutionTicket(root, lease, ticket.Handle, ExecutionSpawnAttempted, ExecutionAcknowledged, "child_spawn_acknowledged")
		if err != nil {
			return ticket, err
		}
	}
	return ticket, nil
}

func promotePreSpawnConversation(root *fsq.DeliveryRoot, lease *Lease, ticket ExecutionTicket) error {
	record, err := LoadConversation(root, ticket.Handle)
	if err != nil {
		return err
	}
	if CodexDaemonResume(ticket) {
		// A resumed seat runs the captured thread under a new launch nonce;
		// the record keeps the evidence that binds the thread to the daemon.
		if record.State != CaptureReady || record.Identity != (ConversationIdentity{Provider: ticket.Provider, ID: ticket.ConversationID}) {
			return fmt.Errorf("ready conversation does not match the resumed daemon thread")
		}
		return nil
	}
	if record.State == CaptureReady {
		if record.Identity.Provider != ticket.Provider || record.Identity.ID != ticket.ConversationID ||
			record.LaunchNonce != ticket.LaunchNonce || !reflect.DeepEqual(record.EvidenceRefs, ticket.EvidenceRefs) ||
			record.ExecutionEvidence == nil || record.ExecutionEvidence.Backend != ticket.Backend ||
			record.ExecutionEvidence.Profile != ticket.Profile || record.ExecutionEvidence.LaunchNonce != ticket.LaunchNonce ||
			record.ExecutionEvidence.ConversationID != ticket.ConversationID {
			return fmt.Errorf("ready conversation does not match acquired provider identity")
		}
		return nil
	}
	if record.State != CapturePending || record.LaunchNonce != ticket.LaunchNonce {
		return fmt.Errorf("pending conversation does not match acquired provider generation")
	}
	record.State = CaptureReady
	record.Identity = ConversationIdentity{Provider: ticket.Provider, ID: ticket.ConversationID}
	record.EvidenceRefs = append([]string(nil), ticket.EvidenceRefs...)
	record.ExecutionEvidence = &ConversationExecutionEvidence{
		Backend: ticket.Backend, Profile: ticket.Profile, Outcome: OutcomeCreated,
		LaunchNonce: ticket.LaunchNonce, ConversationID: ticket.ConversationID,
	}
	record.Reason = ""
	return WriteConversation(root, lease, record)
}

func validatePreSpawnExecutionEvidence(root *fsq.DeliveryRoot, ticket ExecutionTicket) error {
	if ticket.Provider == CodexProvider {
		return validateCodexDaemonExecutionEvidence(root, ticket)
	}
	if len(ticket.EvidenceRefs) != 1 {
		return fmt.Errorf("pre-spawn execution ticket requires one evidence ref")
	}
	record, _, err := ReadEvidence(root, ticket.EvidenceRefs[0])
	if err != nil {
		return err
	}
	var payload struct{ Handle, Provider, LaunchNonce, ProviderVersion, ConversationID string }
	if ticket.Provider == AgyProvider {
		decoded, err := decodeAgyStreamInitPayload(record.Payload)
		if err != nil {
			return err
		}
		payload.Handle, payload.Provider, payload.LaunchNonce = decoded.Handle, decoded.Provider, decoded.LaunchNonce
		payload.ProviderVersion, payload.ConversationID = decoded.ProviderVersion, decoded.ConversationID
	} else {
		decoded, err := decodeCursorCreateChatPayload(record.Payload)
		if err != nil {
			return err
		}
		payload.Handle, payload.Provider, payload.LaunchNonce = decoded.Handle, decoded.Provider, decoded.LaunchNonce
		payload.ProviderVersion, payload.ConversationID = decoded.ProviderVersion, decoded.ConversationID
	}
	if record.Kind != EvidenceProviderCapture || record.Handle != ticket.Handle || payload.Handle != ticket.Handle ||
		payload.Provider != ticket.Provider || payload.LaunchNonce != ticket.LaunchNonce ||
		payload.ProviderVersion != ticket.ProviderVersion || payload.ConversationID != ticket.ConversationID ||
		!reflect.DeepEqual(record.CallerContext, ticket.CallerContext) {
		return fmt.Errorf("cursor execution evidence binding mismatch")
	}
	return nil
}

type CodexNotifyConflictError struct {
	Existing string
	Observed string
}

func (err *CodexNotifyConflictError) Error() string {
	return fmt.Sprintf("codex_notify_identity_conflict: existing %s, observed %s", err.Existing, err.Observed)
}

type CodexNotifyResult struct {
	ConversationID string
	EvidenceRef    string
	AlreadyReady   bool
	// NotTopLevel reports a notify for a thread that is not the session's
	// top-level interactive thread; it binds nothing.
	NotTopLevel bool
}

// RecordCodexNotify binds one provider-owned turn-complete notification to
// the exact managed launch, persists immutable evidence, and only then makes
// the provider identity resumable. codexHome is the provider's CODEX_HOME;
// only a thread whose rollout there proves it top-level can bind.
func RecordCodexNotify(root *fsq.DeliveryRoot, handle, amqExecutable, codexHome string, raw []byte) (CodexNotifyResult, error) {
	return recordCodexNotify(root, handle, amqExecutable, codexHome, raw, nil)
}

func recordCodexNotify(root *fsq.DeliveryRoot, handle, amqExecutable, codexHome string, raw []byte, hook prepareExecutionHook) (result CodexNotifyResult, returnErr error) {
	lease, ticket, err := acquireCaptureTicket(root, handle, CodexProvider)
	if err != nil {
		return result, err
	}
	defer func() { returnErr = errors.Join(returnErr, lease.Release()) }()
	nonce := ticket.LaunchNonce
	if !codexCaptureVersionSupported(ticket.ProviderVersion) {
		return result, fmt.Errorf("codex notify execution ticket binding mismatch")
	}
	_, amqIdentity, err := canonicalFile(amqExecutable)
	if err != nil || amqIdentity != ticket.AMQExecutableIdentity {
		return result, fmt.Errorf("codex notify AMQ executable identity mismatch")
	}
	evidence, err := ParseCodexNotifyEvidence(raw, nonce, handle, ticket.ProviderVersion, ticket.Cwd)
	if err != nil {
		return result, err
	}
	record, err := LoadConversation(root, handle)
	if err != nil {
		return result, err
	}
	// A resumed seat runs the captured thread under a new launch nonce.
	resumed := ticket.ConversationID != "" && ticket.ConversationID == record.Identity.ID
	if record.State == CaptureReady && record.Identity.Provider == CodexProvider && record.Identity.ID == evidence.conversationID &&
		(resumed || (record.LaunchNonce == nonce && record.ProviderVersion == ticket.ProviderVersion)) {
		if len(record.EvidenceRefs) != 1 {
			return result, fmt.Errorf("ready codex conversation does not have one evidence ref")
		}
		return CodexNotifyResult{ConversationID: record.Identity.ID, EvidenceRef: record.EvidenceRefs[0], AlreadyReady: true}, nil
	}
	topLevel, err := codexTopLevelThread(codexHome, evidence.conversationID, ticket.Cwd)
	if err != nil {
		return result, err
	}
	if !topLevel {
		return CodexNotifyResult{NotTopLevel: true}, nil
	}
	if record.State == CaptureReady {
		return result, &CodexNotifyConflictError{Existing: record.Identity.ID, Observed: evidence.conversationID}
	}
	if record.State != CapturePending || record.LaunchNonce != nonce || record.ProviderVersion != ticket.ProviderVersion {
		return result, fmt.Errorf("pending codex conversation does not match notify generation")
	}

	stored, refID, found, err := findProviderCaptureEvidence(root, CodexProvider, handle, nonce, ticket.ProviderVersion)
	if err != nil {
		return result, err
	}
	if found {
		_, ref, readErr := ReadEvidence(root, refID)
		if readErr != nil || !reflect.DeepEqual(ref.CallerContext, ticket.CallerContext) {
			return result, fmt.Errorf("codex notify evidence caller context mismatch")
		}
		if stored.conversationID != evidence.conversationID {
			return result, &CodexNotifyConflictError{Existing: stored.conversationID, Observed: evidence.conversationID}
		}
	} else {
		refs, persistErr := persistProviderCaptureEvidenceWithContext(root, lease, handle, ticket.CallerContext, []CaptureEvidence{evidence})
		if persistErr != nil {
			return result, persistErr
		}
		refID = refs[0]
	}
	if err := callPrepareExecutionHook(hook, "evidence_persisted"); err != nil {
		return result, err
	}
	record.State = CaptureReady
	record.Identity = ConversationIdentity{Provider: CodexProvider, ID: evidence.conversationID}
	record.EvidenceRefs = []string{refID}
	record.ExecutionEvidence = &ConversationExecutionEvidence{
		Backend: ticket.Backend, Profile: ticket.Profile, Outcome: OutcomeCreated,
		LaunchNonce: nonce, ConversationID: evidence.conversationID,
	}
	record.Reason = ""
	if err := WriteConversation(root, lease, record); err != nil {
		return result, err
	}
	if err := callPrepareExecutionHook(hook, "conversation_promoted"); err != nil {
		return result, err
	}
	return CodexNotifyResult{ConversationID: evidence.conversationID, EvidenceRef: refID}, nil
}

// acquireCaptureTicket binds a provider-owned capture receiver to its seat.
// The seat ticket's own nonce selects the launch lease; under the lease and
// handle lock the ticket must still be that generation, a post-spawn capture
// of provider whose spawn was attempted, and its recorded provider process
// must be this process or one of its ancestors. A provider that outlived a
// relaunch is not the new ticket's provider process, so it cannot bind. The
// caller releases the returned lease.
func acquireCaptureTicket(root *fsq.DeliveryRoot, handle, provider string) (*Lease, ExecutionTicket, error) {
	observed, err := LoadExecutionTicket(root, handle)
	if err != nil {
		return nil, observed, err
	}
	lease, err := acquireExecutionLease(root, observed.LaunchNonce)
	if err != nil {
		return nil, observed, err
	}
	ticket, err := bindCaptureTicket(root, lease, handle, provider, observed.LaunchNonce)
	if err != nil {
		return nil, ticket, errors.Join(err, lease.Release())
	}
	return lease, ticket, nil
}

func bindCaptureTicket(root *fsq.DeliveryRoot, lease *Lease, handle, provider, nonce string) (ExecutionTicket, error) {
	if err := lease.LockHandles(handle); err != nil {
		return ExecutionTicket{}, err
	}
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		return ticket, err
	}
	if ticket.LaunchNonce != nonce || ticket.Mode != AdapterModeCapture || ticket.Provider != provider || ticket.PreSpawnAcquire {
		return ticket, fmt.Errorf("%s capture execution ticket binding mismatch", provider)
	}
	if ticket.State != ExecutionSpawnAttempted && ticket.State != ExecutionAcknowledged {
		return ticket, fmt.Errorf("%s capture execution ticket state is %q", provider, ticket.State)
	}
	if ticket.ProviderProcess == nil || !RunsUnderProcess(*ticket.ProviderProcess) {
		return ticket, fmt.Errorf("%s capture receiver does not run under the seat's provider process", provider)
	}
	return ticket, nil
}

func callPrepareExecutionHook(hook prepareExecutionHook, stage string) error {
	if hook == nil {
		return nil
	}
	return hook(stage)
}

// ResolveExecutionArgv replaces declared dynamic slots after their values
// are available, including launch-local Startup files.
func ResolveExecutionArgv(ticket ExecutionTicket, env []string) ([]string, error) {
	if ticket.State == ExecutionIdentityRequested {
		return nil, fmt.Errorf("execution identity is not acquired")
	}
	if ticket.State != ExecutionPending && ticket.State != ExecutionIdentityAcquired && ticket.State != ExecutionSpawnAttempted && ticket.State != ExecutionAcknowledged {
		return nil, fmt.Errorf("execution is not acknowledged")
	}
	if ticket.PreSpawnAcquire && ticket.State == ExecutionPending {
		return nil, fmt.Errorf("execution is not acknowledged")
	}
	return resolveExecutionArgv(ticket, env, true)
}

func resolveExecutionArgv(ticket ExecutionTicket, env []string, includeStartup bool) ([]string, error) {
	if err := ticket.Validate(); err != nil {
		return nil, err
	}
	if ticket.PreSpawnAcquire && ticket.State != ExecutionPending && ticket.State != ExecutionIdentityAcquired && ticket.State != ExecutionSpawnAttempted && ticket.State != ExecutionAcknowledged {
		return nil, fmt.Errorf("pre-spawn execution identity is not acquired")
	}
	argv := append([]string(nil), ticket.TargetArgv...)
	dropStartupSignal := -1
	for _, dynamic := range ticket.DynamicArgv {
		switch dynamic.Kind {
		case DynamicArgLaunchNonce:
			argv[dynamic.Index] = ticket.LaunchNonce
		case DynamicArgConversationID:
			if ticket.State == ExecutionPending && ticket.TargetArgv[dynamic.Index] == preSpawnConversationPlaceholder {
				continue
			}
			if !validUUID(ticket.ConversationID) {
				return nil, fmt.Errorf("conversation identity is not acquired")
			}
			argv[dynamic.Index] = ticket.ConversationID
		case DynamicArgCodexIdentity:
			filled, err := fillCodexIdentitySlot(ticket.TargetArgv, dynamic.Index, env)
			if err != nil {
				return nil, err
			}
			argv[dynamic.Index] = filled
		case DynamicArgCodexMailboxesPath:
			filled, err := fillCodexMailboxesSlot(ticket.TargetArgv, dynamic.Index, ticket.SessionRoot)
			if err != nil {
				return nil, err
			}
			argv[dynamic.Index] = filled
		case DynamicArgClaudeStartupSettings, DynamicArgPiStartupExtension:
			if !includeStartup {
				if ticket.TargetArgv[dynamic.Index] != StartupSignalPlaceholder {
					argv[dynamic.Index] = ticket.TargetArgv[dynamic.Index]
				}
				continue
			}
			if ticket.TargetArgv[dynamic.Index] != StartupSignalPlaceholder {
				argv[dynamic.Index] = ticket.TargetArgv[dynamic.Index]
				continue
			}
			path, err := StartupSignalPath(ticket, dynamic.Kind)
			if err != nil {
				return nil, err
			}
			present, err := startupSignalFilePresent(path)
			if err != nil {
				return nil, err
			}
			if !present {
				// A rollback reader has no launch-local writer. Start the seat
				// without optional signal arguments and name the fallback.
				_, _ = fmt.Fprintf(os.Stderr, "amq launch: %s: %s file is missing; starting without it: %s\n", ticket.Handle, dynamic.Kind, path)
				dropStartupSignal = dynamic.Index
				continue
			}
			argv[dynamic.Index] = path
		default:
			return nil, fmt.Errorf("unsupported dynamic argv kind %q", dynamic.Kind)
		}
	}
	if dropStartupSignal >= 0 {
		// Resolve every original dynamic index before removing the pair. The
		// positional initial input moves with argv and needs no separate index.
		argv = append(argv[:dropStartupSignal-1], argv[dropStartupSignal+1:]...)
	}
	if ticket.Provider == CodexProvider && ticket.PreSpawnAcquire {
		argv = CodexDaemonTerminalArgv(ticket, argv)
	}
	return argv, nil
}

func acquireExecutionLease(root *fsq.DeliveryRoot, nonce string) (*Lease, error) {
	var holder HolderIdentity
	var deadline time.Time
	for {
		lease, err := AcquireLease(root, nonce)
		if err == nil {
			return lease, nil
		}
		var held *LeaseHeldError
		if !errors.As(err, &held) || held.Nonce != nonce {
			return nil, err
		}
		if deadline.IsZero() || held.Holder != holder {
			holder, deadline = held.Holder, time.Now().Add(executionLeaseHolderBudget)
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, fmt.Errorf("wait for own launch lease: %w", err)
		}
		delay := executionLeaseRetryInterval
		if remaining < delay {
			delay = remaining
		}
		time.Sleep(delay)
	}
}

// AwaitParentLaunch waits for the launch that started this process to release
// its lease. A seat operation opens the pane first and writes its ticket after,
// under that lease, so the ticket is final only once this returns.
func AwaitParentLaunch(root *fsq.DeliveryRoot, nonce string) error {
	lease, err := acquireExecutionLease(root, nonce)
	if err != nil {
		return err
	}
	return lease.Release()
}

// RevertExecution records a provider exec failure. It demotes only a ready
// generation created by this exact ticket; an older resumed identity is
// retained.
func RevertExecution(root *fsq.DeliveryRoot, handle, nonce string) (returnErr error) {
	lease, err := acquireExecutionLease(root, nonce)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, lease.Release()) }()
	if err := lease.LockHandles(handle); err != nil {
		return err
	}
	return revertExecutionWithProof(root, lease, handle, nonce, true)
}

// revertExecutionWithProof reverts while the caller owns the launch lease and handle
// lock. It never reacquires either lock.
func revertExecutionWithProof(root *fsq.DeliveryRoot, lease *Lease, handle, nonce string, preserveLauncherProof bool) error {
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil || ticket.LaunchNonce != nonce {
		if err != nil {
			return err
		}
		return fmt.Errorf("execution ticket nonce mismatch")
	}
	if ticket.Mode == AdapterModeMint || (ticket.Mode == AdapterModeCapture && ticket.Provider == AgyProvider && !ticket.PreSpawnAcquire && (ticket.State == ExecutionAcknowledged || ticket.State == ExecutionSpawnAttempted && ticket.Reason == "spawn_failed")) {
		record, loadErr := LoadConversation(root, handle)
		if loadErr != nil {
			return loadErr
		}
		if record.LaunchNonce == nonce && (record.PiSession != nil || (record.State == CaptureReady && record.ExecutionEvidence != nil && record.ExecutionEvidence.LaunchNonce == nonce)) {
			record.PiSession = nil
			record.State, record.Identity, record.ExecutionEvidence, record.EvidenceRefs = CapturePending, ConversationIdentity{}, nil, nil
			record.Reason = CaptureReason("spawn_failed")
			if err := WriteConversation(root, lease, record); err != nil {
				return err
			}
		}
		process, identity := ticket.ExecutionProcess, ticket.LauncherExecutableIdentity
		if !preserveLauncherProof {
			process, identity = nil, ""
		}
		if ticket.State == ExecutionSpawnAttempted {
			if ticket.Reason == "spawn_failed" {
				// Second argv/exec failure on the same generation: already recorded.
				return nil
			}
			return fmt.Errorf("execution ticket state is %q with reason %q, cannot record spawn failure", ticket.State, ticket.Reason)
		}
		if ticket.State != ExecutionAcknowledged && ticket.State != ExecutionPending {
			return fmt.Errorf("execution ticket state is %q, cannot record spawn failure", ticket.State)
		}
		_, err = compareAndSwapExecutionTicket(root, lease, handle, ticket.State, ExecutionSpawnAttempted, "spawn_failed", func(ticket *ExecutionTicket) {
			ticket.ExecutionProcess, ticket.LauncherExecutableIdentity = process, identity
		})
		return err
	}
	if ticket.Mode == AdapterModeUnsupported {
		if ticket.State == ExecutionSpawnAttempted {
			if ticket.Reason == "spawn_failed" {
				return nil
			}
			return fmt.Errorf("execution ticket state is %q with reason %q, cannot record spawn failure", ticket.State, ticket.Reason)
		}
		if ticket.State != ExecutionAcknowledged {
			return fmt.Errorf("execution ticket state is %q, cannot record spawn failure", ticket.State)
		}
		_, err = compareAndSwapExecutionTicket(root, lease, handle, ticket.State, ExecutionSpawnAttempted, "spawn_failed", nil)
		return err
	}
	if ticket.Mode == AdapterModeCapture {
		if ticket.PreSpawnAcquire {
			if ticket.State == ExecutionIdentityAcquired {
				return nil
			}
			_, err = CompareAndSwapExecutionTicket(root, lease, handle, ticket.State, ExecutionIdentityAcquired, "spawn_failed")
			return err
		}
		if ticket.State == ExecutionPending && ticket.Reason == "spawn_failed" {
			return nil
		}
		_, err = compareAndSwapExecutionTicket(root, lease, handle, ExecutionSpawnAttempted, ExecutionPending, "spawn_failed", func(ticket *ExecutionTicket) {
			ticket.ProviderProcess = nil
		})
		return err
	}
	return fmt.Errorf("execution mode %q cannot be reverted", ticket.Mode)
}

func ValidateExecutionEnvelope(root *fsq.DeliveryRoot, ticket ExecutionTicket, envelope ExecutionEnvelope) error {
	if root == nil {
		return fmt.Errorf("missing pinned session root")
	}
	if err := root.VerifyBase(); err != nil {
		return err
	}
	session, sessionID, err := canonicalDirectory(root.Base())
	if err != nil || session != ticket.SessionRoot || sessionID != ticket.SessionIdentity {
		return fmt.Errorf("session root identity changed")
	}
	project, projectID, err := canonicalDirectory(ticket.ProjectRoot)
	if err != nil || project != ticket.ProjectRoot || projectID != ticket.ProjectIdentity {
		return fmt.Errorf("project identity changed")
	}
	cwd, cwdID, err := canonicalDirectory(envelope.Cwd)
	if err != nil || cwd != ticket.Cwd || cwdID != ticket.CwdIdentity {
		return fmt.Errorf("working directory identity changed")
	}
	provider, providerID, err := canonicalFile(ticket.ProviderExecutable)
	if containmentErr := rejectProjectContained(project, ticket.ProviderExecutable, provider, ProviderProjectContainedCode); containmentErr != nil {
		return containmentErr
	}
	if err != nil || provider != ticket.ProviderExecutable || providerID != ticket.ProviderExecutableIdentity || pathWithin(provider, project) {
		return fmt.Errorf("provider executable identity changed")
	}
	if ticket.Wrapper != nil {
		providerIndex := len(ticket.Wrapper.Args) + 1
		if providerIndex >= len(ticket.TargetArgv) {
			return fmt.Errorf("provider target is missing")
		}
		targetProvider, targetProviderID, targetProviderErr := canonicalFile(ticket.TargetArgv[providerIndex])
		if targetProviderErr != nil || targetProvider != ticket.ProviderExecutable || targetProviderID != ticket.ProviderExecutableIdentity {
			return fmt.Errorf("provider target identity changed")
		}
		identity, identityErr := probeExecutableIdentityJSON(ticket.Wrapper.Executable)
		if identityErr != nil || identity != ticket.WrapperExecutableIdentity {
			if identityErr == nil {
				identityErr = fmt.Errorf("identity tuple differs from the execution ticket")
			}
			return fmt.Errorf("wrapper executable identity changed: %w", identityErr)
		}
		if err := validateWrapperFileForProject(ticket.Wrapper, ticket.ProjectRoot); err != nil {
			return fmt.Errorf("wrapper executable changed: %w", err)
		}
		if envelope.ProviderExecutable != ticket.Wrapper.Executable {
			return fmt.Errorf("execution target changed")
		}
	} else {
		target, targetID, targetErr := canonicalFile(envelope.ProviderExecutable)
		if targetErr != nil || target != ticket.ProviderExecutable || targetID != ticket.ProviderExecutableIdentity {
			return fmt.Errorf("provider executable identity changed")
		}
	}
	amq, amqID, err := canonicalFile(envelope.AMQExecutable)
	if err != nil {
		return fmt.Errorf("amq executable identity changed")
	}
	if containmentErr := rejectProjectContained(project, envelope.AMQExecutable, amq, AMQProjectContainedCode); containmentErr != nil {
		return containmentErr
	}
	if amq != ticket.AMQExecutable || amqID != ticket.AMQExecutableIdentity {
		return fmt.Errorf("amq executable identity changed")
	}
	if !reflect.DeepEqual(envelope.TargetArgv, ticket.TargetArgv) {
		return fmt.Errorf("provider argv changed")
	}
	if err := validateExecutionOptions(ticket, envelope.Execution); err != nil {
		return err
	}
	actualEnv := make(map[string]string, len(envelope.Environment))
	for _, item := range envelope.Environment {
		if key, value, ok := strings.Cut(item, "="); ok {
			actualEnv[key] = value
		}
	}
	for key, value := range ticket.TargetEnv {
		if actualEnv[key] != value {
			return fmt.Errorf("provider environment %q changed", key)
		}
	}
	if ticket.Provider == CodexProvider && ticket.PreSpawnAcquire {
		if err := ticket.Validate(); err != nil {
			return err
		}
		if CodexDaemonSocket(ticket) == "" {
			return fmt.Errorf("codex daemon execution was planned without an explicit daemon endpoint; launch again")
		}
		return ValidateProviderExecutable(ticket)
	}
	return nil
}

// ValidateProviderExecutable proves argv zero still names the ticket's exact
// provider binary. Symlinks are valid only while both the canonical path and
// physical identity match; a replaced or removed target fails before dispatch.
func ValidateProviderExecutable(ticket ExecutionTicket) error {
	if len(ticket.TargetArgv) == 0 {
		return fmt.Errorf("provider executable is missing")
	}
	executable, identity, err := canonicalFile(ticket.TargetArgv[0])
	if err != nil || executable != ticket.ProviderExecutable || identity != ticket.ProviderExecutableIdentity {
		return fmt.Errorf("provider executable identity changed")
	}
	return nil
}

// ValidateExecutionOptions performs the read-only ticket check required
// before coop exec can use wake or injector settings. PrepareExecution repeats
// the same check at the final provider boundary before changing ticket state.
func ValidateExecutionOptions(root *fsq.DeliveryRoot, handle, nonce string, options *PrepareExecutionOptions) error {
	if root == nil {
		return fmt.Errorf("missing pinned session root")
	}
	if err := root.VerifyBase(); err != nil {
		return err
	}
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		return err
	}
	if ticket.LaunchNonce != nonce {
		return fmt.Errorf("execution ticket nonce changed")
	}
	session, sessionID, err := canonicalDirectory(root.Base())
	if err != nil || session != ticket.SessionRoot || sessionID != ticket.SessionIdentity {
		return fmt.Errorf("session root identity changed")
	}
	return validateExecutionOptions(ticket, options)
}

func validateExecutionOptions(ticket ExecutionTicket, options *PrepareExecutionOptions) error {
	if !reflect.DeepEqual(CanonicalExecutionOptions(options), CanonicalExecutionOptions(ticket.Execution)) {
		return fmt.Errorf("execution options changed")
	}
	if ticket.Execution != nil && ticket.Execution.InjectorVia != "" {
		injector, injectorID, err := canonicalFile(ticket.Execution.InjectorVia)
		if err != nil || injector != ticket.InjectorExecutable || injectorID != ticket.InjectorExecutableIdentity {
			return fmt.Errorf("injector executable identity changed")
		}
	}
	return nil
}

// CanonicalExecutionOptions returns the normalized policy value used for
// ticket equality. A missing policy and an explicit all-default policy are
// equivalent; collection presence is not semantic.
func CanonicalExecutionOptions(options *PrepareExecutionOptions) PrepareExecutionOptions {
	var canonical PrepareExecutionOptions
	if options != nil {
		canonical = *clonePrepareExecutionOptions(options)
	}
	if canonical.WakeMode == "" {
		canonical.WakeMode = "enabled"
	}
	if canonical.InjectorMode == "" {
		canonical.InjectorMode = "none"
	}
	if len(canonical.InjectorArgs) == 0 {
		canonical.InjectorArgs = nil
	}
	if len(canonical.SymphonyEvents) == 0 {
		canonical.SymphonyEvents = nil
	}
	return canonical
}

func canonicalDirectory(path string) (string, string, error) { return canonicalPath(path, true) }
func canonicalFile(path string) (string, string, error)      { return canonicalPath(path, false) }
func canonicalPath(path string, directory bool) (string, string, error) {
	if strings.TrimSpace(path) == "" {
		return "", "", fmt.Errorf("path is required")
	}
	if !directory && !filepath.IsAbs(path) {
		resolved, err := exec.LookPath(path)
		if err != nil {
			return "", "", err
		}
		path = resolved
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", "", err
	}
	if directory != info.IsDir() {
		return "", "", fmt.Errorf("path has wrong type")
	}
	identity, err := executionPhysicalIdentity(resolved, info)
	if err != nil {
		return "", "", err
	}
	return filepath.Clean(resolved), identity, nil
}

func executionPhysicalIdentity(path string, info os.FileInfo) (string, error) {
	if info == nil || info.Sys() == nil {
		return "", fmt.Errorf("physical identity unavailable for %s", path)
	}
	if info.IsDir() {
		return fsq.StableTreeIdentityInfo(info)
	}
	return fsq.StableFileIdentity(path)
}

func executionEnvDigest(env map[string]string) (string, error) {
	data, err := json.Marshal(cloneExecutionEnv(env))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
func cloneExecutionEnv(env map[string]string) map[string]string {
	if env == nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		out[k] = v
	}
	return out
}
func decodeExecutionJSON(data []byte, target any) error {
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("trailing JSON value")
		}
		return err
	}
	return nil
}
func canonicalOrRaw(path string) string {
	value, err := filepath.EvalSymlinks(path)
	if err != nil {
		value = path
	}
	abs, err := filepath.Abs(value)
	if err == nil {
		value = abs
	}
	return filepath.Clean(value)
}

// seatProcesses lists every process that the ticket recorded for its seat. The
// wrapper execs its target, so ExecutionProcess keeps naming the seat's own
// process after the provider starts. SeatExecHolder is the anchored stop
// identity; fresh Claude close can instead bind ExecutionProcess to the exact
// wake owner for read-only preflight. The other records only prove a seat runs.
func (t ExecutionTicket) seatProcesses() []HolderIdentity {
	var processes []HolderIdentity
	for _, holder := range []*HolderIdentity{t.SeatExecHolder(), t.ProviderProcess, t.ExecutionProcess} {
		if holder != nil {
			processes = append(processes, *holder)
		}
	}
	return processes
}

// SeatProcessState reports whether the processes that the ticket recorded for
// its seat still run: LeaseMissing when it recorded none, LeaseStale only when
// every one is proven gone.
func (t ExecutionTicket) SeatProcessState() (LeaseState, string) {
	result, why := LeaseMissing, "the launch recorded no process for this seat"
	for _, holder := range t.seatProcesses() {
		state, reason := InspectHolder(holder)
		reason = fmt.Sprintf("pid %d: %s", holder.PID, reason)
		if state != LeaseStale && state != LeaseValid {
			return LeaseUnverified, reason
		}
		if state == LeaseValid || result == LeaseMissing {
			result, why = state, reason
		}
	}
	return result, why
}

// SeatLayout returns the launch nonce of the layout that the seat runs in, to
// compare with BindingRecord.LaunchNonce, and the terminal resource the seat
// recorded, or "" when it recorded none. Launch recovery and seat replace give
// the ticket its own nonce, so the ticket nonce counts only when the seat
// recorded no layout.
func (t ExecutionTicket) SeatLayout() (layout, resource string) {
	layout = t.LaunchNonce
	if t.TmuxPane != nil {
		layout, resource = t.TmuxPane.LayoutNonce, tmuxPaneResource(t.TmuxPane.Pane)
	} else if t.SeatLayoutNonce != "" {
		layout, resource = t.SeatLayoutNonce, t.SeatResource
	}
	if t.GhosttySeat != nil {
		layout = t.GhosttySeat.Layout
		if t.GhosttySeat.Terminal != "" {
			resource = ghosttyTerminalPrefix + t.GhosttySeat.Terminal
		}
	}
	if t.RexSeat != nil {
		layout = t.RexSeat.Layout
		if t.RexSeat.Block != "" {
			resource = rexBlockPrefix + t.RexSeat.Block
		}
	}
	if t.CmuxSeat != nil {
		layout = t.CmuxSeat.Layout
		if t.CmuxSeat.Surface != "" {
			resource = cmuxSurfacePrefix + t.CmuxSeat.Surface
		}
	}
	return layout, resource
}

// SeatExecHolder is the process that execs the provider in this managed terminal.
func (t ExecutionTicket) SeatExecHolder() *HolderIdentity {
	if seat := t.seatExecution(); seat != nil {
		return seat.execHolder()
	}
	if t.TmuxPane != nil {
		return &t.TmuxPane.Exec
	}
	return nil
}
