package launch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapmoved"
)

const LauncherAuto = "auto"

type ConversationDisposition string

const (
	DispositionUnchanged       ConversationDisposition = "unchanged"
	DispositionNotAttempted    ConversationDisposition = "not_attempted"
	DispositionResumed         ConversationDisposition = "resumed"
	DispositionFresh           ConversationDisposition = "fresh"
	DispositionFreshAfterStale ConversationDisposition = "fresh_after_stale"
	DispositionDisabled        ConversationDisposition = "disabled"
	DispositionUnsupported     ConversationDisposition = "unsupported"
	DispositionDegraded        ConversationDisposition = "degraded"
	DispositionActionRequired  ConversationDisposition = "action_required"
)

const (
	ReasonNoSavedConversation    = "no_saved_conversation"
	ReasonNoAgentLaunched        = "no_agent_launched"
	ReasonPriorLaunchNotExecuted = "prior_launch_not_executed"
	ReasonStaleConversation      = "stale_conversation"
	ReasonResumeInputInvalid     = "invalid_resume_input"
)

type RebindDisposition string

const (
	RebindClose RebindDisposition = "close"
	RebindLeave RebindDisposition = "leave"
)

type ConfirmTrustFunc func(Plan, string) (bool, error)
type ConfirmRebindFunc func(BindingRecord, bool, string) (RebindDisposition, bool, error)

type ReconcileRequest struct {
	Context     context.Context
	ProjectRoot string
	Session     string
	AMQPath     string
	// Interactive reports that this invocation owns a terminal for a person.
	// Only the terminal CLI sets it; API and JSON callers leave it false so a
	// backend does not inherit this process's stdio for an interactive attach.
	Interactive bool
	ITermTab    bool // the caller's explicit opt-in for FocusRequest.ITermTab
	Root        *fsq.DeliveryRoot
	// RootOverride preserves an explicit CLI --root for the owner-facing remedy.
	RootOverride string
	Admission    *zapgate.Handle
	// AdmissionSource returns the replacement after a confirmation callback
	// releases and reacquires admission while this request is held by value.
	AdmissionSource              func() *zapgate.Handle
	Config                       ProjectConfig
	DeclarationDigest            string
	Launcher                     string
	Preferences                  []string
	Backends                     map[string]Backend
	Adapters                     map[string]HarnessAdapter
	NativeConversationInspectors map[string]NativeConversationInspector
	TrustStore                   *TrustStore
	TrustAuthorityDigest         string
	CheckSeatRuntime             func(ticket ExecutionTicket, state SeatRuntimeState) (string, error)
	// CheckReplacementExecutable runs in the tmux recoverSeat directly before
	// the attempt tickets are written; embedded Codex recovery is tmux-only, so
	// only tmux calls it. It decides, from the
	// provider, handle and planned argv, whether the program about to be
	// dispatched can be proven to be the resumed provider. A nil hook allows
	// the dispatch. An error becomes ErrResumeProofUnavailable, so no ticket,
	// attempt or respawn happens. The launch layer never inspects the provider
	// name; the hook owns any provider-specific rule.
	CheckReplacementExecutable func(provider, handle string, plannedArgv []string) error
	ConfirmTrust               ConfirmTrustFunc
	ConfirmRebind              ConfirmRebindFunc
	Fresh                      bool
	// FreshReplaceHandle scopes declaration conflicts, not backend mutations,
	// to this seat while building a fresh replacement plan for the whole project.
	FreshReplaceHandle string
	// RetainedConversationCarrier computes fresh trust carriers before the
	// keep-conversation replacement's exact target-only resume plan.
	RetainedConversationCarrier bool
	AllowFreshFallback          bool
	RebootGeneration            string // Revalidate this absent layout under the session lease before creating.
	AllowSameBootResume         bool   // Explicitly admit an open binding's absent current-boot layout.
	// RecoveryGeneration limits reconciliation to the previous-boot Ghostty seats
	// admitted by InspectReboot. It is revalidated under each seat lease.
	RecoveryGeneration string
	ResumeOnly         bool
	// ApprovePi is an operator-only request for pi's per-process --approve flag.
	ApprovePi bool
	// DryRun performs planning and read-only validation without leases,
	// trust writes, journals, tickets, or backend creation.
	DryRun       bool
	Rebind       bool
	HostIdentity string
	CrashHook    func(string) error
	// TrustDeclaration covers the generated fresh and resume carriers of a project launch.
	TrustDeclaration bool
	// HeldLease lets Apply retain session authority across its lease-held
	// re-Prepare, roster provisioning, and the existing reconciliation crash
	// contract. Reconcile validates but never releases a caller-owned lease.
	HeldLease *Lease
	// Preflight runs after session lease acquisition and before handle locks,
	// binding mutation, or backend creation. The caller owns its policy.
	Preflight func() error
	// AfterAdmission runs under the same lease after live admission and before
	// journal or terminal mutation. It is for caller-owned declaration writes.
	AfterAdmission func(*Lease) error
	// AllowExternalCwd is set only by the public intent seam, whose cwd identity
	// was already bound by lease-held Prepare.
	AllowExternalCwd bool
	// ExecutionOptions carries normalized wrapper policy into the plan, journal,
	// and ticket. The exact-root/options boundary owns later consumption.
	ExecutionOptions map[string]PrepareExecutionOptions
	// seatStatusProviderVersions pins the hook template chosen during Prepare.
	// An empty version selects the base events without executing the provider.
	seatStatusProviderVersions map[string]string
	// AuthorizedIdentities carries the physical provider, wrapper, and cwd
	// identities captured by Apply's authorization Prepare. Reconcile checks
	// these before any adapter capability probe or ticket creation.
	AuthorizedIdentities map[string]AuthorizedParticipantIdentity
	// AuthorizedAMQ is the AMQ executable identity Apply authorized. When set,
	// Reconcile refuses before companion preparation, ticket creation, or
	// backend Create unless AMQPath still resolves to it, and every ticket
	// binds exactly that path and identity.
	AuthorizedAMQ *PreparedExecutable
	// ValidatePlan binds this invocation's authorized shape independently of
	// any previously saved trust for another plan.
	ValidatePlan func(Plan) error
	// Placement is the caller-requested tuple. Nil preserves v0.61 Create.
	Placement *Placement
	// consultantHighWater is derived from binding+journal+config for this apply.
	consultantHighWater int
	// nativeAdoptionBase is opened only while the base-root adoption lock is held.
	nativeAdoptionBase *fsq.DeliveryRoot
	// OnLive is the per-handle live-seat policy. Missing keys are refuse.
	OnLive map[string]string
	// joinLayout is the launch nonce of the running layout that new seats join.
	joinLayout    string
	CallerContext map[string]string
	// GateWarningOutput receives launch warnings for ungated seats when the
	// session policy does not require the gate. Nil discards the warnings.
	GateWarningOutput io.Writer
}

type AuthorizedParticipantIdentity struct {
	Executable   *ConsultedExecutable
	Wrapper      *ConsultedExecutable
	CwdIdentity  string
	WorktreePath string
}

type AgentReconcileResult struct {
	DebugDetail             string                  `json:"debug_detail,omitempty"`
	RecoveredPane           string                  `json:"recovered_pane,omitempty"`
	ResumedID               string                  `json:"resumed_id,omitempty"`
	Handle                  string                  `json:"handle"`
	Code                    int                     `json:"code"`
	ConversationDisposition ConversationDisposition `json:"conversation_disposition"`
	Reason                  string                  `json:"reason"`
	TerminalOnlyReason      string                  `json:"terminal_only_reason,omitempty"`
	PiBridgeNotice          string                  `json:"pi_bridge_notice,omitempty"`
	ApprovalReviewer        string                  `json:"approval_reviewer,omitempty"`
	Warning                 string                  `json:"warning,omitempty"`
	// Terminal is set only on a returned result, never on a journaled row.
	Terminal *AgentTerminal `json:"terminal,omitempty"`
}

const launchTrustRemedy = "the launch plan requires the owner's trust confirmation: run amq launch from an owner terminal outside an agent session and confirm it, or pass a trust_exact_subject decision with --apply from that terminal"

func namedSessionTrustRemedy(request ReconcileRequest, result ReconcileResult) string {
	if request.Session == "" || !request.ResumeOnly {
		return launchTrustRemedy
	}
	for _, agent := range result.Agents {
		switch agent.Reason {
		case "", "untrusted_config_digest", "trust_confirmation_unavailable", ReasonNoSavedConversation, ReasonStaleConversation:
		default:
			remedy := "seat " + agent.Handle + " has " + agent.Reason
			if agent.Reason == "pi_approval_requires_operator" {
				detail := strings.NewReplacer(";", ",", "\r", " ", "\n", " ").Replace(strings.TrimSpace(agent.DebugDetail))
				if detail != "" {
					remedy += ": " + detail
				}
			}
			return remedy + ". Fix that seat before confirming a launch plan"
		}
	}
	command := relaunchCommand(request.ProjectRoot, request.Session, "")
	if request.RootOverride != "" {
		command = "cd " + shellQuote(request.ProjectRoot) + " && amq launch --root " + shellQuote(request.RootOverride)
	}
	remedy := "from an owner terminal, run: " + command
	if !slices.ContainsFunc(result.Agents, func(agent AgentReconcileResult) bool {
		return agent.Reason == ReasonNoSavedConversation || agent.Reason == ReasonStaleConversation
	}) {
		remedy += " --resume-only"
	}
	if slices.ContainsFunc(result.Agents, func(agent AgentReconcileResult) bool {
		return agent.Reason == ReasonStaleConversation
	}) {
		remedy += " --allow-fresh-fallback"
	}
	if request.ApprovePi {
		remedy += " --approve-pi"
	}
	if request.Launcher != "" && request.Launcher != LauncherAuto {
		remedy += " --launcher " + shellQuote(request.Launcher)
	}
	return remedy
}

func setResumeTrustDiagnostic(request ReconcileRequest, result *ReconcileResult) {
	result.Remedy = namedSessionTrustRemedy(request, *result)
	result.TrustAreas = changedDeclarationAreas(request)
	if len(result.TrustAreas) != 0 {
		result.Detail = "declaration differs from approved plan: " + strings.Join(result.TrustAreas, ", ")
	}
}

const seatReplaceTrustRemedy = "the launch plan requires the owner's trust confirmation: run amq launch seat replace from an owner terminal outside an agent session and confirm it"

type ReconcileResult struct {
	External      []string `json:"external,omitempty"`
	Session       string   `json:"session"`
	Backend       string   `json:"backend"`
	Outcome       Outcome  `json:"outcome"`
	AggregateCode int      `json:"aggregate_code"`
	Reason        string   `json:"reason"`
	TrustAreas    []string `json:"trust_areas,omitempty"`
	// Evidence is what the inspection of the bound layout observed on an
	// action-required outcome, including refused launcher probes. Reason stays
	// the stable machine code.
	Evidence          string                 `json:"evidence,omitempty"`
	Agents            []AgentReconcileResult `json:"agents"`
	Commands          []EmittedCommand       `json:"commands"`
	Plan              *Plan                  `json:"plan"`
	Authority         []string               `json:"authority,omitempty"`
	Placement         PlacementPreview       `json:"placement"`
	SemanticDigest    string                 `json:"semantic_digest"`
	DeclarationDigest string                 `json:"declaration_digest,omitempty"`
	Recovery          *RecoveryReport        `json:"recovery"`
	Close             *CloseResult           `json:"close,omitempty"`
	// ExecutionReport is in-memory reporting context for the newly opened
	// seats. It is deliberately not part of the JSON launch result.
	ExecutionReport *ExecutionReport `json:"-"`
	// Restart is set when the backend proved that the program of a seat ended.
	Restart *SeatRestart `json:"-"`
	// Joined is set when the launch added seats to a layout that was already
	// open, also on the retry of such a join after a crash.
	Joined bool `json:"-"`
	// NewWindow records the surface Ghostty actually created for human output.
	NewWindow bool `json:"-"`
	// Remedy carries an operator command on an action-required outcome.
	// Reason stays the stable machine code.
	Remedy string `json:"remedy,omitempty"`
	// Detail says, for the human error text, why Reason applies.
	Detail string `json:"-"`
	// Seats says, for a launch that keeps live seats, what happens to each one.
	Seats []SeatDisposition `json:"seats,omitempty"`
}

type RecoveryReport struct {
	Status    ReclaimStatus      `json:"status"`
	Evidence  string             `json:"evidence"`
	Resources []ResourceIdentity `json:"resources"`
}

type plannedAgent struct {
	plan            AgentPlan
	launch          *agentidentity.LaunchFacts
	record          ConversationRecord
	write           bool
	adopted         bool
	index           int
	adapter         HarnessAdapter
	providerVersion string
}

type joinProgressCrashError struct{ err error }

func (e *joinProgressCrashError) Error() string { return e.err.Error() }
func (e *joinProgressCrashError) Unwrap() error { return e.err }

func (r ReconcileRequest) admission() *zapgate.Handle {
	if r.AdmissionSource != nil {
		return r.AdmissionSource()
	}
	return r.Admission
}

func Reconcile(request ReconcileRequest) (ReconcileResult, error) {
	return reconcile(request, false)
}

// PreviewReboot checks the same resume plan and existing trust as an apply.
// It returns before writing state, acquiring leases, or creating a layout.
func PreviewReboot(request ReconcileRequest) (ReconcileResult, error) {
	if request.RebootGeneration == "" || !request.ResumeOnly {
		return ReconcileResult{}, errors.New("reboot preview requires a bound generation and a resume-only request")
	}
	request.ConfirmTrust = nil
	return reconcile(request, true)
}

func reconcile(request ReconcileRequest, preview bool) (result ReconcileResult, returnErr error) {
	var planned []plannedAgent
	outcomeReported := false
	// Once a step reports what happened to the seats, retain its outcome. Until
	// then the rows hold only a plan, so a nonzero result marks them not_attempted.
	defer func() {
		if returnErr == nil && !outcomeReported && result.AggregateCode != 0 {
			markUnattemptedPlannedAgents(&result, planned)
		}
	}()
	result = ReconcileResult{Session: request.Session, External: request.Config.External, Agents: []AgentReconcileResult{}, Commands: []EmittedCommand{}, ExecutionReport: &ExecutionReport{}}
	defer func() {
		if result.Outcome != OutcomeCreated {
			result.ExecutionReport = nil
		}
	}()
	if request.Context == nil {
		request.Context = context.Background()
	}
	if request.Root == nil {
		return result, fmt.Errorf("missing pinned session root")
	}
	if strings.TrimSpace(request.ProjectRoot) == "" || strings.TrimSpace(request.Session) == "" {
		return result, fmt.Errorf("project root and session are required")
	}
	var err error
	request.Config, err = request.Config.withConsultantAgents()
	if err != nil {
		return result, err
	}
	if err := request.Config.Validate(); err != nil {
		return result, err
	}
	if err := admitLaunchGates(request.Root, configuredGateSeats(request.Config, request.Adapters), request.GateWarningOutput); err != nil {
		var admissionErr *gateAdmissionError
		if !errors.As(err, &admissionErr) {
			return result, err
		}
		result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, gateAdapterUnavailableReason
		result.Detail = admissionErr.Error()
		result.Remedy = gateAdmissionRemedy
		for _, seat := range admissionErr.seats {
			result.Agents = append(result.Agents, AgentReconcileResult{
				Handle: seat.Handle, Code: 6, ConversationDisposition: DispositionActionRequired, Reason: result.Reason,
			})
		}
		return result, nil
	}
	if request.Config.HasConsultants() {
		placement := clonePlacement(request.Placement)
		if placement == nil {
			placement = &Placement{}
		}
		placement.Layout = PlacementLayoutMain
		placement.ConsultantNs = request.Config.ConsultantNs()
		request.Placement = placement
	}
	for _, agent := range request.Config.Agents {
		if agent.AdoptConversation == "" {
			continue
		}
		adapter := request.Adapters[agent.Adapter]
		if adapter != nil && adapter.Name() != ClaudeProvider && adapter.Name() != PiProvider && adapter.Name() != AgyProvider {
			result.Agents = append(result.Agents, AgentReconcileResult{
				Handle: agent.Handle, Code: 6, ConversationDisposition: DispositionActionRequired, Reason: NativeAdoptionUnsupported,
			})
			result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, NativeAdoptionUnsupported
			return result, nil
		}
	}
	request.ExecutionOptions = withAdapterExecution(request.Config, request.Adapters, request.ExecutionOptions)
	amqExecutable, err := resolveLaunchAMQExecutable(request.AMQPath, request.ProjectRoot)
	if err != nil {
		return result, err
	}
	request.AMQPath = amqExecutable
	if request.TrustDeclaration && request.AuthorizedAMQ == nil {
		path, identity, err := canonicalFile(amqExecutable)
		if err != nil {
			return result, err
		}
		request.AuthorizedAMQ = &PreparedExecutable{Path: path, Identity: identity}
	}
	if !authorizedAMQUnchanged(request.AuthorizedAMQ, amqExecutable) {
		result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "authorized_identity_changed"
		return result, nil
	}
	foreignJournal := false
	var foreignJournalBytes []byte
	journal, journalBytes, hasJournal, err := loadOptionalJournalWithBytes(request.Root)
	if err != nil {
		result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "launch_journal_unreadable"
		return result, nil
	}
	if (request.RebootGeneration != "" || request.RecoveryGeneration != "") && hasJournal {
		result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "launch_journal_present"
		return result, nil
	}
	var nonce string
	var originalSeatRuntime func(ExecutionTicket, SeatRuntimeState) (string, error)
	boundLauncher := ""
	if boundary, present, bindingErr := loadOptionalBinding(request.Root); !hasJournal && bindingErr == nil && present {
		boundLauncher = boundary.Backend
		candidates := ghosttyPresentSeatCandidates(request, boundary, nil)
		if len(candidates) > 0 && request.CheckSeatRuntime != nil {
			originalSeatRuntime = request.CheckSeatRuntime
			request.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
				if state == SeatExited && slices.ContainsFunc(candidates, func(seat GhosttySeatEvidence) bool { return seat.Handle == ticket.Handle }) {
					return "", nil
				}
				return originalSeatRuntime(ticket, state)
			}
			defer func() { request.CheckSeatRuntime = originalSeatRuntime }()
		}
	}
	if hasJournal {
		if journal.SeatOp != nil {
			result.AggregateCode = 6
			result.Outcome = OutcomeActionRequired
			result.Reason = "seat_replace_unresolved"
			result.Remedy = fmt.Sprintf("unresolved seat %s for %s; rerun %s", journal.SeatOp.Operation, journal.SeatOp.Handle, journal.SeatOp.command(request.Session))
			return result, nil
		}
		if intent := journal.seatIntent(); intent != nil {
			if request.DryRun {
				result.Reason, result.Remedy = intent.unfinished(journal, request.Root)
				result.AggregateCode, result.Outcome = 6, OutcomeActionRequired
				return result, nil
			}
			return intent.settle(request, journal, result), nil
		}
		foreignJournal = request.HostIdentity != "" && journal.HostIdentity != request.HostIdentity
		if foreignJournal {
			moved, moveErr := zapmoved.DestinationOwns(request.Root.Base())
			if moveErr != nil {
				result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "zap_destination_unreadable"
				result.Detail = moveErr.Error()
				return result, nil
			}
			if !moved {
				foreignJournal = false
			} else {
				foreignJournalBytes = journalBytes
				// A whole-layout journal from another host is history. It supplies
				// neither the local nonce nor its plan. Local seat and join transactions
				// retain their original-host settlement requirement.
				if journal.JoinBinding != nil || journal.seatIntent() != nil {
					result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "launch_journal_context_mismatch"
					return result, nil
				}
				hasJournal = false
				if request.HeldLease != nil {
					nonce = request.HeldLease.LaunchNonce()
				} else {
					nonce, err = generateNonce()
				}
				if err == nil {
					planned, err = buildReconcilePlan(request, nonce, &result)
					if originalSeatRuntime != nil {
						request.CheckSeatRuntime = originalSeatRuntime
					}
				}
			}
		} else {
			// Only a journal of this host names a pane of this host.
			request.Placement = withRecordedLauncherPane(request.Placement, journal.Placement)
			if err := journal.ValidateRequest(request); err != nil {
				result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "launch_journal_context_mismatch"
				return result, nil
			}
			nonce = journal.LaunchNonce
			planned, err = plannedFromJournal(request, journal, &result)
			if err != nil {
				result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "launch_journal_plan_unavailable"
				return result, nil
			}
		}
	} else {
		if request.HeldLease != nil {
			nonce = request.HeldLease.LaunchNonce()
		} else {
			nonce, err = generateNonce()
		}
		if err == nil {
			planned, err = buildReconcilePlan(request, nonce, &result)
			// Per-seat planning skips only an already proven exited observation.
			// The old recovery transaction still owns complete runtime/wake proof.
			if originalSeatRuntime != nil {
				request.CheckSeatRuntime = originalSeatRuntime
			}
		}
	}
	if err != nil {
		return result, err
	}
	if hasJournal && !foreignJournal && request.HostIdentity != "" && journal.HostIdentity != request.HostIdentity {
		// Foreign history without a destination ownership proof cannot establish
		// local layout state. Keep the ordinary foreign-binding refusal instead
		// of mistaking its non-adoptable conversations for a no-op.
		result.Outcome, result.Reason = OutcomeActionRequired, "foreign_binding"
		result.Remedy = foreignJournalRemedy(request.Root.Base(), journal.HostIdentity, request.HostIdentity)
		result.AggregateCode = 6
		return result, nil
	}
	launcher := request.Launcher
	if launcher == LauncherAuto {
		launcher = ""
	}
	if len(planned) == 0 {
		if binding, bound, bindingErr := loadOptionalBinding(request.Root); bindingErr == nil && bound && !hasJournal && refuseEndedBinding(request, nil, binding, &result) {
			return result, nil
		}
		result.AggregateCode = aggregateReconcileCode(result.Agents)
		switch result.AggregateCode {
		case 0:
			result.Outcome = OutcomeNoAction
		case 6:
			result.Outcome = OutcomeActionRequired
			result.Reason = firstReconcileReason(result.Agents, 6)
			if result.Reason == "pi_approval_requires_operator" {
				for _, agent := range result.Agents {
					if agent.Code == 6 && agent.Reason == result.Reason {
						result.Detail = agent.DebugDetail
						break
					}
				}
			}
			// 5485: even a single stale no-turn seat needs a next step.
			if launcher == "" {
				launcher = boundLauncher
			}
			setNoSavedConversationResultRemedy(&result, request.ProjectRoot, request.Session, launcher, false)
		}
		return result, nil
	}
	plan := journal.Plan
	if hasJournal {
		plan.Agents = slices.Clone(plan.Agents)
		for i, agent := range planned {
			plan.Agents[i] = agent.plan
		}
	} else {
		plan = Plan{RecoverExitedSeats: request.Config.RecoverExitedSeats, Version: PlanVersion, Agents: make([]AgentPlan, 0, len(planned))}
		for _, agent := range planned {
			plan.Agents = append(plan.Agents, agent.plan)
		}
	}
	planDigest, err := plan.SemanticDigest()
	if err != nil {
		return result, err
	}
	if request.ValidatePlan != nil {
		if err := request.ValidatePlan(plan); err != nil {
			return result, err
		}
	}
	trust, err := request.planTrust(plan)
	if err != nil {
		return result, err
	}
	result.Plan, result.SemanticDigest = &plan, trust.current
	result.DeclarationDigest = request.DeclarationDigest
	authority, err := PlanAuthorityLines(plan)
	if err != nil {
		return result, err
	}
	result.Authority = authority
	if request.DryRun {
		request.ConfirmTrust = nil
		request.ConfirmRebind = nil
	}
	trusted, reason, err := ensurePlanTrust(request, plan, trust)
	if err != nil {
		markPlannedAgents(&result, planned, 6, reason)
		result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, err.Error()
		if reason == "trust_confirmation_unavailable" {
			setResumeTrustDiagnostic(request, &result)
		}
		return result, nil
	}
	if !trusted {
		markPlannedAgents(&result, planned, 6, "untrusted_config_digest")
		result.AggregateCode = 6
		result.Outcome = OutcomeActionRequired
		result.Reason = "untrusted_config_digest"
		setResumeTrustDiagnostic(request, &result)
		return result, nil
	}

	if request.DryRun {
		result.AggregateCode = aggregateReconcileCode(result.Agents)
		if err := reconcileDryRunAdmission(request, journal, hasJournal, nonce, planned, &result); err != nil {
			return result, err
		}
		return result, nil
	}
	if preview {
		state := InspectRebootWithOptions(request.Root, request.HostIdentity, request.Backends, RebootInspectOptions{AllowSameBoot: request.AllowSameBootResume, PlannedHandles: plannedAgentHandles(planned)})
		if state.Status != "eligible" {
			result.AggregateCode, result.Outcome, result.Reason, result.Remedy = 6, OutcomeActionRequired, state.Reason, state.Remedy
			return result, nil
		}
		if state.Generation != request.RebootGeneration {
			result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "binding_changed"
			return result, nil
		}
		result.AggregateCode = aggregateReconcileCode(result.Agents)
		result.Outcome = OutcomeWouldCreate
		if result.AggregateCode != 0 {
			result.Outcome = OutcomeActionRequired
			result.Reason = firstReconcileReason(result.Agents, result.AggregateCode)
			return result, nil
		}
		if bound, present, bindingErr := loadOptionalBinding(request.Root); bindingErr == nil && present {
			if _, placementErr := admitCreatePlacement(request, bound.Backend, request.Backends[bound.Backend]); placementErr != nil {
				markPlannedAgents(&result, planned, 6, PlacementUnsupportedReason)
				result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, PlacementUnsupportedReason
				result.Backend, result.Detail = bound.Backend, placementErr.Error()
			}
		}
		return result, nil
	}

	lease := request.HeldLease
	if lease == nil {
		lease, err = AcquireLease(request.Root, nonce, request.admission())
		if err != nil {
			reason, message := "launch_lease_unavailable", err.Error()
			if declaredMessage, declared := declaredReservationPublicMessage(err); declared {
				reason, message = "session_declared", declaredMessage
			}
			markPlannedAgents(&result, planned, 6, reason)
			result.AggregateCode = 6
			result.Outcome = OutcomeActionRequired
			result.Reason = message
			return result, nil
		}
		defer func() {
			if err := lease.Release(); err != nil {
				returnErr = errors.Join(returnErr, err)
			}
		}()
	} else {
		if lease.LaunchNonce() != nonce {
			return result, fmt.Errorf("held launch lease nonce does not match reconciliation generation")
		}
		if err := lease.authorizeWrite(request.Root); err != nil {
			return result, fmt.Errorf("validate held launch lease: %w", err)
		}
		if len(lease.LockedHandles()) != 0 {
			return result, fmt.Errorf("held launch lease already has handle locks")
		}
	}
	if request.Preflight != nil {
		if err := request.Preflight(); err != nil {
			return result, err
		}
	}
	handles := make([]string, 0, len(planned))
	for _, agent := range planned {
		handles = append(handles, agent.plan.Handle)
	}
	if err := lease.LockHandles(handles...); err != nil {
		return result, err
	}
	// The lock starts before the first source recheck and backend choice. Moving
	// it after chooseReconcileBackend would leave that proof outside exclusion.
	releaseNativeAdoption, err := acquireNativeAdoptionBaseLock(&request, planned)
	if err != nil {
		return result, err
	}
	defer func() {
		if releaseNativeAdoption != nil {
			returnErr = errors.Join(returnErr, releaseNativeAdoption())
		}
	}()
	if err := callCrashHook(request.CrashHook, "lease_acquired"); err != nil {
		return result, err
	}
	if !hasJournal {
		index, verifyErr := revalidateAdoptedNativeConversations(request.Context, request, planned, "", false)
		if verifyErr != nil {
			row := &result.Agents[planned[index].index]
			row.Code, row.ConversationDisposition, row.Reason = 6, DispositionActionRequired, nativeAdoptionReason(verifyErr)
			row.DebugDetail = verifyErr.Error()
			result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, row.Reason
			if row.Reason == NativeAdoptionTargetOccupied {
				result.Remedy = nativeAdoptionCause(verifyErr)
			}
			return result, nil
		}
	}

	binding, hasBinding, err := loadOptionalBinding(request.Root)
	if err != nil {
		markPlannedAgents(&result, planned, 6, "binding_unreadable")
		result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, err.Error()
		return result, nil
	}
	var historyBinding *BindingRecord
	if hasBinding {
		historyBinding = &binding
	}
	var historyJournal *LaunchJournal
	if hasJournal {
		historyJournal = &journal
	}
	addPiBridgeNotices(request, result.Agents, historyBinding, historyJournal)
	if request.Config.HasConsultants() {
		closed, closeErr := readConsultantClose(request.Root)
		if closeErr != nil {
			markPlannedAgents(&result, planned, 6, "consultant_close_record_unreadable")
			result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "consultant_close_record_unreadable"
			result.Detail, result.Remedy = closeErr.Error(), "repair the session's last-close.json, then retry"
			return result, nil
		}
		mailbox, mailboxErr := consultantMailboxHistory(request.Root, request.Config)
		if mailboxErr != nil {
			markPlannedAgents(&result, planned, 6, "consultant_mailbox_history_unreadable")
			result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "consultant_mailbox_history_unreadable"
			result.Detail, result.Remedy = mailboxErr.Error(), "make the session agents directory readable, then retry"
			return result, nil
		}
		request.consultantHighWater, err = reconcileConsultantHighWater(request.Config, historyBinding, historyJournal, closed, mailbox)
		var issuedErr *consultantAlreadyIssuedError
		if errors.As(err, &issuedErr) {
			markPlannedAgents(&result, planned, 6, "consultant_n_already_issued")
			result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "consultant_n_already_issued"
			result.Remedy = issuedErr.Error()
			return result, nil
		}
		if err != nil {
			return result, err
		}
	}
	if hasBinding && binding.Backend == LauncherTMux {
		if pendingHandle, pendingErr := unresolvedFreshSeatReplace(request.Root, binding, ""); pendingErr != nil {
			markPlannedAgents(&result, planned, 6, "ticket_unverified")
			result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, pendingErr.Error()
			if request.RebootGeneration != "" {
				result.Reason = "ticket_unverified"
				result.Remedy = rebootInspectRemedy(request.Root)
			}
			return result, nil
		} else if pendingHandle != "" {
			markPlannedAgents(&result, planned, 6, "seat_replace_unresolved")
			result.AggregateCode = 6
			result.Outcome = OutcomeActionRequired
			result.Reason = "seat_replace_unresolved"
			result.Remedy = unresolvedReplaceRemedy(request.Root, request.Session, pendingHandle)
			return result, nil
		}
	}
	if request.RebootGeneration != "" {
		if !hasBinding || request.RebootGeneration != binding.EffectiveGeneration() {
			result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "binding_changed"
			return result, nil
		}
		state := InspectRebootWithOptions(request.Root, request.HostIdentity, request.Backends, RebootInspectOptions{AllowSameBoot: request.AllowSameBootResume, PlannedHandles: plannedAgentHandles(planned)})
		if state.Status != "eligible" || state.Generation != request.RebootGeneration {
			result.AggregateCode, result.Outcome, result.Reason, result.Remedy = 6, OutcomeActionRequired, state.Reason, state.Remedy
			return result, nil
		}
		// Use the bound backend and the ordinary session resume path.
		request.Launcher = binding.Backend
	}
	if request.RecoveryGeneration != "" {
		if !hasBinding || request.RecoveryGeneration != binding.EffectiveGeneration() || binding.Backend != LauncherGhostty {
			result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "binding_changed"
			return result, nil
		}
		state := InspectReboot(request.Root, request.HostIdentity, request.Backends)
		if state.Status != "eligible" || state.Generation != request.RecoveryGeneration || state.Reason != RebootReasonPresentLayoutSeatRecovery {
			result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, state.Reason
			result.Remedy = state.Remedy
			return result, nil
		}
		request.Launcher = binding.Backend
	}
	var backendName string
	var backend Backend
	var detect DetectResult
	var create CreateResult
	resolvedPlacement := journal.Placement
	var joinBinding *BindingRecord
	var joinKept []string
	recoveredCreate := false
	journalActive := hasJournal
	if hasJournal {
		current, present, loadErr := loadOptionalJournal(request.Root)
		if loadErr != nil || !present || !reflect.DeepEqual(current, journal) {
			result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "launch_journal_changed"
			return result, nil
		}
		journal = current
		if journal.JoinBinding != nil {
			var classification ReconcileResult
			backendName, backend, detect, _, _, err = classifyJournalRecovery(request, journal, binding, hasBinding, &classification)
			if err != nil {
				return result, err
			}
			if classification.Outcome == OutcomeActionRequired {
				result.Outcome, result.Reason = classification.Outcome, classification.Reason
				result.AggregateCode = 6
				return result, nil
			}
			if classification.Outcome == OutcomeCreated {
				// The join's binding is already published; only the journal
				// is left to retire.
				outcomeReported = true
				if err := commitRecoveredJournal(request, lease, journal); err != nil {
					return result, err
				}
				result.Backend, result.Outcome, result.Joined = journal.Backend, OutcomeCreated, true
				setAgentTerminals(&result, binding)
				result.AggregateCode = aggregateReconcileCode(result.Agents)
				return result, nil
			}
			copied := *journal.JoinBinding
			joinBinding = &copied
			var recheck []plannedAgent
			for _, agent := range planned {
				if joinAdoptionNeedsRecheck(agent, journal) {
					recheck = append(recheck, agent)
				}
			}
			if len(recheck) > 0 {
				index, verifyErr := revalidateAdoptedNativeConversations(request.Context, request, recheck, journal.LaunchNonce, false)
				if verifyErr != nil {
					row := &result.Agents[recheck[index].index]
					row.Code, row.ConversationDisposition, row.Reason = 6, DispositionActionRequired, nativeAdoptionReason(verifyErr)
					row.DebugDetail = verifyErr.Error()
					result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, row.Reason
					result.Remedy = fmt.Sprintf("if the selected native conversation is live elsewhere, exit it through its provider-supported seam and retry amq launch with the unchanged declaration: %v", nativeAdoptionCause(verifyErr))
					return result, nil
				}
			}
		} else {
			backendName, backend, detect, create, recoveredCreate, err = classifyJournalRecovery(request, journal, binding, hasBinding, &result)
			outcomeReported = recoveredCreate
			if err != nil {
				return result, err
			}
			if result.Outcome == OutcomeActionRequired {
				markPlannedAgents(&result, planned, 6, result.Reason)
				result.AggregateCode = 6
				return result, nil
			}
			if !hasBinding {
				index, verifyErr := revalidateAdoptedNativeConversations(request.Context, request, planned, journal.LaunchNonce, recoveredCreate)
				if verifyErr != nil {
					row := &result.Agents[planned[index].index]
					row.Code, row.ConversationDisposition, row.Reason = 6, DispositionActionRequired, nativeAdoptionReason(verifyErr)
					row.DebugDetail = verifyErr.Error()
					result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, row.Reason
					result.Remedy = fmt.Sprintf("if the selected native conversation is live elsewhere, exit it through its provider-supported seam and retry amq launch with the unchanged declaration: %v", nativeAdoptionCause(verifyErr))
					return result, nil
				}
			}
			if hasBinding && journalMatchesBinding(journal, binding) {
				outcomeReported = true
				if err := commitRecoveredJournal(request, lease, journal); err != nil {
					return result, err
				}
				result.Backend, result.Outcome = journal.Backend, OutcomeCreated
				setAgentTerminals(&result, binding)
				result.AggregateCode = aggregateReconcileCode(result.Agents)
				return result, nil
			}
			if !recoveredCreate {
				// Reclaim proved the old generation absent. Recreate the exact trusted
				// plan under the existing resume policy and journal generation.
				if refuseSecondTeam(request.Root, nil, planned, false, true, &result) {
					return result, nil
				}
				if err := ClearJournal(request.Root, lease, journal); err != nil {
					return result, err
				}
				journalActive = false
			}
		}
	} else {
		if hasBinding {
			seats, join, reason := reconcileLiveSeats(request, binding, planned)
			result.Seats = seats
			if reason == ReasonLiveParticipantRefused && refuseEndedBinding(request, planned, binding, &result) {
				return result, nil
			}
			if reason != "" {
				refusedSeats := 0
				for _, seat := range seats {
					if seat.Decision == SeatRefused {
						refusedSeats++
					}
				}
				result.Remedy = joinRefusalRemedy(reason, request.Session, binding.Backend, request.Placement, refusedSeats)
				if result.Remedy == "" && binding.Backend == LauncherTMux && result.Evidence != "" {
					result.Remedy = unknownTmuxRemedy(binding, result.Evidence)
				}
				markPlannedAgents(&result, planned, 6, reason)
				result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, reason
				return result, nil
			}
			if join {
				copied := binding
				joinBinding = &copied
				kept := make(map[string]bool, len(seats))
				for _, seat := range seats {
					if seat.Decision == SeatKept {
						kept[seat.Handle] = true
					}
				}
				for i := range planned {
					if kept[planned[i].plan.Handle] {
						planned[i].write = false
						joinKept = append(joinKept, planned[i].plan.Handle)
					}
				}
				slices.Sort(joinKept)
				markJoinRows(binding, planned, &result)
				if err := markExitedRexSeats(request, binding, &result); err != nil {
					recordRexSeatRefusal(&result, err)
					return result, nil
				}
			}
		}
		attachSafe := true
		for _, agent := range planned {
			attachSafe = attachSafe && !agent.write
		}
		if joinBinding != nil {
			backendName = binding.Backend
			backend = request.Backends[backendName]
			if backend == nil {
				markPlannedAgents(&result, planned, 6, "bound_launcher_not_available")
				result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "bound_launcher_not_available"
				return result, nil
			}
			detect = backend.Detect()
			if err := detect.Validate(); err != nil {
				return result, err
			}
		} else {
			var proceed bool
			backendName, backend, detect, proceed, err = chooseReconcileBackend(&request, lease, planned, binding, hasBinding, foreignJournal, attachSafe, &result, &outcomeReported)
			if err != nil || !proceed {
				if err != nil {
					code := reconcileErrorCode(err)
					markPlannedAgents(&result, planned, code, "backend_reconciliation_failed")
					result.AggregateCode, result.Reason = code, err.Error()
					return result, nil
				}
				if result.Outcome == OutcomeActionRequired && result.AggregateCode == 6 {
					return result, nil
				}
				if result.Outcome == OutcomeAttached || result.Outcome == OutcomeRecovered {
					result.AggregateCode = aggregateReconcileCode(result.Agents)
					setNoSavedConversationResultRemedy(&result, request.ProjectRoot, request.Session, backendName, request.Config.RecoverExitedSeats)
					return result, nil
				}
				markPlannedAgents(&result, planned, 6, result.Reason)
				result.AggregateCode = 6
				return result, nil
			}
		}
	}
	if joinBinding != nil {
		if !hasJournal {
			request.Placement = withRecordedLauncherPane(request.Placement, joinBinding.Placement)
		}
	} else if !hasJournal {
		placement, placementErr := admitCreatePlacement(request, backendName, backend)
		if placementErr != nil {
			markPlannedAgents(&result, planned, 6, PlacementUnsupportedReason)
			result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, PlacementUnsupportedReason
			result.Backend, result.Detail = backendName, placementErr.Error()
			return result, nil
		}
		request.Placement = placement
	}
	if request.AfterAdmission != nil {
		if err := request.AfterAdmission(lease); err != nil {
			return result, err
		}
	}
	result.Backend = backendName
	joinJournal := false
	switch backend.(type) {
	case *TmuxBackend:
		joinJournal = joinBinding != nil && backendName == LauncherTMux
	case *RexBackend:
		joinJournal = joinBinding != nil && backendName == LauncherRex
	case *GhosttyBackend:
		joinJournal = joinBinding != nil && backendName == LauncherGhostty
	}
	persistCandidate := func(candidate BindingRecord) error {
		candidate.BootID = journal.BootID
		candidate.CallerContext = cloneCallerContext(request.CallerContext)
		if journal.JoinBinding != nil {
			candidate.Revision = journal.LaunchNonce
		}
		if err := candidate.Validate(); err != nil {
			return fmt.Errorf("backend returned invalid candidate binding: %w", err)
		}
		if !journalMatchesBinding(journal, candidate) {
			return fmt.Errorf("backend returned candidate outside the journaled launch generation")
		}
		if journal.CandidateBinding != nil {
			if !reflect.DeepEqual(*journal.CandidateBinding, candidate) {
				return fmt.Errorf("backend changed its immutable candidate binding")
			}
			return nil
		}
		journal.CandidateBinding = &candidate
		return WriteJournal(request.Root, lease, journal)
	}

	var ticketAgents []plannedAgent
	if !recoveredCreate {
		if err := applyPlanWorktrees(request.Context, request.ProjectRoot, request.Config, &plan); err != nil {
			return result, err
		}
		if !journalActive && detect.Profile.Has(CapCreate) && (joinBinding == nil || joinJournal) {
			journal, err = NewLaunchJournal(request, backendName, detect, plan, planDigest, nonce, plannedAgentResults(result.Agents, planned), plannedConversations(planned), time.Now())
			if err != nil {
				return result, err
			}
			journal.BootID = lease.holder.BootID
			if joinJournal {
				migrated, err := joinBaseline(request, lease, *joinBinding, detect)
				if err != nil {
					return result, err
				}
				joinBinding = &migrated
				copied := *joinBinding
				journal.JoinBinding = &copied
				journal.JoinKept = joinKept
				if rex, ok := backend.(*RexBackend); ok {
					if journal.JoinNeighbors, err = rex.joinNeighbors(request.Context, migrated); err != nil {
						return result, err
					}
				}
			}
			if err := writeJournalReplacing(request.Root, lease, journal, foreignJournalBytes); err != nil {
				return result, err
			}
			journalActive = true
			if err := callCrashHook(request.CrashHook, "journal_written"); err != nil {
				return result, err
			}
		}
		createAgents := agentsForCreate(planned, joinBinding)
		ticketAgents = createAgents
		if backendName == LauncherGhostty && hasJournal {
			ticketAgents = nil
			for _, agent := range createAgents {
				acknowledged := false
				if slices.ContainsFunc(journal.JoinDeltas, func(delta JoinDelta) bool { return delta.Handle == agent.plan.Handle }) {
					ticket, err := LoadExecutionTicket(request.Root, agent.plan.Handle)
					if err != nil && !errors.Is(err, os.ErrNotExist) {
						return result, err
					}
					acknowledged = err == nil && ticket.LaunchNonce == agent.plan.LaunchNonce && (ticket.State != ExecutionPending || ticket.SeatExecHolder() != nil)
				}
				if !acknowledged {
					ticketAgents = append(ticketAgents, agent)
				}
			}
		}
		ticketRequest := request
		if joinBinding != nil {
			ticketRequest.joinLayout = joinBinding.LaunchNonce
		}
		if err := writeExecutionTickets(ticketRequest, lease, ticketAgents, amqExecutable, backendName, detect.Profile.Identity()); err != nil {
			return result, err
		}
		if releaseNativeAdoption != nil {
			if err := releaseNativeAdoption(); err != nil {
				return result, err
			}
			releaseNativeAdoption = nil
		}
		createPlan := plan
		if joinBinding != nil {
			createPlan = Plan{RecoverExitedSeats: plan.RecoverExitedSeats, Version: PlanVersion, Agents: make([]AgentPlan, 0)}
			for _, agent := range createAgents {
				createPlan.Agents = append(createPlan.Agents, agent.plan)
			}
		}
		var joinRearm func(string) error
		if journalActive && joinJournal && backendName == LauncherGhostty {
			joinRearm = func(handle string) error {
				for _, agent := range createAgents {
					if agent.plan.Handle == handle {
						return rearmExecutionTickets(ticketRequest, lease, []plannedAgent{agent}, amqExecutable, backendName, detect.Profile.Identity())
					}
				}
				return fmt.Errorf("ghostty join re-arm has no planned agent for %s", handle)
			}
		}
		var joinProgress func(JoinDelta) error
		if journalActive && joinJournal {
			joinProgress = func(delta JoinDelta) error {
				journal.JoinDeltas = append(slices.DeleteFunc(slices.Clone(journal.JoinDeltas),
					func(prior JoinDelta) bool { return prior.Handle == delta.Handle }), delta)
				if err := WriteJournal(request.Root, lease, journal); err != nil {
					return err
				}
				if err := callCrashHook(request.CrashHook, "join_delta_written:"+delta.Handle); err != nil {
					return &joinProgressCrashError{err: err}
				}
				return nil
			}
		}
		candidateHook := persistCandidate
		if !journalActive {
			candidateHook = nil
		}
		titles, err := titlesForPlanned(request.Session, planned)
		if err != nil {
			log.Printf("seat title construction failed; using handle-only titles: %v", err)
			titles = nil
		}
		outcomeReported = true
		createPlacement := request.Placement
		resolvedPlacement = journal.Placement
		if backendName == LauncherCommands && request.Config.HasConsultants() {
			createPlacement = nil
			resolvedPlacement, err = ResolvePlacement(backendName, request.Placement)
			if err != nil {
				return result, err
			}
		}
		create, err = backend.Create(CreateRequest{
			ProjectRoot: request.ProjectRoot, Session: request.Session, Plan: createPlan, Titles: titles,
			AMQPath: amqExecutable, Root: request.Root, Placement: createPlacement,
			InstanceIdentity: detect.InstanceIdentity,
			JoinBinding:      joinBinding,
			JoinRetry:        joinBinding != nil && hasJournal,
			JoinRearm:        joinRearm,
			JoinNeighbors:    journal.JoinNeighbors,
			JoinDeltas:       slices.Clone(journal.JoinDeltas), JoinProgress: joinProgress,
			PersistCandidate: candidateHook,
		})
		if err != nil {
			var crashErr *joinProgressCrashError
			if errors.As(err, &crashErr) {
				return result, crashErr
			}
			var definite *DefinitePreCreateError
			if errors.As(err, &definite) {
				outcomeReported = false
				if clearErr := removeExecutionTickets(request.Root, lease, ticketAgents); clearErr != nil {
					return result, errors.Join(err, clearErr)
				}
				if journalActive && !foreignJournal {
					if clearErr := ClearJournal(request.Root, lease, journal); clearErr != nil {
						return result, errors.Join(err, clearErr)
					}
				}
			}
			code := reconcileErrorCode(err)
			if journalActive && definite == nil {
				code = 6
				result.Outcome = OutcomeActionRequired
			}
			markPlannedAgents(&result, planned, code, "backend_create_failed")
			result.AggregateCode, result.Reason = code, err.Error()
			return result, nil
		}
		if err := callCrashHook(request.CrashHook, "backend_created"); err != nil {
			return result, err
		}
	}
	if request.Config.HasConsultants() {
		if create.Outcome == OutcomeCreated {
			create.Binding.ConsultantHighWater = request.consultantHighWater
			create.Binding.Placement = resolvedPlacement
			if joinBinding != nil {
				create.Binding.Placement = joinBinding.Placement
				if create.Binding.Placement.Effective.Layout == PlacementLayoutMain {
					create.Binding.Placement.Effective.ConsultantNs = request.Config.ConsultantNs()
				} else {
					create.Binding.Placement.Effective.ConsultantNs = nil
					if create.Binding.Placement.Requested == nil {
						create.Binding.Placement.Requested = clonePlacement(resolvedPlacement.Requested)
					} else {
						requested := clonePlacement(create.Binding.Placement.Requested)
						requested.ConsultantNs = request.Config.ConsultantNs()
						create.Binding.Placement.Requested = requested
					}
					create.Binding.Placement.ReasonCode = PlacementFallbackReason
				}
			}
		}
		result.Placement = resolvedPlacement
	}
	if backendName == LauncherGhostty && create.Outcome == OutcomeCreated && joinBinding == nil && !create.NewWindow {
		create.Binding.Placement.Effective.Target = PlacementTargetCurrentWindow
	}
	result.Outcome, result.Commands = create.Outcome, create.Commands
	result.Joined, result.NewWindow = joinBinding != nil, create.NewWindow
	if create.Outcome == OutcomeUnsupported {
		reason := create.Reason
		if reason == "" {
			reason = "backend_unsupported"
		}
		markPlannedAgents(&result, planned, 6, reason)
		result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, reason
		return result, nil
	}
	var candidate *BindingRecord
	if create.Outcome == OutcomeCreated {
		if journalActive && journal.Phase == JournalCreated {
			candidate = journal.Binding
			if joinBinding != nil {
				// The retry may have opened a recorded seat again.
				joined := *journal.Binding
				joined.Resources = create.Binding.Resources
				candidate = &joined
			}
			result.Placement = journal.Binding.Placement
		} else {
			candidate, err = finalizeCreatedState(request.Root, create, backendName, detect, nonce, request.CallerContext, planned, &result, joinBinding)
			result.Placement = create.Binding.Placement
			if err != nil {
				return result, err
			}
			if candidate != nil {
				candidate.BootID = journal.BootID
			}
			if err := callCrashHook(request.CrashHook, "evidence_written"); err != nil {
				return result, err
			}
		}
	}
	if journalActive {
		if candidate == nil {
			result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "managed_create_not_completed"
			return result, nil
		}
		journal.Phase, journal.Binding, journal.CandidateBinding = JournalCreated, candidate, nil
		journal.Agents, journal.Conversations = plannedAgentResults(result.Agents, planned), plannedConversations(planned)
		if err := WriteJournal(request.Root, lease, journal); err != nil {
			return result, err
		}
		if err := callCrashHook(request.CrashHook, "journal_created"); err != nil {
			return result, err
		}
	}
	if create.Outcome == OutcomeCreated && candidate != nil && result.ExecutionReport != nil {
		if observer, ok := backend.(BackendExitObserver); ok {
			result.ExecutionReport.observeWith(observer, request, *candidate, planned)
		}
		for _, agent := range ticketAgents {
			resource, count := findBoundResource(*candidate, agent.plan.Handle)
			if count > 1 {
				return result, fmt.Errorf("created seat %s has %d bound pane resources", agent.plan.Handle, count)
			}
			result.ExecutionReport.Seats = append(result.ExecutionReport.Seats, ExecutionSeat{
				Handle: agent.plan.Handle, Nonce: agent.plan.LaunchNonce, Layout: candidate.LaunchNonce, Resource: resource.OpaqueID,
			})
		}
		if joinBinding != nil {
			// A kept seat whose program ended does not run: the report names its
			// cause and its command.
			ended := endedBoundSeats(request, backend, *joinBinding, result.Agents)
			refuseSeatRows(&result, ended)
			result.ExecutionReport.Seats = append(result.ExecutionReport.Seats, ended...)
		}
	}
	for i := range planned {
		if planned[i].write {
			record, err := keepPromotedCapture(request.Root, planned[i].record)
			if err != nil {
				return result, err
			}
			if err := WriteConversation(request.Root, lease, record); err != nil {
				return result, err
			}
		}
	}
	if err := callCrashHook(request.CrashHook, "conversations_written"); err != nil {
		return result, err
	}
	if candidate != nil {
		if recoveredCreate {
			if err := revalidateAdoption(request, backend, journal, *candidate); err != nil {
				result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "launch_recovery_changed"
				return result, nil
			}
		}
		if !journalActive {
			candidate.BootID = binding.BootID
		}
		if err := WriteBinding(request.Root, lease, *candidate); err != nil {
			return result, err
		}
		setAgentTerminals(&result, *candidate)
		if err := callCrashHook(request.CrashHook, "binding_written"); err != nil {
			return result, err
		}
		if err := rememberLaunchRoot(request); err != nil {
			return result, err
		}
	}
	if journalActive {
		if err := ClearJournal(request.Root, lease, journal); err != nil {
			return result, err
		}
		if err := callCrashHook(request.CrashHook, "journal_cleared"); err != nil {
			return result, err
		}
	}
	if create.ActionRequired || create.Outcome == OutcomeCommandsEmitted || create.Outcome == OutcomeActionRequired {
		for _, agent := range planned {
			if result.Agents[agent.index].Code == 0 {
				result.Agents[agent.index].Code = 6
				if result.Agents[agent.index].Reason == "" {
					result.Agents[agent.index].Reason = "commands_emitted"
				}
			}
		}
		result.AggregateCode = 6
		result.Reason = "execute the emitted commands to complete launch"
		return result, nil
	}
	result.AggregateCode = aggregateReconcileCode(result.Agents)
	if result.AggregateCode != 0 && result.Reason == "" {
		result.Reason = firstReconcileReason(result.Agents, result.AggregateCode)
	}
	// 5485: a newly created binding fixes an automatic launcher's concrete
	// backend for the retry without an extra resource inspection.
	if launcher == "" && create.Outcome == OutcomeCreated {
		launcher = backendName
	}
	setNoSavedConversationResultRemedy(&result, request.ProjectRoot, request.Session, launcher, false)
	return result, nil
}

const reclaimTimeout = 5 * time.Second

func plannedFromJournal(request ReconcileRequest, journal LaunchJournal, result *ReconcileResult) ([]plannedAgent, error) {
	result.Agents = slices.Clone(journal.Agents)
	planned := make([]plannedAgent, len(journal.Plan.Agents))
	for i, plan := range journal.Plan.Agents {
		var cfg ProjectAgentConfig
		foundConfig := false
		for _, candidate := range request.Config.Agents {
			if candidate.Handle == plan.Handle {
				cfg, foundConfig = candidate, true
				break
			}
		}
		if !foundConfig {
			return nil, fmt.Errorf("launch journal handle %q does not match current roster", plan.Handle)
		}
		resultIndex := -1
		for j, agentResult := range journal.Agents {
			if agentResult.Handle == plan.Handle {
				resultIndex = j
				break
			}
		}
		if resultIndex < 0 {
			return nil, fmt.Errorf("launch journal handle %q has no result", plan.Handle)
		}
		if err := verifyAuthorizedParticipantIdentity(request, cfg); err != nil {
			if cfg.Worktree != nil {
				return nil, fmt.Errorf("agent %q: %w", cfg.Handle, err)
			}
			result.Agents[resultIndex].Code = 6
			result.Agents[resultIndex].ConversationDisposition = DispositionActionRequired
			result.Agents[resultIndex].Reason = "authorized_identity_changed"
			return nil, nil
		}
		adapter := request.Adapters[cfg.Adapter]
		if adapter == nil || adapter.Mode() != plan.AdapterMode {
			return nil, fmt.Errorf("launch journal adapter for %q is unavailable or changed", plan.Handle)
		}
		if err := validateWrapperFileForProject(plan.Wrapper, request.ProjectRoot); err != nil {
			return nil, fmt.Errorf("launch journal wrapper for %q: %w", plan.Handle, err)
		}
		if err := ValidateExecutableContainment(cfg.Command[0], request.ProjectRoot, adapter.Name()); err != nil {
			return nil, fmt.Errorf("launch journal provider for %q: %w", plan.Handle, err)
		}
		if err := prepareSeatCompanion(adapter, request, cfg.Command); err != nil {
			return nil, fmt.Errorf("launch journal companion for %q: %w", plan.Handle, err)
		}
		capabilities := adapter.Capabilities(request.Context)
		if err := ValidateAdapterCapabilities(adapter, capabilities); err != nil {
			return nil, err
		}
		if !capabilities.Available {
			return nil, fmt.Errorf("launch journal adapter for %q is unavailable", plan.Handle)
		}
		plan.Provider = adapter.Name()
		if journal.ApprovePi && adapter.Name() == PiProvider {
			_, bypassArgs, err := PartitionStaticProviderArgs(PiProvider, cfg.Command[1:])
			if err != nil {
				return nil, fmt.Errorf("launch journal pi arguments for %q: %w", plan.Handle, err)
			}
			if !piUserTrustOverride(bypassArgs) {
				pi, ok := adapter.(*PiAdapter)
				if !ok {
					return nil, fmt.Errorf("launch journal pi adapter for %q cannot revalidate approval", plan.Handle)
				}
				revalidated, err := pi.revalidateJournaledPiApproval(plan, !request.DryRun)
				if err != nil {
					return nil, fmt.Errorf("launch journal pi approval for %q: %w", plan.Handle, err)
				}
				plan = revalidated
			}
		}
		adopted := cfg.AdoptConversation != "" && plan.ConversationID == cfg.AdoptConversation &&
			journal.Conversations[i].State == CapturePending
		write := (journal.Agents[resultIndex].ConversationDisposition != DispositionResumed || adopted) &&
			!slices.Contains(journal.JoinKept, plan.Handle)
		planned[i] = plannedAgent{
			plan: plan, launch: launchFactsForDeclaration(cfg), record: journal.Conversations[i], write: write, adopted: adopted, index: resultIndex,
			adapter: adapter, providerVersion: journal.Conversations[i].ProviderVersion,
		}
	}
	return planned, nil
}

// classifyJournalRecovery performs the read-only admission for whole-layout
// and join journals. It writes only this invocation's result. The apply path
// owns the subsequent commit, clear or create; a preview stops here.
func classifyJournalRecovery(request ReconcileRequest, journal LaunchJournal, binding BindingRecord, hasBinding bool, result *ReconcileResult) (string, Backend, DetectResult, CreateResult, bool, error) {
	if hasBinding && request.HostIdentity != "" && binding.HostIdentity != request.HostIdentity && journal.HostIdentity != request.HostIdentity {
		result.Outcome, result.Reason = OutcomeActionRequired, "foreign_binding"
		return journal.Backend, nil, DetectResult{}, CreateResult{}, false, nil
	}
	if journal.JoinBinding != nil {
		if hasBinding && journal.Phase == JournalCreated && journal.Binding != nil && reflect.DeepEqual(*journal.Binding, binding) {
			result.Outcome = OutcomeCreated
			return journal.Backend, nil, DetectResult{}, CreateResult{}, false, nil
		}
		if !hasBinding || !reflect.DeepEqual(*journal.JoinBinding, binding) {
			result.Outcome, result.Reason = OutcomeActionRequired, "launch_journal_binding_conflict"
			return journal.Backend, nil, DetectResult{}, CreateResult{}, false, nil
		}
		backend := request.Backends[journal.Backend]
		if backend == nil {
			result.Outcome, result.Reason = OutcomeActionRequired, "journaled_launcher_not_available"
			return journal.Backend, nil, DetectResult{}, CreateResult{}, false, nil
		}
		detect := backend.Detect()
		if err := detect.Validate(); err != nil {
			return journal.Backend, backend, detect, CreateResult{}, false, err
		}
		if !detect.Available || detect.Profile.Identity() != journal.Profile || compareHostIdentity(journal.HostIdentity, detect.hostIdentity()) != identityMatch || detect.InstanceIdentity != journal.InstanceIdentity {
			result.Outcome, result.Reason = OutcomeActionRequired, "launch_journal_context_mismatch"
			return journal.Backend, backend, detect, CreateResult{}, false, nil
		}
		return journal.Backend, backend, detect, CreateResult{}, false, nil
	}
	requested := strings.TrimSpace(request.Launcher)
	if requested != "" && requested != LauncherAuto && requested != journal.Backend {
		result.Outcome, result.Reason = OutcomeActionRequired, "launch_journal_backend_conflict"
		return journal.Backend, nil, DetectResult{}, CreateResult{}, false, nil
	}
	backend := request.Backends[journal.Backend]
	if backend == nil {
		result.Outcome, result.Reason = OutcomeActionRequired, "journaled_launcher_not_available"
		return journal.Backend, nil, DetectResult{}, CreateResult{}, false, nil
	}
	detect := backend.Detect()
	if err := detect.Validate(); err != nil {
		return journal.Backend, backend, detect, CreateResult{}, false, err
	}
	if !detect.Available || detect.Profile.Identity() != journal.Profile || compareHostIdentity(journal.HostIdentity, detect.hostIdentity()) != identityMatch || detect.InstanceIdentity != journal.InstanceIdentity {
		result.Outcome, result.Reason = OutcomeActionRequired, "launch_journal_context_mismatch"
		return journal.Backend, backend, detect, CreateResult{}, false, nil
	}
	if hasBinding && request.HostIdentity != "" && binding.HostIdentity != request.HostIdentity {
		owned, err := zapmoved.DestinationOwns(request.Root.Base())
		if err != nil {
			result.Outcome, result.Reason, result.Detail = OutcomeActionRequired, "zap_destination_unreadable", err.Error()
			return journal.Backend, nil, DetectResult{}, CreateResult{}, false, nil
		}
		if !owned {
			result.Outcome, result.Reason = OutcomeActionRequired, "launch_journal_binding_conflict"
			return journal.Backend, nil, DetectResult{}, CreateResult{}, false, nil
		}
		// A proven move lets the fresh local generation supersede the old host's
		// binding without inspecting or reclaiming its terminal resources.
		hasBinding = false
	}
	if hasBinding {
		if !journalMatchesBinding(journal, binding) {
			result.Outcome, result.Reason = OutcomeActionRequired, "launch_journal_binding_conflict"
		} else if journal.Phase != JournalCreated {
			result.Outcome, result.Reason = OutcomeActionRequired, "launch_journal_incomplete"
		}
		return journal.Backend, backend, detect, CreateResult{}, false, nil
	}
	reclaimer, ok := backend.(BackendReclaimer)
	if !ok || !detect.Profile.Has(CapReclaim) {
		result.Outcome, result.Reason = OutcomeActionRequired, "launch_recovery_not_supported"
		return journal.Backend, backend, detect, CreateResult{}, false, nil
	}
	reclaim, err := callReclaim(request.Context, reclaimer, journal, request.Root)
	if err != nil {
		return journal.Backend, backend, detect, CreateResult{}, false, err
	}
	result.Recovery = &RecoveryReport{Status: reclaim.Status, Evidence: reclaim.Evidence, Resources: slices.Clone(reclaim.Resources)}
	if strings.TrimSpace(reclaim.Evidence) == "" {
		return journal.Backend, backend, detect, CreateResult{}, false, fmt.Errorf("backend reclaim returned no evidence")
	}
	switch reclaim.Status {
	case ReclaimAbsent:
		return journal.Backend, backend, detect, CreateResult{}, false, nil
	case ReclaimAdoptable:
		reclaim.Binding.CallerContext = cloneCallerContext(journal.CallerContext)
		if journal.JoinBinding != nil {
			reclaim.Binding.Revision = journal.LaunchNonce
		}
		if err := reclaim.Binding.Validate(); err != nil || !journalMatchesBinding(journal, reclaim.Binding) {
			result.Outcome, result.Reason = OutcomeActionRequired, "launch_recovery_identity_mismatch"
			return journal.Backend, backend, detect, CreateResult{}, false, nil
		}
		if journal.CandidateBinding != nil && !reflect.DeepEqual(*journal.CandidateBinding, reclaim.Binding) {
			result.Outcome, result.Reason = OutcomeActionRequired, "launch_recovery_candidate_changed"
			return journal.Backend, backend, detect, CreateResult{}, false, nil
		}
		if journal.Phase == JournalCreated && (journal.Binding == nil || !reflect.DeepEqual(*journal.Binding, reclaim.Binding)) {
			result.Outcome, result.Reason = OutcomeActionRequired, "launch_recovery_identity_mismatch"
			return journal.Backend, backend, detect, CreateResult{}, false, nil
		}
		create := CreateResult{Outcome: OutcomeCreated, Profile: journal.Profile, Binding: reclaim.Binding, NewWindow: reclaim.Binding.Placement.Effective.Target == PlacementTargetNewWindow}
		return journal.Backend, backend, detect, create, true, nil
	case ReclaimIncomplete:
		result.Outcome, result.Reason = OutcomeActionRequired, "launch_recovery_incomplete"
	case ReclaimForeign:
		result.Outcome, result.Reason = OutcomeActionRequired, "launch_recovery_foreign"
	case ReclaimUnknown:
		result.Outcome = OutcomeActionRequired
		if journal.Backend == LauncherGhostty {
			result.Reason = "ghostty_orphan_unclassified"
			if reclaim.Evidence == ghosttyHiddenEvidence {
				result.Remedy = ghosttyHiddenRemedy
			}
			if reclaim.ghosttyTabMissing {
				result.Remedy = ghosttyMissingTabRemedy(request.ProjectRoot, request.Session)
			}
			if result.Remedy == "" {
				result.Remedy = ghosttyOrphanRemedy(journal, request.Root.Base())
			}
		} else {
			result.Reason = "launch_recovery_unknown"
		}
	default:
		return journal.Backend, backend, detect, CreateResult{}, false, fmt.Errorf("backend reclaim returned invalid status %q", reclaim.Status)
	}
	return journal.Backend, backend, detect, CreateResult{}, false, nil
}

func callReclaim(parent context.Context, backend BackendReclaimer, journal LaunchJournal, root *fsq.DeliveryRoot) (ReclaimResult, error) {
	ctx, cancel := context.WithTimeout(parent, reclaimTimeout)
	defer cancel()
	result, err := backend.Reclaim(ReclaimRequest{Context: ctx, Journal: journal, Root: root})
	result.Binding.BootID = journal.BootID
	return result, err
}

func revalidateAdoption(request ReconcileRequest, backend Backend, journal LaunchJournal, candidate BindingRecord) error {
	reclaimer, ok := backend.(BackendReclaimer)
	if !ok {
		return fmt.Errorf("backend no longer supports reclaim")
	}
	reclaim, err := callReclaim(request.Context, reclaimer, journal, request.Root)
	if err != nil {
		return err
	}
	reclaim.Binding.CallerContext = cloneCallerContext(journal.CallerContext)
	if journal.JoinBinding != nil {
		reclaim.Binding.Revision = journal.LaunchNonce
	}
	if reclaim.Status != ReclaimAdoptable || !reflect.DeepEqual(reclaim.Binding, candidate) {
		return fmt.Errorf("journaled resource changed before binding commit")
	}
	return nil
}

func finalizeCreatedState(root *fsq.DeliveryRoot, create CreateResult, backendName string, detect DetectResult, nonce string, callerContext map[string]string, planned []plannedAgent, result *ReconcileResult, joinBinding *BindingRecord) (*BindingRecord, error) {
	created := create.Binding
	created.CallerContext = cloneCallerContext(callerContext)
	bindingNonce := nonce
	if joinBinding != nil {
		bindingNonce = joinBinding.LaunchNonce
		created.Revision = nonce
		if nonce == joinBinding.LaunchNonce {
			// Apply runs under the layout's own nonce. The joined layout still
			// needs a generation that no earlier preview saw.
			revision, err := generateNonce()
			if err != nil {
				return nil, err
			}
			created.Revision = revision
		}
	}
	if created.Backend != backendName || created.Profile != detect.Profile.Identity() || created.LaunchNonce != bindingNonce ||
		created.HostIdentity != detect.HostIdentity || created.InstanceIdentity != detect.InstanceIdentity {
		return nil, fmt.Errorf("backend returned a binding outside the selected launch generation")
	}
	if err := created.Validate(); err != nil {
		return nil, fmt.Errorf("backend returned invalid binding: %w", err)
	}
	executionEvidence := ConversationExecutionEvidence{
		Backend: backendName, Profile: detect.Profile.Identity(), Outcome: OutcomeCreated, LaunchNonce: nonce,
	}
	for i := range planned {
		agent := &planned[i]
		if agent.write && !agent.plan.PreSpawnAcquire && agent.plan.AdapterMode != AdapterModeMint {
			evidence := executionEvidence
			agent.record.ExecutionEvidence = &evidence
		}
		if agent.plan.AdapterMode == AdapterModeMint && agent.write {
			// A mint identity is resumable only after the execution wrapper has
			// durably acknowledged provider start. Backend creation alone can
			// succeed while the wrapper is killed before exec.
			if ticket, ticketErr := LoadExecutionTicket(root, agent.plan.Handle); ticketErr == nil && ticket.State == ExecutionAcknowledged {
				record, recordErr := LoadConversation(root, agent.plan.Handle)
				if recordErr != nil {
					return nil, recordErr
				}
				agent.record = record
			} else if ticketErr != nil && !errors.Is(ticketErr, os.ErrNotExist) {
				return nil, ticketErr
			}
		}
		if agent.write && !agent.plan.PreSpawnAcquire && agent.plan.AdapterMode != AdapterModeMint {
			// The adapter owns conversation provenance even when AMQ captures none.
			capture := agent.adapter.CaptureIdentity(CaptureRequest{
				LaunchNonce: agent.plan.LaunchNonce, ExpectedProviderVersion: agent.providerVersion,
			})
			agent.record.State, agent.record.Identity, agent.record.Reason = capture.State, capture.Identity, capture.Reason
			if capture.State == CapturePending {
				agent.record.ExecutionEvidence = nil
			} else if !capture.CanPersist() {
				result.Agents[agent.index].Code = 6
				result.Agents[agent.index].ConversationDisposition = DispositionDegraded
				if capture.State == CaptureUnsupported && !capture.Degraded {
					result.Agents[agent.index].Code = 0
					result.Agents[agent.index].ConversationDisposition = DispositionUnsupported
				}
				result.Agents[agent.index].Reason = string(capture.Reason)
			}
		}
		if agent.record.State == CaptureReady && agent.record.ExecutionEvidence != nil {
			agent.record.ExecutionEvidence.ConversationID = agent.record.Identity.ID
		}
	}
	return &created, nil
}

func plannedConversations(planned []plannedAgent) []ConversationRecord {
	records := make([]ConversationRecord, len(planned))
	for i := range planned {
		records[i] = planned[i].record
	}
	return records
}

func plannedAgentResults(results []AgentReconcileResult, planned []plannedAgent) []AgentReconcileResult {
	rows := make([]AgentReconcileResult, len(planned))
	for i, agent := range planned {
		rows[i] = results[agent.index]
	}
	return rows
}

func writeExecutionTickets(request ReconcileRequest, lease *Lease, planned []plannedAgent, amqPath, backend, profile string) error {
	return writeTicketsForAttemptMode(request, lease, planned, amqPath, backend, profile, nil, false)
}

func rearmExecutionTickets(request ReconcileRequest, lease *Lease, planned []plannedAgent, amqPath, backend, profile string) error {
	return writeTicketsForAttemptMode(request, lease, planned, amqPath, backend, profile, nil, true)
}

func writeTicketsForAttempt(request ReconcileRequest, lease *Lease, planned []plannedAgent, amqPath, backend, profile string, attempt *TmuxSeatAttempt) error {
	return writeTicketsForAttemptMode(request, lease, planned, amqPath, backend, profile, attempt, false)
}

func writeTicketsForAttemptMode(request ReconcileRequest, lease *Lease, planned []plannedAgent, amqPath, backend, profile string, attempt *TmuxSeatAttempt, rearm bool) error {
	written := make([]plannedAgent, 0, len(planned))
	for _, agent := range planned {
		_, priorErr := LoadExecutionTicket(request.Root, agent.plan.Handle)
		if priorErr != nil && !errors.Is(priorErr, os.ErrNotExist) {
			return errors.Join(priorErr, removeExecutionTickets(request.Root, lease, written))
		}
		created := errors.Is(priorErr, os.ErrNotExist)
		ticket, err := plannedExecutionTicket(request, agent, amqPath, backend, profile)
		if err != nil {
			return errors.Join(err, removeExecutionTickets(request.Root, lease, written))
		}
		ticket.RecoveryAttempt = attempt
		var writeErr error
		if rearm {
			writeErr = writeExecutionTicketMode(request.Root, lease, ticket, true, true)
		} else {
			writeErr = WriteExecutionTicket(request.Root, lease, ticket)
		}
		if writeErr != nil {
			if created {
				written = append(written, agent)
			}
			return errors.Join(fmt.Errorf("write execution ticket for %s: %w", agent.plan.Handle, writeErr), removeExecutionTickets(request.Root, lease, written))
		}
		if created {
			written = append(written, agent)
		}
	}
	return nil
}

func plannedExecutionTicket(request ReconcileRequest, agent plannedAgent, amqPath, backend, profile string) (ExecutionTicket, error) {
	provider, err := providerExecutable(agent.plan)
	if err != nil {
		return ExecutionTicket{}, fmt.Errorf("resolve provider executable for %s: %w", agent.plan.Handle, err)
	}
	ticketRequest := ExecutionTicketRequest{
		Handle: agent.plan.Handle, LaunchNonce: agent.plan.LaunchNonce,
		Mode: agent.plan.AdapterMode, Provider: agent.adapter.Name(), ProviderVersion: agent.providerVersion,
		ConversationID: agent.plan.ConversationID, PreSpawnAcquire: agent.plan.PreSpawnAcquire, TerminalOnlyReason: agent.plan.TerminalOnlyReason,
		ProjectRoot: request.ProjectRoot, SessionRoot: request.Root.Base(), Cwd: agent.plan.Cwd,
		ProviderExecutable: provider, AMQExecutable: amqPath,
		TargetArgv: agent.plan.Argv, DynamicArgv: agent.plan.DynamicArgv, TargetEnv: agent.plan.EnvOverlay,
		InitialInput: agent.plan.InitialInput, Execution: agent.plan.Execution,
		CallerContext: cloneCallerContext(request.CallerContext), Wrapper: cloneWrapper(agent.plan.Wrapper), Launch: agent.launch,
	}
	if declared, found := findDeclaredAgent(request.Config, agent.plan.Handle); found {
		ticketRequest.DeclaredInputs = declaredConversationInputs(declared.InitialInput, declared.ResumeInput)
	}
	if agent.plan.PreSpawnAcquire || agent.plan.AdapterMode == AdapterModeMint ||
		(agent.plan.AdapterMode == AdapterModeCapture && (agent.adapter.Name() == CodexProvider || agent.adapter.Name() == CursorProvider)) {
		ticketRequest.Backend, ticketRequest.Profile = backend, profile
	}
	ticket, err := NewExecutionTicket(ticketRequest)
	if err != nil {
		return ExecutionTicket{}, fmt.Errorf("build execution ticket for %s: %w", agent.plan.Handle, err)
	}
	if request.Config.RecoverExitedSeats {
		seedSeatExecution(&ticket)
	}
	ticket.RecoverExitedSeat = request.Config.RecoverExitedSeats && backend == LauncherTMux
	if request.joinLayout != "" && ticket.Backend == LauncherTMux {
		ticket.SeatLayoutNonce = request.joinLayout
	} else if request.joinLayout != "" && ticket.Backend == LauncherRex {
		ticket.RexSeat = &rexExecution{Layout: request.joinLayout}
	} else if request.joinLayout != "" && ticket.Backend == LauncherGhostty {
		ticket.GhosttySeat = &ghosttyExecution{Layout: request.joinLayout}
	}
	if approved := request.AuthorizedAMQ; approved != nil && (ticket.AMQExecutable != approved.Path || ticket.AMQExecutableIdentity != approved.Identity) {
		return ExecutionTicket{}, fmt.Errorf("build execution ticket for %s: authorized amq executable identity changed", agent.plan.Handle)
	}
	return ticket, nil
}

func resolveLaunchAMQExecutable(value, projectRoot string) (string, error) {
	if strings.TrimSpace(value) == "" {
		path, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("resolve current amq executable: %w", err)
		}
		value = path
	}
	path, err := exec.LookPath(value)
	if err != nil {
		return "", fmt.Errorf("resolve amq executable: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolve amq executable identity: %w", err)
	}
	if err := rejectProjectContained(projectRoot, path, resolved, AMQProjectContainedCode); err != nil {
		return "", err
	}
	return resolved, nil
}

// authorizedAMQUnchanged reports whether resolved is still the authorized AMQ
// executable. Without an authorization there is nothing to compare.
func authorizedAMQUnchanged(authorized *PreparedExecutable, resolved string) bool {
	if authorized == nil {
		return true
	}
	path, identity, err := canonicalFile(resolved)
	return err == nil && path == authorized.Path && identity == authorized.Identity
}

func removeExecutionTickets(root *fsq.DeliveryRoot, lease *Lease, planned []plannedAgent) error {
	var result error
	for _, agent := range planned {
		result = errors.Join(result, RemoveExecutionTicket(root, lease, agent.plan.Handle, agent.plan.LaunchNonce))
	}
	return result
}

// keepPromotedCapture returns the stored record instead of a pending one when
// the capture receiver already promoted the same launch generation, so a
// conversation write never demotes a captured identity.
func keepPromotedCapture(root *fsq.DeliveryRoot, pending ConversationRecord) (ConversationRecord, error) {
	if pending.State != CapturePending {
		return pending, nil
	}
	stored, err := LoadConversation(root, pending.Handle)
	if errors.Is(err, os.ErrNotExist) {
		return pending, nil
	}
	if err != nil {
		return pending, err
	}
	if (stored.State == CaptureReady || stored.PiSession != nil) && stored.LaunchNonce == pending.LaunchNonce {
		return stored, nil
	}
	return pending, nil
}

func commitRecoveredJournal(request ReconcileRequest, lease *Lease, journal LaunchJournal) error {
	for _, record := range journal.Conversations {
		if slices.Contains(journal.JoinKept, record.Handle) {
			continue
		}
		record, err := keepPromotedCapture(request.Root, record)
		if err != nil {
			return err
		}
		if err := WriteConversation(request.Root, lease, record); err != nil {
			return err
		}
	}
	if err := rememberLaunchRoot(request); err != nil {
		return err
	}
	return ClearJournal(request.Root, lease, journal)
}

func verifyAuthorizedParticipantIdentity(request ReconcileRequest, cfg ProjectAgentConfig) error {
	expected, ok := request.AuthorizedIdentities[cfg.Handle]
	if !ok {
		return nil
	}
	if expected.Executable != nil {
		if len(cfg.Command) == 0 {
			return fmt.Errorf("provider executable is missing")
		}
		actual, err := ResolveConsultedExecutable(cfg.Command[0])
		if err != nil {
			return fmt.Errorf("resolve provider executable: %w", err)
		}
		if actual.Requested != expected.Executable.Requested || actual.Consulted != expected.Executable.Consulted || !bytes.Equal(actual.Identity, expected.Executable.Identity) {
			return fmt.Errorf("provider executable identity changed")
		}
	}
	if expected.Wrapper != nil {
		if cfg.Wrapper == nil {
			return fmt.Errorf("wrapper was removed")
		}
		actual, err := ResolveConsultedExecutable(cfg.Wrapper.Executable)
		if err != nil {
			return fmt.Errorf("resolve wrapper executable: %w", err)
		}
		if actual.Requested != expected.Wrapper.Requested || actual.Consulted != expected.Wrapper.Consulted || !bytes.Equal(actual.Identity, expected.Wrapper.Identity) {
			return fmt.Errorf("wrapper executable identity changed")
		}
	} else if cfg.Wrapper != nil {
		return fmt.Errorf("wrapper was added")
	}
	cwd := cfg.Cwd
	if strings.TrimSpace(cwd) == "" {
		cwd = request.ProjectRoot
	} else if !filepath.IsAbs(cwd) {
		cwd = filepath.Join(request.ProjectRoot, cwd)
	}
	if expected.WorktreePath != "" {
		candidate, err := cfg.Worktree.PathIn(request.ProjectRoot)
		if err != nil {
			return err
		}
		if candidate != expected.WorktreePath {
			return worktreeError("worktree_state_changed", "worktree declaration changed")
		}
		cwd = expected.WorktreePath
		if expected.CwdIdentity == "" {
			// A planned creation has no directory identity yet. Apply rechecks
			// the path and creation commit before Git creates that exact cwd.
			return nil
		}
	}
	resolvedCwd, err := resolvedPath(cwd)
	if err != nil {
		return fmt.Errorf("resolve working directory: %w", err)
	}
	cwdIdentity, err := fsq.StableTreeIdentity(resolvedCwd)
	if err != nil {
		return fmt.Errorf("identify working directory: %w", err)
	}
	if expected.CwdIdentity != "" && cwdIdentity != expected.CwdIdentity {
		return fmt.Errorf("working directory identity changed")
	}
	return nil
}

func buildReconcilePlan(request ReconcileRequest, nonce string, result *ReconcileResult) ([]plannedAgent, error) {
	planned := make([]plannedAgent, 0, len(request.Config.Agents))
	nativeSelections := make(map[string]string)
	for _, cfg := range request.Config.Agents {
		item := AgentReconcileResult{Handle: cfg.Handle}
		if err := verifyAuthorizedParticipantIdentity(request, cfg); err != nil {
			if cfg.Worktree != nil {
				return nil, fmt.Errorf("agent %q: %w", cfg.Handle, err)
			}
			item.Code, item.ConversationDisposition, item.Reason = 6, DispositionActionRequired, "authorized_identity_changed"
			result.Agents = append(result.Agents, item)
			continue
		}
		adapter := request.Adapters[cfg.Adapter]
		if adapter == nil {
			item.ConversationDisposition, item.Reason = DispositionUnsupported, "adapter_not_registered"
			result.Agents = append(result.Agents, item)
			continue
		}
		if cfg.AdoptConversation != "" {
			key := adapter.Name() + "\x00" + cfg.AdoptConversation
			if other := nativeSelections[key]; other != "" {
				item.Code, item.ConversationDisposition, item.Reason = 6, DispositionActionRequired, NativeAdoptionOtherOwner
				result.Agents = append(result.Agents, item)
				continue
			}
			nativeSelections[key] = cfg.Handle
			if adapter.Name() != ClaudeProvider && adapter.Name() != PiProvider && adapter.Name() != AgyProvider {
				item.Code, item.ConversationDisposition, item.Reason = 6, DispositionActionRequired, NativeAdoptionUnsupported
				result.Agents = append(result.Agents, item)
				continue
			}
		}
		if err := ValidateExecutableContainment(cfg.Command[0], request.ProjectRoot, adapter.Name()); err != nil {
			item.Code, item.ConversationDisposition, item.Reason = 6, DispositionDegraded, err.Error()
			result.Agents = append(result.Agents, item)
			continue
		}
		if err := validateWrapperFileForProject(cfg.Wrapper, request.ProjectRoot); err != nil {
			item.Code, item.ConversationDisposition, item.Reason = 6, DispositionDegraded, err.Error()
			result.Agents = append(result.Agents, item)
			continue
		}
		if err := prepareSeatCompanion(adapter, request, cfg.Command); err != nil {
			item.Code, item.ConversationDisposition, item.Reason = 6, DispositionDegraded, err.Error()
			result.Agents = append(result.Agents, item)
			continue
		}
		capabilities := adapter.Capabilities(request.Context)
		if err := ValidateAdapterCapabilities(adapter, capabilities); err != nil {
			item.Code, item.ConversationDisposition, item.Reason = 1, DispositionDegraded, "invalid_adapter_capabilities"
			result.Agents = append(result.Agents, item)
			continue
		}
		if !capabilities.Available {
			item.ConversationDisposition, item.Reason = DispositionUnsupported, capabilities.Reason
			result.Agents = append(result.Agents, item)
			continue
		}
		cwd, plannedWorktree, resolveErr := resolveSeatWorkdir(request.Context, request.ProjectRoot, cfg.Cwd, cfg.Worktree)
		if resolveErr != nil {
			if workspace.ErrorCode(resolveErr) != "" {
				return nil, fmt.Errorf("agent %q: %w", cfg.Handle, resolveErr)
			}
			item.Code, item.ConversationDisposition, item.Reason = 6, DispositionDegraded, "working_directory_unavailable"
			result.Agents = append(result.Agents, item)
			continue
		}
		policy := cfg.ResumePolicy
		committedArgs, bypassArgs, partitionErr := PartitionStaticProviderArgs(capabilities.Provider, cfg.Command[1:])
		if partitionErr != nil {
			reason := "provider_arguments_changed"
			var approvalErr *piApprovalRequiresOperatorError
			if errors.As(partitionErr, &approvalErr) {
				reason = "pi_approval_requires_operator"
			}
			item.Code, item.ConversationDisposition, item.Reason = 6, DispositionActionRequired, reason
			item.DebugDetail = partitionErr.Error()
			result.Agents = append(result.Agents, item)
			continue
		}
		named := request.Config.EffectiveAgentNamed(cfg) && supportsManagedPlanNaming(adapter.Name())
		providerVersion := capabilities.ProviderVersion
		_, seatStatusPinned := request.seatStatusProviderVersions[cfg.Handle]
		if version, pinned := request.seatStatusProviderVersions[cfg.Handle]; pinned {
			providerVersion = version
		}
		base := PlanRequest{
			Handle: cfg.Handle, Session: request.Session, ProjectRoot: request.ProjectRoot, SessionRoot: request.Root.Base(),
			AMQExecutable: request.AMQPath, ProviderVersion: providerVersion, Cwd: cwd, Command: append([]string(nil), cfg.Command...),
			LaunchNonce: nonce, Named: named, ResumePolicy: policy, ApprovePi: request.ApprovePi, logDecisions: !request.DryRun,
			CommittedArgs: committedArgs, BypassArgs: bypassArgs, Worktree: cloneWorktreePlan(plannedWorktree),
			EnvOverlay: cfg.Env, AllowExternalCwd: request.AllowExternalCwd, InitialInput: cfg.InitialInput, ResumeInput: cfg.ResumeInput, Wrapper: cloneWrapper(cfg.Wrapper),
		}
		conversation, loadErr := LoadConversation(request.Root, cfg.Handle)
		hasConversation := loadErr == nil
		if loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) {
			item.Code, item.ConversationDisposition, item.Reason = 6, DispositionDegraded, "conversation_state_unreadable"
			result.Agents = append(result.Agents, item)
			continue
		}
		forceFresh := request.Fresh || policy == ResumeFresh || policy == ResumeDisabled
		if !forceFresh {
			if err := checkLegacyClaudeConversation(request.Root, conversation); err != nil {
				item.Code, item.ConversationDisposition, item.Reason = 6, DispositionActionRequired, err.Error()
				result.Agents = append(result.Agents, item)
				continue
			}
		}
		freshAllowed := capabilities.Fresh && (adapter.Mode() != AdapterModeCapture || capabilities.Capture)
		freshReason := capabilities.Reason
		if freshReason == "" {
			if !capabilities.Fresh {
				freshReason = "fresh_capability_unsupported"
			} else {
				freshReason = "capture_capability_unsupported"
			}
		}
		resumeReason := capabilities.Reason
		if resumeReason == "" {
			resumeReason = "resume_capability_unsupported"
		}
		disposition := DispositionFresh
		if policy == ResumeDisabled {
			disposition = DispositionDisabled
		}
		var agentPlan AgentPlan
		var err error
		adopted := false
		unrelatedFreshSeat := request.Fresh && request.FreshReplaceHandle != "" && request.FreshReplaceHandle != cfg.Handle
		consumedAdoption := cfg.AdoptConversation != "" && hasConversation && conversation.State == CaptureReady &&
			conversation.Identity == (ConversationIdentity{Provider: adapter.Name(), ID: cfg.AdoptConversation})
		capabilityRefusal := ""
		planReason := ""
		if cfg.AdoptConversation != "" && forceFresh && !unrelatedFreshSeat && (!consumedAdoption || !request.RetainedConversationCarrier) {
			item.Code, item.ConversationDisposition, item.Reason = 6, DispositionActionRequired, "adoption_fresh_conflict"
			result.Remedy = freshNativeDeclarationRemedy(cfg.Handle, conversation, ConversationIdentity{Provider: adapter.Name(), ID: cfg.AdoptConversation})
			result.Agents = append(result.Agents, item)
			continue
		}
		if cfg.AdoptConversation != "" && !consumedAdoption && !unrelatedFreshSeat {
			if !capabilities.Resume {
				err, capabilityRefusal = errors.New(resumeReason), resumeReason
			} else {
				agentPlan, err = planAdoptedNativeConversation(request.Context, request.Root, adapter, base, cfg.AdoptConversation, capabilities.ProviderVersion, request.NativeConversationInspectors)
				if err == nil {
					disposition, adopted = DispositionResumed, true
				}
			}
		} else if request.ResumeOnly && !forceFresh && !hasConversation {
			item.Code, item.ConversationDisposition, item.Reason = 6, DispositionActionRequired, ReasonNoSavedConversation
			result.Agents = append(result.Agents, item)
			continue
		} else if !forceFresh && hasConversation && conversation.PiSession != nil {
			capabilityRefusal = conversation.piSessionRemedy("--fresh")
			err = errors.New(capabilityRefusal)
		} else if request.ResumeOnly && !forceFresh {
			if conversation.State == CaptureReady {
				if !capabilities.Resume {
					err, capabilityRefusal = errors.New(resumeReason), resumeReason
				} else {
					agentPlan, err = planResume(adapter, request.Root, base, conversation)
					if err == nil {
						disposition = DispositionResumed
					}
				}
			} else {
				err = fmt.Errorf("conversation identity is %s", conversation.State)
			}
		} else if !forceFresh && hasConversation && conversation.State == CaptureReady {
			if !capabilities.Resume {
				err, capabilityRefusal = errors.New(resumeReason), resumeReason
			} else {
				agentPlan, err = planResume(adapter, request.Root, base, conversation)
				if err == nil {
					disposition = DispositionResumed
				}
			}
		} else if !forceFresh && hasConversation && conversation.State == CapturePending && adapter.Mode() == AdapterModeMint {
			if !freshAllowed {
				err, capabilityRefusal = errors.New(freshReason), freshReason
			} else {
				agentPlan, err = adapter.PlanFresh(base)
				disposition, planReason = DispositionFresh, ReasonPriorLaunchNotExecuted
			}
		} else if !forceFresh && hasConversation {
			err = fmt.Errorf("conversation identity is %s", conversation.State)
		}
		if errors.Is(err, errResumeInputInvalid) {
			item.Code, item.ConversationDisposition, item.Reason = 6, DispositionActionRequired, ReasonResumeInputInvalid
			result.Agents = append(result.Agents, item)
			continue
		}
		if err != nil && cfg.AdoptConversation != "" && !consumedAdoption {
			reason := nativeAdoptionReason(err)
			if capabilityRefusal != "" {
				reason = capabilityRefusal
			}
			item.Code, item.ConversationDisposition, item.Reason = 6, DispositionActionRequired, reason
			item.DebugDetail = err.Error()
			if item.Reason == NativeAdoptionTargetOccupied {
				result.Remedy = nativeAdoptionCause(err)
			}
			result.Agents = append(result.Agents, item)
			continue
		}
		if errors.Is(err, ErrCodexConversationProvenance) {
			capabilityRefusal = err.Error()
		}
		if err != nil && !forceFresh {
			if !request.AllowFreshFallback {
				if capabilityRefusal != "" {
					item.Code, item.ConversationDisposition, item.Reason = 6, DispositionActionRequired, capabilityRefusal
					result.Agents = append(result.Agents, item)
					continue
				}
				item.Code, item.ConversationDisposition, item.Reason = 6, DispositionDegraded, ReasonStaleConversation
				result.Agents = append(result.Agents, item)
				continue
			}
			base.ResumePolicy = ResumeFresh
			if !freshAllowed {
				err, capabilityRefusal = errors.New(freshReason), freshReason
			} else {
				capabilityRefusal = ""
				agentPlan, err = adapter.PlanFresh(base)
				disposition = DispositionFreshAfterStale
			}
		} else if (forceFresh || !hasConversation) && !adopted {
			if request.Fresh {
				base.ResumePolicy = ResumeFresh
			}
			if !freshAllowed {
				err, capabilityRefusal = errors.New(freshReason), freshReason
			} else {
				agentPlan, err = adapter.PlanFresh(base)
			}
		}
		if err != nil {
			if errors.Is(err, errResumeInputInvalid) {
				item.Code, item.ConversationDisposition, item.Reason = 6, DispositionActionRequired, ReasonResumeInputInvalid
				result.Agents = append(result.Agents, item)
				continue
			}
			if capabilityRefusal != "" {
				item.Code, item.ConversationDisposition, item.Reason = 6, DispositionActionRequired, capabilityRefusal
				result.Agents = append(result.Agents, item)
				continue
			}
			item.Code, item.ConversationDisposition, item.Reason = 6, DispositionDegraded, err.Error()
			result.Agents = append(result.Agents, item)
			continue
		}
		if err := ValidateAdapterPlan(adapter, agentPlan); err != nil {
			item.Code, item.ConversationDisposition, item.Reason = 6, DispositionDegraded, err.Error()
			result.Agents = append(result.Agents, item)
			continue
		}
		agentPlan, err = applyWrapper(agentPlan, cfg.Wrapper)
		if err != nil {
			item.Code, item.ConversationDisposition, item.Reason = 6, DispositionDegraded, err.Error()
			result.Agents = append(result.Agents, item)
			continue
		}
		if claude, ok := adapter.(*ClaudeAdapter); ok && seatStatusPinned {
			agentPlan.SeatStatusWarning = claude.warnLiveSeatStatusVersion(base, agentPlan.SeatStatusWarning, capabilities.ProviderVersion)
		}
		agentPlan.Provider = adapter.Name()
		execution := request.ExecutionOptions[cfg.Handle]
		execution.Named = named && disposition != DispositionResumed
		agentPlan.Execution = clonePrepareExecutionOptions(&execution)
		agentPlan.Worktree = cloneWorktreePlan(plannedWorktree)
		item.ConversationDisposition, item.Reason = disposition, planReason
		item.TerminalOnlyReason, item.ApprovalReviewer = agentPlan.TerminalOnlyReason, agentPlan.ApprovalReviewer
		item.Warning = agentPlan.SeatStatusWarning
		result.Agents = append(result.Agents, item)
		launch := launchFactsForDeclaration(cfg)
		record := ConversationRecord{
			Version: ConversationVersion, Handle: cfg.Handle, State: CapturePending,
			ProviderVersion: capabilities.ProviderVersion, LaunchNonce: nonce,
		}
		if disposition == DispositionResumed && !adopted {
			record = conversation
		}
		planned = append(planned, plannedAgent{
			plan: agentPlan, launch: launch, record: record, write: adopted || disposition != DispositionResumed, adopted: adopted,
			index: len(result.Agents) - 1, adapter: adapter, providerVersion: capabilities.ProviderVersion,
		})
	}
	return planned, nil
}

// companionAdapter is an adapter whose plan runs a companion executable
// around its provider. Reconcile validates the companion against the
// project before any capability probe executes it.
type companionAdapter interface {
	prepareCompanion(projectRoot, amqExecutable string) error
}

// seatCommandPreparer is an adapter whose capability probe targets the
// configured seat invocation (for example an OpenCode wrapper prefix).
type seatCommandPreparer interface {
	prepareSeatCommand(command []string)
}

func prepareSeatCompanion(adapter HarnessAdapter, request ReconcileRequest, command []string) error {
	if err := prepareCompanion(adapter, request); err != nil {
		return err
	}
	if preparer, ok := adapter.(seatCommandPreparer); ok {
		preparer.prepareSeatCommand(command)
	}
	return nil
}

func prepareCompanion(adapter HarnessAdapter, request ReconcileRequest) error {
	companion, ok := adapter.(companionAdapter)
	if !ok {
		return nil
	}
	return companion.prepareCompanion(request.ProjectRoot, request.AMQPath)
}

// inboxConsumer is an adapter whose seat consumes its own inbox. Launch runs
// it with wake disabled, with the adapter's audit reason.
type inboxConsumer interface {
	inboxReason() string
}

// withAdapterExecution returns options with wake disabled for every seat of
// an inbox-consuming adapter. The plan, the journal check and the trust
// digest then all see the same policy. options is not modified.
func withAdapterExecution(cfg ProjectConfig, adapters map[string]HarnessAdapter, options map[string]PrepareExecutionOptions) map[string]PrepareExecutionOptions {
	var out map[string]PrepareExecutionOptions
	for _, agent := range cfg.Agents {
		consumer, ok := adapters[agent.Adapter].(inboxConsumer)
		if !ok {
			continue
		}
		if out == nil {
			out = make(map[string]PrepareExecutionOptions, len(options)+1)
			for handle, value := range options {
				out[handle] = value
			}
		}
		policy := out[agent.Handle]
		policy.WakeMode, policy.AuditReason, policy.RequireWake = "disabled", consumer.inboxReason(), false
		policy.InjectorMode, policy.InjectorVia, policy.InjectorArgs = "", "", nil
		out[agent.Handle] = policy
	}
	if out == nil {
		return options
	}
	return out
}

func ensurePlanTrust(request ReconcileRequest, plan Plan, trust planTrust) (bool, string, error) {
	if request.TrustStore == nil {
		return false, "", nil
	}
	_, trusted, err := request.TrustStore.loadForDigests(trust.current, trust.exact)
	if err != nil {
		return false, "trust_state_unreadable", err
	}
	if trusted {
		return true, "", nil
	}
	if request.ConfirmTrust == nil {
		return false, "", nil
	}
	confirmed, err := request.ConfirmTrust(plan, trust.current)
	if err != nil {
		return false, "trust_confirmation_unavailable", err
	}
	if !confirmed {
		return false, "", nil
	}
	var facts *TrustFacts
	if request.TrustDeclaration {
		facts = declarationTrustFacts(request.Config)
	}
	return true, "trust_state_unreadable", request.TrustStore.ReplaceWithFacts(TrustRecord{SemanticDigest: trust.current}, facts)
}

func chooseReconcileBackend(request *ReconcileRequest, lease *Lease, planned []plannedAgent, binding BindingRecord, hasBinding, foreignJournal, attachSafe bool, result *ReconcileResult, outcomeReported *bool) (string, Backend, DetectResult, bool, error) {
	requested := strings.TrimSpace(request.Launcher)
	if requested == "" {
		requested = LauncherAuto
	}
	selected := requested
	if requested == LauncherAuto && hasBinding {
		selected = binding.Backend
	}
	if selected == LauncherAuto {
		preferred, _, _, ok, err := selectPreferredBackend(*request)
		if err != nil {
			return "", nil, DetectResult{}, false, err
		}
		if !ok {
			result.Outcome, result.Reason = OutcomeActionRequired, "launcher_not_available"
			return "", nil, DetectResult{}, false, nil
		}
		selected = preferred
	}
	backend := request.Backends[selected]
	if backend == nil {
		result.Outcome, result.Reason = OutcomeActionRequired, "launcher_not_available"
		return selected, nil, DetectResult{}, false, nil
	}
	detect := backend.Detect()
	if err := detect.Validate(); err != nil {
		return selected, nil, detect, false, err
	}
	if !detect.Available {
		savedLauncher := ""
		if hasBinding {
			savedLauncher = binding.Backend
		}
		refuseLauncherNotAvailable(result, *request, selected, detect, savedLauncher)
		return selected, backend, detect, false, nil
	}
	if !hasBinding {
		return selected, backend, detect, !refuseSecondTeam(request.Root, nil, planned, false, true, result), nil
	}
	boundBackend := request.Backends[binding.Backend]
	if boundBackend == nil {
		result.Outcome, result.Reason = OutcomeActionRequired, "bound_launcher_not_available"
		return selected, backend, detect, false, nil
	}
	boundDetect := boundBackend.Detect()
	if err := boundDetect.Validate(); err != nil {
		return selected, backend, detect, false, err
	}
	// The binding and an explicit request identity are checked independently
	// against the current host evidence. A mismatched explicit request is
	// refused even when the binding matches this machine.
	currentHost := boundDetect.hostIdentity()
	bindingIdentity := compareHostIdentity(binding.HostIdentity, currentHost)
	bindingForeign := bindingIdentity != identityMatch
	requestForeign := request.HostIdentity != "" && compareHostIdentity(request.HostIdentity, currentHost) != identityMatch
	foreign := bindingForeign || requestForeign
	if request.RebootGeneration != "" && (foreign || !boundDetect.Available || boundDetect.InstanceIdentity != binding.InstanceIdentity || boundDetect.Profile.Identity() != binding.Profile) {
		result.Outcome, result.Reason = OutcomeActionRequired, "backend_identity_changed"
		return selected, backend, detect, false, nil
	}
	if boundDetect.InstanceIdentity != "" && binding.InstanceIdentity != boundDetect.InstanceIdentity {
		if !foreign {
			adopted, evidence, err := adoptRestartedLayout(*request, lease, boundBackend, boundDetect, binding, selected)
			if err != nil {
				return selected, backend, detect, false, err
			}
			if adopted != nil {
				binding = *adopted
			}
			result.Evidence = evidence
		}
	}
	if foreign || boundDetect.InstanceIdentity != "" && binding.InstanceIdentity != boundDetect.InstanceIdentity {
		foreignJournalCreate := foreignJournal && bindingIdentity == identityForeign && compareHostIdentity(request.HostIdentity, currentHost) == identityMatch
		if refuseSecondTeam(request.Root, &binding, planned, foreign, foreignJournalCreate, result) {
			return selected, backend, detect, false, nil
		}
		if foreignJournalCreate {
			// The moved whole-layout record is history. Do not inspect or close
			// resources that belong to the former host. Create a local generation.
			return selected, backend, detect, true, nil
		}
		unprovenEvidence := unprovenRebindEvidence(request.Root, &binding, planned, foreign)
		if !request.Rebind || request.ConfirmRebind == nil {
			result.Outcome, result.Reason = OutcomeActionRequired, "foreign_binding"
			result.Remedy = foreignBindingRemedy(request.Session, binding, boundDetect.hostIdentityOr(request.HostIdentity), boundDetect.InstanceIdentity, selected, request.Rebind)
			// Name whichever identity actually differs; when only the instance
			// differs the host identities match, so report those, not "X vs X".
			recorded, current := binding.HostIdentity, currentHost.identity()
			if requestForeign && !bindingForeign {
				recorded, current = request.HostIdentity, currentHost.identity()
			}
			result.Evidence = withHostIdentityEvidence(result.Evidence, recorded, current)
			result.Evidence = withAdditionalEvidence(result.Evidence, unprovenEvidence)
			return selected, backend, detect, false, nil
		}
		disposition, confirmed, err := request.ConfirmRebind(binding, true, unprovenEvidence)
		if err != nil {
			return selected, backend, detect, false, err
		}
		if !confirmed || disposition != RebindLeave {
			result.Outcome = OutcomeActionRequired
			if unprovenEvidence != "" {
				result.AggregateCode, result.Reason = 6, "seat_live_or_unverified"
				result.Evidence = withAdditionalEvidence(result.Evidence, unprovenEvidence)
				result.Remedy = foreignBindingRemedy(request.Session, binding, boundDetect.hostIdentityOr(request.HostIdentity), boundDetect.InstanceIdentity, selected, request.Rebind)
				markPlannedAgents(result, planned, 6, result.Reason)
			} else {
				result.Reason = "foreign_rebind_requires_leave"
			}
			return selected, backend, detect, false, nil
		}
		return selected, backend, detect, true, nil
	}
	// A seat transaction can install its intent between planning and lease acquisition.
	// Preserve that intent even if the window disappeared during the handoff.
	if request.Config.RecoverExitedSeats && binding.Backend == LauncherGhostty {
		journal, exists, err := loadOptionalJournal(request.Root)
		if err != nil || exists && journal.GhosttySeat != nil {
			result.Outcome, result.Reason = OutcomeActionRequired, "launch_journal_changed"
			if err != nil {
				result.Evidence = err.Error()
			} else {
				result.Remedy = journal.ghosttyRecoveryRemedy()
			}
			return selected, backend, detect, false, nil
		}
	}
	inspection, err := boundBackend.Inspect(InspectRequest{Binding: binding, Root: request.Root})
	if err != nil {
		return selected, backend, detect, false, err
	}
	if request.RecoveryGeneration != "" && inspection.Status == InspectAbsent {
		result.Outcome, result.AggregateCode, result.Reason = OutcomeActionRequired, 6, "layout_changed"
		return selected, backend, detect, false, nil
	}
	if request.RebootGeneration != "" && (inspection.ActionRequired || inspection.Status != InspectAbsent) {
		result.Outcome, result.Reason = OutcomeActionRequired, "layout_changed"
		return selected, backend, detect, false, nil
	}
	switch inspection.Status {
	case InspectUnknown:
		result.Outcome, result.Reason = OutcomeActionRequired, "inspect_unknown"
		result.Evidence = inspection.Evidence
		if binding.Backend == selected && refuseEndedLayout(*request, backend, planned, binding, inspection, result) {
			*outcomeReported = true
			return selected, backend, detect, false, nil
		}
		if binding.Backend == LauncherTMux {
			result.Remedy = unknownTmuxRemedy(binding, inspection.Evidence)
		}
		if inspection.Evidence == ghosttyHiddenEvidence {
			result.Remedy = ghosttyHiddenRemedy
		}
		if inspection.ghosttyTabMissing {
			result.Remedy = ghosttyMissingTabRemedy(request.ProjectRoot, request.Session)
		}
		if boundBackend.Detect().Profile.Backend == LauncherGhostty && len(inspection.MissingSeats) > 0 {
			result.Remedy = ghosttyMissingSeatRemedy(inspection.MissingSeats, request.ProjectRoot, request.Session)
		}
		if request.Config.RecoverExitedSeats && binding.Backend == LauncherGhostty && len(inspection.ghosttyUnbound) > 0 {
			window, _, _ := parseGhosttyWindowResource(binding)
			result.Remedy = fmt.Sprintf("inspect unbound terminal(s) %s in Ghostty window %s for a partial split before retrying amq launch", strings.Join(inspection.ghosttyUnbound, ", "), window)
		}
		if r, ok := backend.(BackendSeatRecoverer); ok && r.recoverBoundSeats(seatRecovery{
			request: *request, lease: lease, planned: planned, binding: binding,
			detect: detect, selected: selected, attachSafe: attachSafe, inspection: inspection, result: result,
		}) {
			*outcomeReported = true
		}
		return selected, backend, detect, false, nil
	case InspectPresent:
		if r, ok := backend.(BackendSeatRecoverer); ok && r.recoverBoundSeats(seatRecovery{
			request: *request, lease: lease, planned: planned, binding: binding,
			detect: detect, selected: selected, attachSafe: attachSafe, inspection: inspection, result: result,
		}) {
			*outcomeReported = true
			return selected, backend, detect, false, nil
		}
		if request.RecoveryGeneration != "" {
			markPlannedAgents(result, planned, 6, RebootReasonSeatRecoveryUnavailable)
			for _, agent := range planned {
				result.Agents[agent.index].ConversationDisposition = DispositionActionRequired
			}
			result.Outcome, result.AggregateCode, result.Reason = OutcomeActionRequired, 6, RebootReasonSeatRecoveryUnavailable
			if result.Remedy == "" {
				result.Remedy = SeatRecoveryUnavailableRemedy(request.Session)
			}
			return selected, backend, detect, false, nil
		}
		if binding.Backend == selected && binding.Profile == detect.Profile.Identity() {
			if refuseEndedLayout(*request, backend, planned, binding, inspection, result) {
				*outcomeReported = true
				return selected, backend, detect, false, nil
			}
			if !attachSafe || layoutLacksPlannedSeat(result, planned, binding) {
				result.Outcome, result.Reason = OutcomeActionRequired, "binding_present_without_resumable_conversation"
				var handles []string
				for _, agent := range result.Agents {
					if agent.ConversationDisposition == DispositionFreshAfterStale {
						handles = append(handles, agent.Handle)
					}
				}
				if len(handles) > 0 {
					result.Remedy = noSavedConversationRemedy(handles, request.ProjectRoot, request.Session, selected)
				} else {
					result.Remedy = liveJoinRemedy(*request, binding)
				}
				return selected, backend, detect, false, nil
			}
			focuser, ok := backend.(BackendFocuser)
			if !ok || !detect.Profile.Has(CapFocus) {
				result.Outcome, result.Reason = OutcomeActionRequired, "bound_launcher_cannot_focus"
				return selected, backend, detect, false, nil
			}
			*outcomeReported = true
			focused, err := focuser.Focus(FocusRequest{Binding: binding, Root: request.Root, ProjectRoot: request.ProjectRoot, Session: request.Session, Interactive: request.Interactive, ITermTab: request.ITermTab})
			if err != nil {
				markPlannedAgents(result, planned, 6, "backend_reconciliation_failed")
				result.Outcome, result.AggregateCode, result.Reason = OutcomeActionRequired, 6, err.Error()
				return selected, backend, detect, false, nil
			}
			if focused.Outcome != OutcomeAttached {
				result.Outcome, result.Reason, result.Detail = OutcomeActionRequired, "bound_resource_not_focused", focused.Reason
				return selected, backend, detect, false, nil
			}
			result.Backend, result.Outcome, result.AggregateCode = selected, OutcomeAttached, 0
			setAgentTerminals(result, binding)
			result.Evidence = focused.Evidence
			return selected, backend, detect, false, nil
		}
		if !request.Rebind || request.ConfirmRebind == nil {
			result.Outcome, result.Reason = OutcomeActionRequired, "present_binding_incompatible"
			return selected, backend, detect, false, nil
		}
		// Resolve the launcher once, before close. In particular, do not probe a
		// current_window launcher again after its old layout has closed.
		placement, placementErr := admitCreatePlacement(*request, selected, backend)
		if placementErr != nil {
			markPlannedAgents(result, planned, 6, PlacementUnsupportedReason)
			result.Outcome, result.AggregateCode, result.Reason = OutcomeActionRequired, 6, PlacementUnsupportedReason
			result.Backend, result.Detail = selected, placementErr.Error()
			return selected, backend, detect, false, nil
		}
		request.Placement = placement
		disposition, confirmed, err := request.ConfirmRebind(binding, false, unprovenRebindEvidence(request.Root, &binding, planned, false))
		if err != nil {
			return selected, backend, detect, false, err
		}
		if !confirmed || (disposition != RebindClose && disposition != RebindLeave) {
			result.Outcome, result.Reason = OutcomeActionRequired, "rebind_not_confirmed"
			return selected, backend, detect, false, nil
		}
		// Leaving keeps the old team, so a live one refuses. Closing ends it.
		if disposition == RebindLeave && refuseLeavingLiveTeam(request.Root, &binding, planned, result) {
			return selected, backend, detect, false, nil
		}
		if disposition == RebindClose {
			if placement != nil {
				if err := rebindCloseLauncherRefusal(*placement, binding, selected); err != nil {
					markPlannedAgents(result, planned, 6, PlacementUnsupportedReason)
					result.Outcome, result.AggregateCode, result.Reason = OutcomeActionRequired, 6, PlacementUnsupportedReason
					result.Backend, result.Detail = selected, err.Error()
					return selected, backend, detect, false, nil
				}
			}
			*outcomeReported = true
			closed, err := boundBackend.Close(CloseRequest{Binding: binding, Root: request.Root})
			result.Close = &closed
			if err != nil {
				markPlannedAgents(result, planned, 6, "backend_reconciliation_failed")
				result.Outcome, result.AggregateCode, result.Reason = OutcomeActionRequired, 6, err.Error()
				return selected, backend, detect, false, nil
			}
			if closed.Outcome != OutcomeClosed {
				result.Outcome, result.AggregateCode, result.Reason, result.Detail = OutcomeActionRequired, 6, "bound_resource_not_closed", closed.Reason
				return selected, backend, detect, false, nil
			}
		}
		return selected, backend, detect, true, nil
	case InspectAbsent:
		if refuseSecondTeam(request.Root, &binding, planned, false, true, result) {
			return selected, backend, detect, false, nil
		}
		if requested == LauncherAuto {
			preferredName, preferredBackend, preferredDetect, ok, err := selectPreferredBackend(*request)
			if err != nil {
				return selected, backend, detect, false, err
			}
			if !ok {
				result.Outcome, result.Reason = OutcomeActionRequired, "launcher_not_available"
				return selected, backend, detect, false, nil
			}
			selected, backend, detect = preferredName, preferredBackend, preferredDetect
		}
		if requested != LauncherAuto && binding.Backend != selected && !request.Rebind {
			result.Outcome, result.Reason = OutcomeActionRequired, "explicit_rebind_required"
			return selected, backend, detect, false, nil
		}
		if binding.Backend != selected && request.Rebind {
			if request.ConfirmRebind == nil {
				result.Outcome, result.Reason = OutcomeActionRequired, "rebind_confirmation_required"
				return selected, backend, detect, false, nil
			}
			disposition, confirmed, err := request.ConfirmRebind(binding, false, "")
			if err != nil {
				return selected, backend, detect, false, err
			}
			if !confirmed || (disposition != RebindClose && disposition != RebindLeave) {
				result.Outcome, result.Reason = OutcomeActionRequired, "rebind_not_confirmed"
				return selected, backend, detect, false, nil
			}
		}
		return selected, backend, detect, true, nil
	default:
		return selected, backend, detect, false, fmt.Errorf("backend returned invalid Inspect status %q", inspection.Status)
	}
}

// adoptRestartedLayout moves a binding whose host is this one and whose
// instance identity alone differs to the current generation when its backend
// answers that it is the same layout after a restart, every seat can come back
// by the records, and every recorded exec is proven gone. It writes the
// binding under the lease; the launch then recovers every seat. Without the
// write it returns why, and the binding stays foreign.
func adoptRestartedLayout(request ReconcileRequest, lease *Lease, bound Backend, boundDetect DetectResult, binding BindingRecord, selected string) (*BindingRecord, string, error) {
	adopter, ok := bound.(BackendRestartAdopter)
	if !ok || !request.Config.RecoverExitedSeats || request.Rebind || request.HeldLease != nil || lease == nil ||
		selected != binding.Backend || !boundDetect.Available || boundDetect.Profile.Identity() != binding.Profile {
		return nil, "", nil
	}
	adopted, why, same := adopter.sameLayoutAfterRestart(request, binding, boundDetect.InstanceIdentity)
	if !same {
		return nil, "not the same layout after a restart: " + why, nil
	}
	moved := adopted
	moved.InstanceIdentity, moved.Resources = binding.InstanceIdentity, binding.Resources
	if adopted.InstanceIdentity != boundDetect.InstanceIdentity || !reflect.DeepEqual(moved, binding) {
		return nil, "", fmt.Errorf("%s adoption changed more than the binding's generation and resources", binding.Backend)
	}
	var seats, declared, problems []string
	for _, resource := range binding.Resources.Resources {
		if resource.Agent != "" {
			seats = append(seats, resource.Agent)
		}
	}
	for _, cfg := range request.Config.Agents {
		declared = append(declared, cfg.Handle)
	}
	if !sameStringSet(seats, declared) {
		problems = append(problems, "the bound seats differ from the declared seats")
	}
	for _, handle := range seats {
		ticket, err := LoadExecutionTicket(request.Root, handle)
		if err != nil {
			problems = append(problems, fmt.Sprintf("seat %s: no readable execution ticket", handle))
			continue
		}
		if reason, _ := rexStoredSeatRefusal(request, handle, binding.Profile, ticket); reason != "" {
			problems = append(problems, fmt.Sprintf("seat %s: %s", handle, reason))
		}
		if !ResumeProofSupported(ticket) {
			problems = append(problems, fmt.Sprintf("seat %s: runtime conversation evidence unavailable for %s", handle, ticket.Provider))
		}
		if record, err := LoadConversation(request.Root, handle); err != nil || record.State != CaptureReady {
			problems = append(problems, fmt.Sprintf("seat %s: no saved conversation", handle))
		} else if !ticketConversationMatches(ticket, record) {
			problems = append(problems, fmt.Sprintf("seat %s: saved conversation differs from the authorized resume", handle))
		}
	}
	if len(problems) > 0 {
		return nil, "a seat cannot come back after the restart: " + strings.Join(problems, "; "), nil
	}
	for _, handle := range seats {
		ticket, err := LoadExecutionTicket(request.Root, handle)
		if err != nil {
			return nil, "", err
		}
		holder := ticket.SeatExecHolder()
		if holder == nil {
			problems = append(problems, fmt.Sprintf("seat %s: no recorded exec", handle))
		} else if state, _ := InspectHolder(*holder); state != LeaseStale {
			problems = append(problems, fmt.Sprintf("seat %s: recorded exec %d is not proven stale", handle, holder.PID))
		}
	}
	if len(problems) > 0 {
		return nil, "a seat's process outlived the restart: " + strings.Join(problems, "; "), nil
	}
	// A journal written after this launch planned is an unfinished launch or
	// seat recovery; the binding is not written while it is present.
	journal, present, err := loadOptionalJournal(request.Root)
	if err != nil {
		return nil, "the launch journal does not read (" + err.Error() + "); nothing was adopted", nil
	}
	if present {
		pending := fmt.Sprintf("a %s launch journal for generation %s is present", journal.Backend, journal.LaunchNonce)
		if journal.RexSeat != nil {
			pending += " for the recovery of seat " + journal.RexSeat.Handle
		}
		return nil, pending + "; nothing was adopted. Run amq launch again to settle it, or inspect it with amq cleanup --launch-journal --root " +
			shellQuote(request.Root.Base()) + " --dry-run", nil
	}
	// Adoption has proven the adopter changed only instance/resources. Heal a
	// legacy host-name binding to the verified current machine identity on the
	// write, preserving generation and resources, so the persisted baseline the
	// recovery loads is already machine-keyed.
	if boundDetect.HostIdentity != "" {
		adopted.HostIdentity = boundDetect.HostIdentity
	}
	if err := WriteBinding(request.Root, lease, adopted); err != nil {
		return nil, "", err
	}
	if err := callCrashHook(request.CrashHook, "binding_adopted"); err != nil {
		return nil, "", err
	}
	return &adopted, "", nil
}

func selectPreferredBackend(request ReconcileRequest) (string, Backend, DetectResult, bool, error) {
	for _, name := range prependInsideSurfacePreference(request.Preferences) {
		backend := request.Backends[name]
		if backend == nil {
			continue
		}
		detect := backend.Detect()
		if err := detect.Validate(); err != nil {
			return name, backend, detect, false, err
		}
		if detect.Available {
			return name, backend, detect, true, nil
		}
	}
	return "", nil, DetectResult{}, false, nil
}

func refuseLauncherNotAvailable(result *ReconcileResult, request ReconcileRequest, launcher string, detect DetectResult, savedLauncher string) {
	result.Outcome, result.Reason = OutcomeActionRequired, "launcher_not_available"
	result.Evidence = launcher + ": " + launcherDetectionReason(detect)
	result.Remedy = launcherNotAvailableRemedy(request, launcher, savedLauncher)
}

func launcherDetectionReason(detect DetectResult) string {
	reasons := make([]string, 0, len(detect.Degradations))
	seen := make(map[string]bool)
	for _, degradation := range detect.Degradations {
		if degradation.Reason == "" || seen[degradation.Reason] {
			continue
		}
		seen[degradation.Reason] = true
		reasons = append(reasons, degradation.Reason)
	}
	if len(reasons) == 0 {
		return "not available on this host"
	}
	return strings.Join(reasons, "; ")
}

func launcherNotAvailableRemedy(request ReconcileRequest, launcher, savedLauncher string) string {
	remedy := "Correct the reason shown for " + launcher + " and run the command again"
	if savedLauncher == launcher && savedLauncher != "" {
		return remedy + "."
	}
	retry := "amq launch --session " + shellQuote(request.Session)
	if savedLauncher != "" {
		return remedy + ", or run " + retry + " without --launcher to use the saved launcher " + savedLauncher + "."
	}
	if _, err := admitCreatePlacement(request, LauncherCommands, request.Backends[LauncherCommands]); err != nil {
		return remedy + "."
	}
	return remedy + ", or run " + retry + " --launcher commands to print the commands that start the team."
}

func loadOptionalBinding(root *fsq.DeliveryRoot) (BindingRecord, bool, error) {
	record, err := LoadBinding(root)
	if errors.Is(err, os.ErrNotExist) {
		return BindingRecord{}, false, nil
	}
	return record, err == nil, err
}

type seatRecoveryError struct {
	handle, reason string
	detail         error
}

func (e *seatRecoveryError) Error() string { return fmt.Sprintf("seat %s: %s", e.handle, e.reason) }
func seatRefusal(handle, reason string, detail error) error {
	return &seatRecoveryError{handle, reason, detail}
}

func markUnattemptedPlannedAgents(result *ReconcileResult, planned []plannedAgent) {
	for _, agent := range planned {
		row := &result.Agents[agent.index]
		if row.ConversationDisposition != DispositionDisabled && row.ConversationDisposition != DispositionUnsupported {
			row.ConversationDisposition = DispositionNotAttempted
		}
	}
}

func markSeatRefusalRows(result *ReconcileResult, refusal *seatRecoveryError) {
	for i := range result.Agents {
		row := &result.Agents[i]
		if row.RecoveredPane == "" && (row.ConversationDisposition == DispositionResumed ||
			row.ConversationDisposition == DispositionFresh || row.ConversationDisposition == DispositionFreshAfterStale) {
			row.ConversationDisposition = DispositionNotAttempted
		}
		if refusal != nil && row.Handle == refusal.handle {
			row.Code, row.Reason = 6, refusal.reason
			if row.RecoveredPane == "" {
				row.ConversationDisposition = DispositionActionRequired
			}
			if refusal.detail != nil {
				row.DebugDetail = refusal.detail.Error()
			}
		}
	}
}

func markPlannedAgents(result *ReconcileResult, planned []plannedAgent, code int, reason string) {
	for _, agent := range planned {
		result.Agents[agent.index].Code = code
		result.Agents[agent.index].Reason = reason
	}
}

func aggregateReconcileCode(agents []AgentReconcileResult) int {
	best := 0
	for _, agent := range agents {
		code := agent.Code
		if agent.ConversationDisposition == DispositionDisabled || agent.ConversationDisposition == DispositionUnsupported || agent.ConversationDisposition == DispositionFresh {
			code = 0
		}
		if code == 6 {
			return 6
		}
		if code == 4 {
			best = 4
		} else if code != 0 && best == 0 {
			best = 1
		}
	}
	return best
}

func firstReconcileReason(agents []AgentReconcileResult, code int) string {
	for _, agent := range agents {
		if agent.Code == code && agent.Reason != "" {
			return agent.Reason
		}
	}
	return ""
}

func callCrashHook(hook func(string) error, stage string) error {
	if hook == nil {
		return nil
	}
	return hook(stage)
}

func reconcileErrorCode(err error) int {
	if errors.Is(err, context.DeadlineExceeded) {
		return 4
	}
	return 1
}

// tmuxJoinBaseline freezes the persisted identity before a new join.
// Recovery compares the whole baseline, including its host.
func joinBaseline(request ReconcileRequest, lease *Lease, base BindingRecord, detect DetectResult) (BindingRecord, error) {
	if base.HostIdentity == detect.HostIdentity {
		return base, nil
	}
	host := detect.hostIdentity()
	if !detect.Available || compareHostIdentity(base.HostIdentity, host) != identityMatch ||
		(request.HostIdentity != "" && compareHostIdentity(request.HostIdentity, host) != identityMatch) ||
		base.InstanceIdentity != detect.InstanceIdentity || base.Profile != detect.Profile.Identity() {
		return BindingRecord{}, fmt.Errorf("join identity changed before creating the journal")
	}
	if _, exists, err := loadOptionalJournal(request.Root); err != nil {
		return BindingRecord{}, err
	} else if exists {
		return BindingRecord{}, fmt.Errorf("cannot migrate a join binding with a pending journal")
	}
	current, err := LoadBinding(request.Root)
	if err != nil {
		return BindingRecord{}, err
	}
	if !reflect.DeepEqual(current, base) {
		return BindingRecord{}, fmt.Errorf("join binding changed before migration")
	}
	return migrateLegacyBindingToMachine(request.Root, lease, base, detect)
}
