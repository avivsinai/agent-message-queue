package launch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const SeatSchema = "amq/launch-seat/v1"

// SeatReplaceRequest replaces one exited retained tmux seat with a fresh
// conversation without touching surviving sibling seats.
type SeatReplaceRequest struct {
	KeepConversation         bool
	KeepConversationPrevious *ExecutionTicket
	Context                  context.Context
	ProjectRoot              string
	Session                  string
	Handle                   string
	AMQPath                  string
	Root                     *fsq.DeliveryRoot
	Admission                *zapgate.Handle
	// AdmissionSource returns the replacement after ConfirmTrust reacquires
	// admission while this request is held by value.
	AdmissionSource      func() *zapgate.Handle
	Config               ProjectConfig
	ReloadConfig         func() (ProjectConfig, error)
	Adapters             map[string]HarnessAdapter
	Backends             map[string]Backend
	TrustStore           *TrustStore
	TrustAuthorityDigest string
	Model                string
	DeclarationPath      string
	ModelEdit            *ModelDeclarationEdit
	ConfirmTrust         func(Plan, string) (bool, error)
	ExecutionOptions     map[string]PrepareExecutionOptions
	CallerContext        map[string]string
	HostIdentity         string
	Generation           string // --if-generation CAS token
	DryRun               bool
	Stop                 bool
	Wait                 time.Duration
	AbandonFailed        bool
	CheckCaller          func(root *fsq.DeliveryRoot, allHandles []string) (string, error)
	CheckTargetVacant    func(root *fsq.DeliveryRoot, handle string) (string, error)
	PlanStopSeats        func(StopSeatsRequest) (StopSeatPlan, string, string, error)
	CheckSeatRuntime     func(ExecutionTicket, SeatRuntimeState) (string, error)
	// keepConversationAllowDeclaredModel is set only for an already-running
	// requested model or for a tmux seat whose program is proven ended.
	keepConversationAllowDeclaredModel bool
	GateWarningOutput                  io.Writer
	AllowExternalCwd                   bool
	CrashHook                          func(stage string) error
	// Preflight runs after each replacement lease acquisition and before mutation.
	Preflight func() error
}

type SeatReplaceTarget struct {
	Handle                  string `json:"handle"`
	PreviousResource        string `json:"previous_resource,omitempty"`
	Resource                string `json:"resource,omitempty"`
	StopSeam                string `json:"stop_seam,omitempty"`
	StopState               string `json:"stop_state,omitempty"`
	WakeState               string `json:"wake_state,omitempty"`
	Ticket                  string `json:"ticket,omitempty"`
	Conversation            string `json:"conversation,omitempty"`
	ConversationDisposition string `json:"conversation_disposition,omitempty"`
	Mailbox                 string `json:"mailbox"`
}

type seatReplaceTrustApproval struct {
	digest         string
	previous       TrustRecord
	previousFacts  *TrustFacts
	previousFound  bool
	previousLegacy bool
	needsWrite     bool
	writeAttempted bool
	written        bool
}

type SeatReplaceResult struct {
	Schema              string            `json:"schema"`
	Operation           string            `json:"operation"`
	Session             string            `json:"session"`
	Backend             *string           `json:"backend,omitempty"`
	Handle              string            `json:"handle"`
	LayoutGeneration    string            `json:"layout_generation,omitempty"`
	PreviousGeneration  string            `json:"previous_generation,omitempty"`
	Generation          string            `json:"generation,omitempty"`
	SeatGeneration      string            `json:"seat_generation,omitempty"`
	TrustDigest         string            `json:"trust_digest,omitempty"`
	TrustPlan           string            `json:"trust_plan,omitempty"`
	Model               string            `json:"model,omitempty"`
	DeclarationPath     string            `json:"declaration_path,omitempty"`
	DeclarationReplaced bool              `json:"declaration_replaced,omitempty"`
	DryRun              bool              `json:"dry_run"`
	Stop                bool              `json:"stop,omitempty"`
	WaitSeconds         float64           `json:"wait_seconds,omitempty"`
	Outcome             string            `json:"outcome"`
	Reason              string            `json:"reason"`
	ExitCode            int               `json:"exit_code"`
	ActionRequired      bool              `json:"action_required"`
	Binding             string            `json:"binding"`
	Target              SeatReplaceTarget `json:"target"`
	SiblingsUntouched   []string          `json:"siblings_untouched"`
	Warning             string            `json:"warning,omitempty"`
	Remedy              *string           `json:"remedy"`
	declarationEdit     *ModelDeclarationEdit
	trustApproval       *seatReplaceTrustApproval
}

// nativeModelStop admits only the existing Pi bridge conditional-shutdown path.
// Model-only validation and trust still run before the stop plan executes.
func (req SeatReplaceRequest) nativeModelStop(ticket ExecutionTicket) bool {
	return req.Stop && req.KeepConversation && req.ModelEdit != nil && ticket.Provider == PiProvider
}

func confirmedRunningTicketModel(ticket ExecutionTicket, view tmuxSeatView) (string, bool) {
	if view.dead || ticket.State != ExecutionAcknowledged || ticket.RecoveryAttempt != nil || ticket.LaunchNonce != view.generation || ticket.TmuxPane == nil {
		return "", false
	}
	anchor := ticket.TmuxPane
	if view.pane != anchor.Pane || view.window != anchor.Window || view.session != anchor.Session ||
		view.layout != anchor.LayoutNonce || view.serverPID != anchor.Server.PID {
		return "", false
	}
	holder := ticket.SeatExecHolder()
	if holder == nil {
		return "", false
	}
	if state, _ := InspectHolder(*holder); state != LeaseValid {
		return "", false
	}
	return declaredModelValue(ticket.TargetArgv), true
}

func newSeatReplaceResult(req SeatReplaceRequest) SeatReplaceResult {
	r := SeatReplaceResult{
		Schema:            SeatSchema,
		Operation:         SeatOpReplace,
		Session:           req.Session,
		Handle:            req.Handle,
		DryRun:            req.DryRun,
		Binding:           "retained",
		SiblingsUntouched: []string{},
		Target: SeatReplaceTarget{
			Handle:  req.Handle,
			Mailbox: "preserved",
		},
	}
	if req.Stop {
		wait := req.Wait
		if wait == 0 {
			wait = DefaultCloseStopWait
		}
		r.Stop = true
		r.WaitSeconds = wait.Seconds()
	}
	return r
}

func (r *SeatReplaceResult) refuse(reason, remedy string) {
	r.Outcome = "action_required"
	r.Reason = reason
	r.ExitCode = 6
	r.ActionRequired = true
	if remedy != "" {
		text := remedy
		r.Remedy = &text
	}
}

func (r *SeatReplaceResult) applyModelEdit(req SeatReplaceRequest) {
	if req.ModelEdit == nil {
		return
	}
	r.Model, r.DeclarationPath = req.ModelEdit.Model, req.ModelEdit.Path
	r.DeclarationReplaced, r.declarationEdit = req.ModelEdit.Written, req.ModelEdit
}

// declarationDispatched returns true when execution has reached the backend's
// durable dispatch marker. A refuser before that marker rolls back the edit;
// dispatched or unreadable recovery evidence preserves it for reconciliation.
func (r *SeatReplaceResult) declarationDispatched(req SeatReplaceRequest) bool {
	if strings.HasSuffix(r.Reason, "_indeterminate") || strings.HasSuffix(r.Reason, "_partial") || strings.HasSuffix(r.Reason, "_unconfirmed") {
		return true
	}
	if req.Root == nil || r.SeatGeneration == "" ||
		(r.declarationEdit != nil && r.declarationEdit.LaunchNonce != r.SeatGeneration) {
		return true
	}
	// A selected nonce precedes ticket staging. An older ticket is not evidence
	// that this invocation dispatched; a missing ticket is normal at that point.
	// Path B stages a pending ticket before its journal records dispatch.
	// The matching journal controls that boundary; a retained tmux ticket is
	// the fallback only when no matching seat-operation journal exists.
	journal, has, err := loadOptionalJournal(req.Root)
	if err != nil {
		return true
	}
	if has && journal.SeatOp != nil && journal.SeatOp.SeatNonce == r.SeatGeneration {
		return journal.SeatOp.Dispatched
	}
	ticket, err := LoadExecutionTicket(req.Root, req.Handle)
	if err == nil && ticket.LaunchNonce == r.SeatGeneration {
		return ticket.State != ExecutionPending || ticket.Reason == "spawn_failed" || ticket.RecoveryAttempt == nil || !ticket.RecoveryAttempt.FreshReplace
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return true
	}
	return false
}

func refreshModelEditResult(r *SeatReplaceResult, edit *ModelDeclarationEdit) {
	if edit == nil || !edit.Written {
		return
	}
	r.Model, r.DeclarationPath = edit.Model, edit.Path
	r.DeclarationReplaced, r.declarationEdit = edit.Written, edit
}

func (r *SeatReplaceResult) setBackend(name string) {
	b := name
	r.Backend = &b
}

func (r *SeatReplaceResult) setBindingGenerations(b BindingRecord) {
	r.LayoutGeneration = b.LaunchNonce
	r.PreviousGeneration = b.EffectiveGeneration()
	r.Generation = b.EffectiveGeneration()
}

// command names the rerun of this replacement, with the intent that it stores.
func (r SeatReplaceRequest) command() string {
	return seatReplaceCommand(r.Session, r.Handle, r.KeepConversation)
}

// matchesStoredIntent compares the request with the --keep-conversation of the
// stored replacement. Abandonment has no intent of its own and takes the stored one.
func (r *SeatReplaceRequest) matchesStoredIntent(keep bool) bool {
	if r.AbandonFailed {
		r.KeepConversation = keep
	}
	return r.KeepConversation == keep
}

// command names the rerun that settles this stored operation.
func (op SeatOpIntent) command(session string) string {
	if op.Operation == SeatOpReplace {
		return seatReplaceCommand(session, op.Handle, op.KeepConversation)
	}
	return commandLine("", nil, []string{"amq", "launch", "seat", op.Operation, "--session", session, "--handle", op.Handle})
}

// unresolvedReplaceRemedy names the rerun that settles the replacement which the
// ticket of handle stores.
func unresolvedReplaceRemedy(root *fsq.DeliveryRoot, session, handle string) string {
	ticket, err := LoadExecutionTicket(root, handle)
	keep := err == nil && ticket.RecoveryAttempt != nil && ticket.RecoveryAttempt.KeepConversation
	return "unresolved seat replace for " + handle + "; rerun " + seatReplaceCommand(session, handle, keep)
}

// unresolvedFreshSeatReplace scans all bound handles in binding (sorted) and
// returns the first handle != ignoreHandle with an unresolved FreshReplace
// TmuxSeatAttempt.
func unresolvedFreshSeatReplace(root *fsq.DeliveryRoot, binding BindingRecord, ignoreHandle string) (string, error) {
	handles := boundHandlesSorted(binding)
	for _, h := range handles {
		if h == ignoreHandle {
			continue
		}
		ticket, err := LoadExecutionTicket(root, h)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("read execution ticket for %s: %w", h, err)
		}
		if ticket.RecoveryAttempt != nil && ticket.RecoveryAttempt.FreshReplace {
			return h, nil
		}
	}
	return "", nil
}

func boundHandlesSorted(binding BindingRecord) []string {
	seen := make(map[string]struct{}, len(binding.Resources.Resources))
	handles := make([]string, 0, len(binding.Resources.Resources))
	for _, res := range binding.Resources.Resources {
		if res.Agent == "" {
			continue
		}
		if _, dup := seen[res.Agent]; dup {
			continue
		}
		seen[res.Agent] = struct{}{}
		handles = append(handles, res.Agent)
	}
	slices.Sort(handles)
	return handles
}

func siblingHandlesSorted(binding BindingRecord, target string) []string {
	all := boundHandlesSorted(binding)
	out := make([]string, 0, len(all))
	for _, h := range all {
		if h != target {
			out = append(out, h)
		}
	}
	return out
}

func seatLeaseErrorReason(err error) string {
	if errors.Is(err, ErrDeclaredReservation) {
		return "session_declared"
	}
	var preflight *leasePreflightError
	if errors.As(err, &preflight) {
		return "preflight_refused"
	}
	return "lease_unavailable"
}

func seatLeaseErrorRemedy(err error) string {
	if message, declared := declaredReservationPublicMessage(err); declared {
		return message
	}
	return err.Error()
}

// applyAlreadyRunningModelDeclaration commits a differing declaration and its
// trust without stopping the live seat that already runs the requested model.
func applyAlreadyRunningModelDeclaration(req SeatReplaceRequest, tmuxBackend *TmuxBackend, binding BindingRecord, paneID string, priorTicket ExecutionTicket, r SeatReplaceResult) SeatReplaceResult {
	alreadyApplied := func() SeatReplaceResult {
		r.SeatGeneration = priorTicket.LaunchNonce
		r.Target.StopSeam, r.Target.StopState = "none", "still_running"
		r.refuse("model_already_applied", "the running seat already uses the requested model; refresh before replacing again")
		return r
	}
	if req.DryRun || req.ModelEdit == nil || !req.ModelEdit.Written && slices.Equal(req.ModelEdit.OriginalCommand, req.ModelEdit.Command) {
		return alreadyApplied()
	}
	amqExecutable, err := resolveLaunchAMQExecutable(req.AMQPath, req.ProjectRoot)
	if err != nil {
		r.refuse("amq_executable_unverified", err.Error())
		return r
	}
	req.KeepConversationPrevious = &priorTicket
	req.keepConversationAllowDeclaredModel = true
	allFreshPlan, _, freshDigest, authSnapshot, planReason, planErr := buildSeatReplaceFreshPlan(req, req.Config, amqExecutable, priorTicket.LaunchNonce)
	if planErr != nil {
		if planReason == "" {
			planReason = "seat_plan_failed"
		}
		r.refuse(planReason, planErr.Error())
		return r
	}
	r.TrustDigest = freshDigest
	trusted, trustReason, trustErr := ensureSeatReplaceTrust(req, allFreshPlan, freshDigest, amqExecutable, priorTicket.LaunchNonce, &r)
	if trustErr != nil {
		r.refuse(trustReason, trustErr.Error())
		return r
	}
	if !trusted {
		r.refuse("untrusted_config_digest", seatReplaceTrustRemedy)
		return r
	}
	lease, err := acquireLeaseWithPreflight(req.Root, priorTicket.LaunchNonce, req.Preflight, req.admission())
	if err != nil {
		r.refuse(seatLeaseErrorReason(err), seatLeaseErrorRemedy(err))
		return r
	}
	defer func() { _ = lease.Release() }()
	if err := lease.LockHandles(boundHandlesSorted(binding)...); err != nil {
		r.refuse("handle_lock_unavailable", err.Error())
		return r
	}
	currentBinding, err := LoadBinding(req.Root)
	if err != nil || !reflect.DeepEqual(currentBinding, binding) {
		r.refuse("binding_changed", "launch binding changed before the already-applied declaration write; retry")
		return r
	}
	if _, present, err := loadOptionalJournal(req.Root); err != nil || present {
		r.refuse("launch_journal_unresolved", "launch recovery journal appeared before the already-applied declaration write")
		return r
	}
	currentTicket, err := LoadExecutionTicket(req.Root, req.Handle)
	if err != nil || currentTicket.LaunchNonce != priorTicket.LaunchNonce {
		r.refuse("seat_state_changed", "the running seat ticket changed before the already-applied declaration write; retry")
		return r
	}
	view, err := tmuxBackend.seatView(req.Context, paneID)
	if err != nil {
		r.refuse("seat_state_changed", "the running seat pane changed before the already-applied declaration write; retry")
		return r
	}
	if model, running := confirmedRunningTicketModel(currentTicket, view); !running || model != req.Model {
		r.refuse("seat_state_changed", "the running seat model changed before the already-applied declaration write; retry")
		return r
	}
	if _, _, _, reason, err := reloadAndVerifySeatAuth(req, priorTicket.LaunchNonce, freshDigest, authSnapshot, &r); err != nil {
		r.refuse(reason, err.Error())
		return r
	}
	// The acknowledged live seat already runs this declaration. Keep the
	// declaration and its result together even if the final trust write fails.
	r.SeatGeneration = priorTicket.LaunchNonce
	if !writeSeatReplaceTrust(req, &r) {
		return r
	}
	return alreadyApplied()
}

func (r SeatReplaceRequest) admission() *zapgate.Handle {
	if r.AdmissionSource != nil {
		return r.AdmissionSource()
	}
	return r.Admission
}

// ReplaceSeat replaces an exited retained seat. A model-only Pi replacement
// can first stop an idle retained tmux seat through the native bridge. Path B
// and other providers keep the live-holder refusal.
//
// A replacement whose program ends at once is reported with its cause.
func ReplaceSeat(req SeatReplaceRequest) SeatReplaceResult {
	if req.Context == nil {
		req.Context = context.Background()
	}
	return reportReplacementEnd(req, replaceSeatOrRollBack(req))
}

// reportReplacementEnd takes the look at a committed replacement that amq launch
// takes at each new program. It changes only the report.
func reportReplacementEnd(req SeatReplaceRequest, r SeatReplaceResult) SeatReplaceResult {
	const ended = "seat_replace_exited_after_ack"
	if req.DryRun || r.Backend == nil || r.Reason != "replaced" && r.Reason != ended {
		return r
	}
	observer, ok := req.Backends[*r.Backend].(BackendExitObserver)
	if !ok {
		return r
	}
	binding, err := LoadBinding(req.Root)
	if err != nil {
		return r
	}
	result := ReconcileResult{Backend: binding.Backend, Outcome: OutcomeCreated, Agents: []AgentReconcileResult{{Handle: req.Handle}}, ExecutionReport: &ExecutionReport{
		Seats: []ExecutionSeat{{Handle: req.Handle, Nonce: r.SeatGeneration, Layout: binding.LaunchNonce, Resource: r.Target.Resource}},
	}}
	req.admission().Release()
	result.ExecutionReport.observeWith(observer, ReconcileRequest{
		Context: req.Context, Root: req.Root, ProjectRoot: req.ProjectRoot, Session: req.Session, AMQPath: req.AMQPath,
		Config: req.Config, Adapters: req.Adapters, ExecutionOptions: req.ExecutionOptions, CallerContext: req.CallerContext,
		TrustAuthorityDigest: req.TrustAuthorityDigest, AllowExternalCwd: req.AllowExternalCwd,
	}, binding, nil)
	ReportExecutionOutcomes(req.Context, req.Root, &result, backendHealthTimeout)
	if result.Restart != nil {
		r.refuse(ended, result.Detail+"; "+result.Restart.Advice+" run "+result.Restart.Command)
	}
	return r
}

func replaceSeatOrRollBack(req SeatReplaceRequest) SeatReplaceResult {
	r := replaceSeat(req)
	stateChanged := r.Reason == "seat_state_changed"
	declarationKept := r.ExitCode == 0
	// The pane refused before dispatch and its prior ticket was restored; do
	// not mistake that rollback for an indeterminate launch. A dispatched
	// replacement keeps its declaration and confirmed trust.
	if !stateChanged && r.SeatGeneration != "" && r.declarationDispatched(req) {
		declarationKept = true
	}
	if declarationKept {
		if r.trustApproval != nil && r.trustApproval.needsWrite && !r.trustApproval.writeAttempted {
			r.trustApproval.writeAttempted = true
			if err := req.TrustStore.ReplaceWithFacts(TrustRecord{SemanticDigest: r.trustApproval.digest}, seatReplaceTrustFacts(req)); err != nil {
				r.refuse("trust_state_unwritable", "the seat was replaced, but its trust record was not saved; run amq launch from the project directory and confirm trust: "+err.Error())
			} else {
				r.trustApproval.needsWrite = false
				r.trustApproval.written = true
			}
		}
		return r
	}
	if err := restoreSeatReplaceTrust(req, &r); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
	}
	if r.declarationEdit == nil || !r.declarationEdit.Written {
		return r
	}
	if err := RollbackModelDeclaration(*r.declarationEdit, req.Root); err != nil {
		r.refuse("declaration_rollback_required", err.Error())
		return r
	}
	r.DeclarationReplaced = false
	return r
}

func replaceSeat(req SeatReplaceRequest) (r SeatReplaceResult) {
	r = newSeatReplaceResult(req)
	if req.Model != "" && req.ModelEdit == nil && req.Root != nil {
		edit, updated, err := PlanModelDeclaration(req.DeclarationPath, req.Handle, req.Model, req.Config, true)
		if err != nil {
			r.refuse("declaration_edit_failed", err.Error())
			return r
		}
		req.ModelEdit = &edit
		req.Config = updated
	}
	// A preplanned declaration supplies the selected configuration for both
	// admission and confirmation.
	if req.ModelEdit != nil && !req.ModelEdit.Written {
		req.Config = req.ModelEdit.Config
	}
	r.applyModelEdit(req)
	if req.Root == nil {
		r.refuse("runtime_unverified", "missing pinned session root")
		return r
	}
	if req.KeepConversation && req.AbandonFailed {
		r.refuse("keep_conversation_invalid_invocation", "--keep-conversation and --abandon-failed are mutually exclusive")
		return r
	}
	if err := fsq.ValidateHandle(req.Handle); err != nil {
		r.refuse("invalid_handle", err.Error())
		return r
	}
	admitSeatGate := func() bool {
		seat, found := configuredGateSeat(req.Config, req.Adapters, req.Handle)
		if !found {
			return true
		}
		if err := admitLaunchGates(req.Root, []gateSeat{seat}, req.GateWarningOutput); err != nil {
			var admissionErr *gateAdmissionError
			if errors.As(err, &admissionErr) {
				r.refuse(gateAdapterUnavailableReason, gateAdmissionRemedy)
			} else {
				r.refuse("gate_policy_unreadable", err.Error())
			}
			return false
		}
		return true
	}
	stopWait := req.Wait
	if req.Stop && stopWait == 0 {
		stopWait = DefaultCloseStopWait
	}

	// Load journal first so an interrupted Phase: "settling_absent" journal
	// (including after sole-seat binding.json unlink!) can converge cleanly.
	journal, hasJournal, jErr := loadOptionalJournal(req.Root)
	if jErr != nil {
		r.refuse("launch_journal_unresolved", jErr.Error())
		return r
	}
	if hasJournal {
		if journal.SeatOp != nil && journal.SeatOp.Operation == SeatOpReplace && journal.SeatOp.Handle == req.Handle && !req.matchesStoredIntent(journal.SeatOp.KeepConversation) {
			r.refuse("keep_conversation_intent_mismatch", "the stored replacement intent and --keep-conversation must match; run "+seatReplaceCommand(req.Session, req.Handle, !req.KeepConversation))
			return r
		}
		if journal.SeatOp == nil || journal.SeatOp.Operation != SeatOpReplace || journal.SeatOp.Handle != req.Handle {
			r.refuse("launch_journal_unresolved", "resolve the existing launch recovery journal before replacing a seat")
			return r
		}
		switch journal.SeatOp.Phase {
		case SeatOpPhaseSettlingAbsent:
			switch journal.SeatOp.Baseline.Backend {
			case LauncherRex:
				return resumeRexSettlingAbsentSeatOp(req, journal, r)
			case LauncherGhostty:
				return resumeGhosttySettlingAbsentSeatOp(req, journal, r)
			case LauncherCMux:
				return resumeCmuxSettlingAbsentSeatOp(req, journal, r)
			}
			return resumeSettlingAbsentSeatOp(req, journal, r)
		case SeatOpPhaseIntent, SeatOpPhaseMutated:
			if !req.AbandonFailed && !admitSeatGate() {
				return r
			}
			switch journal.SeatOp.Baseline.Backend {
			case LauncherRex:
				return resumeRexSeatReplace(req, journal, r)
			case LauncherGhostty:
				return resumeGhosttySeatReplace(req, journal, r)
			case LauncherCMux:
				return resumeCmuxSeatReplace(req, journal, r)
			}
			return resumePathBSeatReplace(req, journal, r)
		default:
			r.refuse("launch_journal_unresolved", "resolve the existing launch recovery journal before replacing a seat")
			return r
		}
	}

	// Abandonment settles a dead attempt and never starts a seat. Every other
	// journal-free replacement admits before backend-specific dispatch.
	if !req.AbandonFailed && !admitSeatGate() {
		return r
	}

	// Load binding and validate generation CAS before acquiring mutation locks.
	binding, err := LoadBinding(req.Root)
	if errors.Is(err, os.ErrNotExist) {
		r.Binding = "absent"
		r.refuse("binding_absent", "session has no active launch binding; run amq launch")
		return r
	}
	if err != nil {
		r.refuse("binding_unreadable", err.Error())
		return r
	}
	r.setBackend(binding.Backend)
	r.setBindingGenerations(binding)
	r.SiblingsUntouched = siblingHandlesSorted(binding, req.Handle)

	if req.Generation != "" && req.Generation != binding.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before replacing the seat")
		return r
	}

	switch binding.Backend {
	case LauncherRex:
		return replaceRexSeat(req, binding, r)
	case LauncherGhostty:
		return replaceGhosttySeat(req, binding, r)
	case LauncherCMux:
		return replaceCmuxSeat(req, binding, r)
	case LauncherTMux:
	default:
		r.refuse("seat_backend_unsupported", fmt.Sprintf("seat replace currently supports tmux, rex, ghostty, and cmux (bound backend is %s)", binding.Backend))
		return r
	}
	tmuxBackend, ok := req.Backends[LauncherTMux].(*TmuxBackend)
	if !ok || tmuxBackend == nil {
		r.refuse("backend_unsupported", "tmux backend is unavailable")
		return r
	}
	if err := tmuxBackend.validateBindingContext(binding); err != nil {
		r.refuse("backend_unverified", err.Error())
		return r
	}

	// Target handle must appear exactly once in binding.Resources.Resources.
	targetRes, count := findBoundResource(binding, req.Handle)
	if count != 1 {
		r.refuse("seat_not_bound", fmt.Sprintf("handle %s is not bound in session %s", req.Handle, req.Session))
		return r
	}
	r.Target.PreviousResource = targetRes.OpaqueID
	r.Target.Resource = targetRes.OpaqueID
	paneID, ok := parseTmuxPaneResource(targetRes.OpaqueID)
	if !ok {
		r.refuse("invalid_bound_resource", fmt.Sprintf("bound resource %q for %s is not a tmux pane", targetRes.OpaqueID, req.Handle))
		return r
	}

	// Independent caller check across all bound seats (tickets + CLI runtime).
	// Target vacancy (wake / exec identity) is checked ONLY when initiating a new
	// replacement or abandoning an unconfirmed attempt, never before resuming a
	// live or published replacement whose own wake/exec identity may already be live.
	allHandles := boundHandlesSorted(binding)
	if err := verifyCallerOutsideBoundSeats(req.Root, binding, allHandles); err != nil {
		r.refuse("caller_in_target_session", err.Error())
		return r
	}
	if req.CheckCaller != nil {
		if reason, rtErr := req.CheckCaller(req.Root, allHandles); rtErr != nil {
			if reason == "" {
				reason = "runtime_unverified"
			}
			r.refuse(reason, rtErr.Error())
			return r
		}
	}

	if other, uErr := unresolvedFreshSeatReplace(req.Root, binding, req.Handle); uErr != nil {
		r.refuse("ticket_unverified", uErr.Error())
		return r
	} else if other != "" {
		r.refuse("seat_replace_unresolved", unresolvedReplaceRemedy(req.Root, req.Session, other))
		return r
	}

	// Check whether target handle already has an unresolved FreshReplace attempt.
	priorTicket, hasPriorTicket, tErr := loadOptionalExecutionTicket(req.Root, req.Handle)
	if tErr != nil {
		r.refuse("ticket_unverified", tErr.Error())
		return r
	}
	if hasPriorTicket && priorTicket.RecoveryAttempt != nil && priorTicket.RecoveryAttempt.FreshReplace {
		if !req.matchesStoredIntent(priorTicket.RecoveryAttempt.KeepConversation) {
			r.refuse("keep_conversation_intent_mismatch", "the stored replacement intent and --keep-conversation must match; run "+seatReplaceCommand(req.Session, req.Handle, !req.KeepConversation))
			return r
		}
		return convergeExistingFreshAttempt(req, tmuxBackend, binding, paneID, priorTicket, r)
	}
	if req.AbandonFailed {
		r.refuse("no_failed_replace_to_abandon", fmt.Sprintf("no unresolved failed seat replace attempt exists for %s", req.Handle))
		return r
	}

	// Validate existing target ticket ownership when present.
	if hasPriorTicket {
		if err := validateSeatTicketForBinding(req.Root, binding, targetRes, priorTicket); err != nil {
			r.refuse("ticket_unverified", err.Error())
			return r
		}
		if priorTicket.RecoveryAttempt != nil {
			r.refuse("seat_recovery_unresolved", fmt.Sprintf("seat %s has an unresolved tmux recovery attempt; run amq launch first", req.Handle))
			return r
		}
	}

	// Target handle must be declared in .amq/launch.json.
	if _, found := findDeclaredAgent(req.Config, req.Handle); !found {
		r.refuse("seat_not_declared", fmt.Sprintf("handle %s is not declared in .amq/launch.json", req.Handle))
		return r
	}

	// Inspect target pane and surviving siblings in tmux.
	view, viewErr := tmuxBackend.seatView(req.Context, paneID)
	if viewErr != nil {
		moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(req.Context, binding, paneID)
		if absErr == nil && !moved {
			if sessionID, sessionName, sessErr := parseTmuxSessionResource(binding); sessErr == nil {
				return replaceAbsentTmuxSeat(req, tmuxBackend, binding, sessionID, sessionName, targetRes, paneID, priorTicket, hasPriorTicket, r)
			}
			r.refuse("seat_terminal_absent", fmt.Sprintf("pane %s for %s is absent and layout is not a session-owned tmux layout; run amq launch or amq launch close", paneID, req.Handle))
			return r
		}
		if absErr == nil && moved {
			if pv, pErr := tmuxBackend.paneInspection(req.Context, paneID); pErr == nil &&
				pv.handle == req.Handle && pv.layout == binding.LaunchNonce && strconv.Itoa(pv.serverPID) == parseTmuxEpoch(binding) && !pv.dead {
				reason := "seat_live_or_unverified"
				if req.Stop && hasPriorTicket {
					reason = StopLiveSeatReason(priorTicket.Provider)
				}
				r.Target.StopSeam = "none"
				r.Target.StopState = "still_running"
				r.refuse(reason, fmt.Sprintf("exit seat %s gracefully before running amq launch seat replace", req.Handle))
				return r
			}
			r.refuse("seat_leaf_moved", fmt.Sprintf("pane %s for %s is live outside its bound layout or not retained", paneID, req.Handle))
			return r
		}
		r.refuse("seat_pane_not_retained", fmt.Sprintf("cannot verify retained tmux pane %s for %s: %v", paneID, req.Handle, viewErr))
		return r
	}
	if view.handle != req.Handle || view.layout != binding.LaunchNonce || strconv.Itoa(view.serverPID) != parseTmuxEpoch(binding) {
		r.refuse("seat_ownership_unverified", fmt.Sprintf("pane %s markers do not match binding for %s", paneID, req.Handle))
		return r
	}
	if err := verifySiblingsPresentInTmux(req.Context, tmuxBackend, binding, req.Handle); err != nil {
		r.refuse("layout_unverified", err.Error())
		return r
	}

	// Only the live, acknowledged execution ticket proves that the requested
	// model already runs. The declaration may have been written by an earlier
	// attempt whose replacement still needs recovery.
	if hasPriorTicket && req.Model != "" {
		if model, running := confirmedRunningTicketModel(priorTicket, view); running && model == req.Model {
			return applyAlreadyRunningModelDeclaration(req, tmuxBackend, binding, paneID, priorTicket, r)
		}
	}

	// Live seats stay refused except for the existing native model-stop path.
	if !view.dead && !req.nativeModelStop(priorTicket) {
		reason := "seat_live_or_unverified"
		if req.Stop && hasPriorTicket {
			reason = StopLiveSeatReason(priorTicket.Provider)
		}
		r.Target.StopSeam = "none"
		r.Target.StopState = "still_running"
		r.refuse(reason, fmt.Sprintf("exit seat %s gracefully before running amq launch seat replace", req.Handle))
		return r
	}
	if hasPriorTicket {
		for _, holder := range priorTicket.seatProcesses() {
			state, why := InspectHolder(holder)
			if state == LeaseStale {
				continue
			}
			if state == LeaseValid && !req.nativeModelStop(priorTicket) {
				reason := "seat_live_or_unverified"
				if req.Stop {
					reason = StopLiveSeatReason(priorTicket.Provider)
				}
				r.Target.StopSeam = "none"
				r.Target.StopState = "still_running"
				r.refuse(reason, fmt.Sprintf("seat %s pid %d process is still live (%s); exit it gracefully before replacing", req.Handle, holder.PID, why))
				return r
			}
			if state == LeaseValid {
				continue
			}
			r.Target.StopState = "unknown"
			r.refuse("seat_ownership_unverified", fmt.Sprintf("seat %s pid %d process state could not be verified (%s)", req.Handle, holder.PID, why))
			return r
		}
		// Retained pane anchor must match the recorded prior ticket when present.
		if priorTicket.TmuxPane != nil {
			anchor := priorTicket.TmuxPane
			if view.pane != anchor.Pane || view.window != anchor.Window || view.session != anchor.Session ||
				view.generation != priorTicket.LaunchNonce || view.serverPID != anchor.Server.PID {
				r.refuse("seat_ownership_unverified", fmt.Sprintf("pane %s generation or server differs from recorded ticket for %s", paneID, req.Handle))
				return r
			}
			if state, _ := InspectHolder(anchor.Server); state != LeaseValid || CompareBootID(anchor.Server.BootID, anchor.Exec.BootID) != BootIDMatch {
				r.refuse("seat_ownership_unverified", "tmux server or boot identity changed")
				return r
			}
		} else {
			r.refuse("seat_ownership_unverified", fmt.Sprintf("execution ticket for %s has no retained tmux pane anchor", req.Handle))
			return r
		}
	} else {
		r.refuse("seat_ownership_unverified", fmt.Sprintf("execution ticket for %s is missing; cannot prove retained pane ownership", req.Handle))
		return r
	}

	// Build fresh plan for all declared agents (same fresh digest as amq launch --fresh)
	// and verify trust before acquiring any mutation locks or retiring wakes.
	seatNonce, err := generateNonce()
	if err != nil {
		r.refuse("internal_error", err.Error())
		return r
	}
	if req.KeepConversation && priorTicket.RecoveryAttempt != nil && priorTicket.RecoveryAttempt.KeepConversation {
		req.KeepConversationPrevious = priorTicket.RecoveryAttempt.PriorTicket
	} else if req.KeepConversation {
		req.KeepConversationPrevious = &priorTicket
	}

	targetRev, err := generateNonce()
	if err != nil {
		r.refuse("internal_error", err.Error())
		return r
	}
	amqExecutable, err := resolveLaunchAMQExecutable(req.AMQPath, req.ProjectRoot)
	if err != nil {
		r.refuse("amq_executable_unverified", err.Error())
		return r
	}
	planCfg := req.Config
	allFreshPlan, targetPlanned, freshDigest, authSnapshot, planReason, planErr := buildSeatReplaceFreshPlan(req, planCfg, amqExecutable, seatNonce)
	if planErr != nil {
		if planReason == "" {
			planReason = "seat_plan_failed"
		}
		r.refuse(planReason, planErr.Error())
		return r
	}
	r.TrustDigest = freshDigest
	r.Warning = targetPlanned.plan.SeatStatusWarning
	r.Target.ConversationDisposition = "fresh"
	if req.KeepConversation {
		r.Target.ConversationDisposition = string(DispositionResumed)
		req.keepConversationAllowDeclaredModel = view.dead
		if err := validateKeepConversationPreflight(&req, *req.KeepConversationPrevious, targetPlanned); err != nil {
			r.refuse("keep_conversation_requires_model_only", err.Error())
			return r
		}
	}

	// Trust check (read-only on --dry-run; interactive confirmation on apply).
	trusted, trustReason, trustErr := ensureSeatReplaceTrust(req, allFreshPlan, freshDigest, amqExecutable, seatNonce, &r)
	if trustErr != nil {
		r.refuse(trustReason, trustErr.Error())
		return r
	}
	if !trusted {
		r.refuse("untrusted_config_digest", seatReplaceTrustRemedy)
		return r
	}
	// Plan --stop (leftover wake retirement/recovery) or verify wake absent/stale.
	stopTargets := []LayoutCloseTarget{{Handle: req.Handle, Resource: targetRes.OpaqueID, Outcome: "not_attempted"}}
	var stopPlan StopSeatPlan
	if req.Stop {
		if req.PlanStopSeats == nil {
			r.refuse("runtime_unverified", "seat stop integration is unavailable")
			return r
		}
		var stopHandle, stopReason string
		stopPlan, stopHandle, stopReason, err = req.PlanStopSeats(StopSeatsRequest{
			Root: req.Root, Binding: binding, Targets: stopTargets, DryRun: req.DryRun, Wait: stopWait,
			ModelOnlyReplacement: req.nativeModelStop(priorTicket),
			StopLive:             req.nativeModelStop(priorTicket),
		})
		r.Target.StopSeam = stopTargets[0].StopSeam
		if r.Target.StopSeam == "" {
			r.Target.StopSeam = "none"
		}
		r.Target.StopState = stopTargets[0].StopState
		if r.Target.StopState == "" && err == nil {
			r.Target.StopState = "already_exited" // the retained pane is proven dead above
		}
		r.Target.WakeState = stopTargets[0].WakeState
		if err != nil {
			if stopReason == "" {
				stopReason = "wake_unverified"
			}
			_ = stopHandle
			r.refuse(stopReason, err.Error())
			return r
		}
	} else {
		r.Target.StopSeam = "none"
		r.Target.StopState = "already_exited"
		r.Target.WakeState = "none"
		if req.CheckTargetVacant != nil {
			if reason, rtErr := req.CheckTargetVacant(req.Root, req.Handle); rtErr != nil {
				if reason == "" {
					reason = "runtime_unverified"
				}
				switch reason {
				case "wake_active_or_unverified":
					r.Target.WakeState = "still_active"
				case "seat_live_or_unverified":
					r.Target.StopState = "still_running"
				}
				r.refuse(reason, rtErr.Error())
				return r
			}
		}
		if req.CheckSeatRuntime != nil {
			if _, rtErr := req.CheckSeatRuntime(priorTicket, SeatExited); rtErr != nil {
				r.Target.WakeState = "still_active"
				r.refuse("wake_active_or_unverified", rtErr.Error())
				return r
			}
		}
	}

	// Dry-run: check lease read-only and return without mutating anything.
	if req.DryRun {
		state, lErr := inspectLeaseLocked(req.Root)
		if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
			r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
			return r
		}
		r.Outcome = "would_replace"
		r.Reason = "would_replace"
		r.ExitCode = 0
		r.ActionRequired = false
		r.Binding = "retained"
		return r
	}

	// Apply phase: acquire lease for seatNonce + lock all bound handles in sorted order.
	lease, err := acquireLeaseWithPreflight(req.Root, seatNonce, req.Preflight, req.admission())
	if err != nil {
		r.refuse(seatLeaseErrorReason(err), seatLeaseErrorRemedy(err))
		return r
	}
	leaseReleased := false
	defer func() {
		if !leaseReleased {
			if relErr := lease.Release(); relErr != nil && r.ExitCode == 0 {
				r.refuse("lease_release_failed", relErr.Error())
			}
		}
	}()
	if err := lease.LockHandles(allHandles...); err != nil {
		r.refuse("handle_lock_unavailable", err.Error())
		return r
	}

	// Revalidate binding, journal, competing attempts, and anti-TOCTOU authority under held lease.
	currentBinding, err := LoadBinding(req.Root)
	if err != nil || !reflect.DeepEqual(currentBinding, binding) {
		r.refuse("binding_changed", "launch binding changed before seat replacement; retry")
		return r
	}
	if _, jPresent, jCheckErr := loadOptionalJournal(req.Root); jCheckErr != nil || jPresent {
		r.refuse("launch_journal_unresolved", "launch recovery journal appeared before seat replacement")
		return r
	}
	if other, uErr := unresolvedFreshSeatReplace(req.Root, binding, ""); uErr != nil || other != "" {
		r.refuse("seat_replace_unresolved", "another seat replacement started concurrently")
		return r
	}

	// Anti-TOCTOU re-read of .amq/launch.json, digest, trust, and executable identities.
	reloadedCfg, targetPlanned, reloadedAMQ, authReason, authErr := reloadAndVerifySeatAuth(req, seatNonce, freshDigest, authSnapshot, &r)
	if authErr != nil {
		r.refuse(authReason, authErr.Error())
		return r
	}
	r.SeatGeneration = seatNonce

	// Execute --stop leftover wake cleanup (scoped strictly to req.Handle) under held lease.
	if req.Stop && stopPlan != nil {
		stopCtx, cancel := context.WithTimeout(req.Context, stopWait)
		defer cancel()
		checkState := func() error {
			cur, bErr := LoadBinding(req.Root)
			if bErr != nil || !reflect.DeepEqual(cur, binding) {
				return errors.New("launch binding changed during wake retirement")
			}
			if _, jp, je := loadOptionalJournal(req.Root); je != nil || jp {
				return errors.New("launch journal appeared during wake retirement")
			}
			return nil
		}
		_, wakeReason, wakeErr := stopPlan.Apply(stopCtx, stopTargets, checkState)
		r.Target.StopState = stopTargets[0].StopState
		r.Target.WakeState = stopTargets[0].WakeState
		if wakeErr != nil {
			if wakeReason == "" {
				wakeReason = "wake_retire_failed"
			}
			r.refuse(wakeReason, wakeErr.Error())
			return r
		}
		if req.nativeModelStop(priorTicket) {
			timing := backendTiming{sleep: tmuxBackend.sleep}
			for {
				view, viewErr = tmuxBackend.seatView(stopCtx, paneID)
				if viewErr == nil && (view.handle != req.Handle || view.layout != binding.LaunchNonce || strconv.Itoa(view.serverPID) != parseTmuxEpoch(binding)) {
					r.refuse("stop_indeterminate", fmt.Sprintf("native stop for %s did not prove the retained pane exited", req.Handle))
					return r
				}
				if viewErr == nil && view.dead {
					break
				}
				if timing.doSleep(stopCtx, stopVacancyPoll) != nil {
					r.refuse("stop_indeterminate", fmt.Sprintf("native stop for %s did not prove the retained pane exited", req.Handle))
					return r
				}
			}
			for _, holder := range priorTicket.seatProcesses() {
				if state, why := InspectHolder(holder); state != LeaseStale {
					r.refuse("stop_indeterminate", fmt.Sprintf("native stop for %s (pid %d) did not prove process exit (%s)", req.Handle, holder.PID, why))
					return r
				}
			}
		}
	}

	// Capture neighbor snapshots (best-effort for surviving siblings that have retained panes)
	// and snapshot PriorTicket + PriorConversation before staging.
	neighbors, err := captureFreshReplaceNeighbors(req, tmuxBackend, binding, req.Handle)
	if err != nil {
		r.refuse("layout_unverified", err.Error())
		return r
	}
	priorConv, hasPriorConv, convErr := loadOptionalConversation(req.Root, req.Handle)
	if convErr != nil {
		r.refuse("conversation_unreadable", convErr.Error())
		return r
	}
	var priorConvCopy *ConversationRecord
	if hasPriorConv {
		c := priorConv
		priorConvCopy = &c
	}
	priorTicketCopy := priorTicket
	baselineCopy := binding
	attempt := &TmuxSeatAttempt{
		PreviousGeneration: view.generation,
		Previous:           *priorTicket.TmuxPane,
		ExitedAt:           view.deadTime,
		Authority:          freshDigest,
		NeighborSeats:      neighbors,
		FreshReplace:       true,
		KeepConversation:   req.KeepConversation,
		BaselineBinding:    &baselineCopy,
		TargetRevision:     targetRev,
		PriorTicket:        &priorTicketCopy,
		PriorConversation:  priorConvCopy,
	}

	// Stage replacement ExecutionTicket FIRST (holds durable PriorTicket & PriorConversation snapshots).
	reconcileReq := ReconcileRequest{
		Context:          req.Context,
		ProjectRoot:      req.ProjectRoot,
		Session:          req.Session,
		AMQPath:          reloadedAMQ,
		Root:             req.Root,
		Admission:        req.admission(),
		AdmissionSource:  req.AdmissionSource,
		Config:           reloadedCfg,
		Adapters:         req.Adapters,
		ExecutionOptions: req.ExecutionOptions,
		CallerContext:    req.CallerContext,
		AllowExternalCwd: req.AllowExternalCwd,
	}
	replacementTicket, err := plannedExecutionTicket(reconcileReq, targetPlanned, reloadedAMQ, LauncherTMux, binding.Profile)
	if err != nil {
		r.refuse("ticket_build_failed", err.Error())
		return r
	}
	replacementTicket.RecoverExitedSeat = true
	replacementTicket.RecoveryAttempt = attempt
	if err := WriteExecutionTicket(req.Root, lease, replacementTicket); err != nil {
		r.refuse("ticket_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_ticket_staged"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Stage nonce-matched CapturePending conversation SECOND.
	pendingConv := targetPlanned.record
	if err := writeReplacementConversation(req, lease, pendingConv); err != nil {
		// Ticket is already on disk with PriorTicket/PriorConversation; attempt clean restore.
		if restoreErr := restoreExecutionTicketSnapshot(req.Root, lease, req.Handle, seatNonce, &priorTicketCopy, false); restoreErr != nil {
			r.refuse("seat_rollback_conflict", restoreErr.Error())
			return r
		}
		r.refuse("conversation_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_conversation_staged"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Any refusal from this point can be a post-dispatch indeterminate
	// result. Recovery needs the selected generation before that boundary.
	r.SeatGeneration = seatNonce
	// Dispatch atomic server-side respawnRetained. Later failures may belong to
	// the new generation, so they must keep their specific outcome and remedy.
	cmd := agentCommand(CreateRequest{AMQPath: reloadedAMQ, Root: req.Root}, targetPlanned.plan)
	if !writeSeatReplaceTrust(req, &r) {
		if rbErr := restoreAttemptSnapshots(req.Root, lease, req.Handle, seatNonce, &priorTicketCopy, priorConvCopy, false); rbErr != nil {
			r.refuse("seat_rollback_conflict", rbErr.Error())
		}
		return r
	}
	if err := tmuxBackend.respawnRetained(req.Context, view, seatNonce, cmd); err != nil {
		var stateChanged *seatPaneStateChangedError
		if errors.As(err, &stateChanged) {
			if rbErr := restoreAttemptSnapshots(req.Root, lease, req.Handle, seatNonce, &priorTicketCopy, priorConvCopy, false); rbErr != nil {
				r.refuse("seat_rollback_conflict", rbErr.Error())
				return r
			}
			r.refuse("seat_state_changed", stateChanged.Error())
			return r
		}
		r.refuse("seat_replace_indeterminate", fmt.Sprintf("tmux did not confirm respawn of pane %s: %v; rerun %s --dry-run", paneID, err, req.command()))
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_respawned"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Release lease so amq __launch-exec can acquire its execution lease and acknowledge.
	leaseReleased = true
	if err := lease.Release(); err != nil {
		r.refuse("lease_release_failed", err.Error())
		return r
	}

	return finishFreshSeatReplacement(req, tmuxBackend, binding, paneID, seatNonce, targetRev, pendingConv, r)
}

func finishFreshSeatReplacement(req SeatReplaceRequest, tmuxBackend *TmuxBackend, baseline BindingRecord, paneID, seatNonce, targetRev string, pendingConv ConversationRecord, r SeatReplaceResult) SeatReplaceResult {
	r.SeatGeneration = seatNonce
	// Poll until wrapper acknowledges or pane exits dead at seatNonce.
	timing := backendTiming{sleep: tmuxBackend.sleep, healthTimeout: tmuxBackend.healthTimeout, healthPoll: tmuxBackend.healthPoll}
	healthTimeout, healthPoll := timing.healthBudget()
	if req.Stop && req.KeepConversation && req.ModelEdit != nil && req.Wait > 0 {
		healthTimeout = req.Wait
	}
	ctx, cancel := context.WithTimeout(req.Context, healthTimeout)
	defer cancel()
	exitedAfterExec := false
	for {
		ticket, tErr := LoadExecutionTicket(req.Root, req.Handle)
		view, vErr := tmuxBackend.seatView(ctx, paneID)
		if tErr == nil && vErr == nil && ticket.LaunchNonce == seatNonce && view.generation == seatNonce {
			ready := executionProviderReady(ticket) || view.dead && executionProviderExitedProven(ticket)
			if ready && ticket.TmuxPane != nil {
				// Confirmed acknowledged (even if pane died right after ack — finalize below).
				if !view.dead {
					if hs, _ := InspectHolder(ticket.TmuxPane.Exec); hs == LeaseValid {
						if req.CheckSeatRuntime == nil {
							break
						}
						if _, rtErr := req.CheckSeatRuntime(ticket, SeatReplacement); rtErr == nil {
							break
						}
					}
				} else {
					exitedAfterExec = true
					break
				}
			} else if view.dead {
				// Pane exited before wrapper acknowledged; preserve snapshots and refuse target-only.
				r.refuse("seat_replace_exited_unconfirmed",
					fmt.Sprintf("replacement pane %s exited before acknowledgement (ticket=%s); inspect pane %s and run amq launch seat replace --session %s --handle %s --abandon-failed if unprogressed",
						paneID, ticket.State, paneID, req.Session, req.Handle))
				return r
			}
		}
		if timing.doSleep(ctx, healthPoll) != nil {
			r.refuse("seat_replace_unconfirmed",
				fmt.Sprintf("replacement in pane %s did not acknowledge within %s; rerun %s",
					paneID, healthTimeout, req.command()))
			return r
		}
	}

	// Re-acquire publish lease and sorted handle locks.
	publish, err := acquireExecutionLease(req.Root, seatNonce)
	if err != nil {
		r.refuse(seatLeaseErrorReason(err), seatLeaseErrorRemedy(err))
		return r
	}
	defer func() {
		if relErr := publish.Release(); relErr != nil && r.ExitCode == 0 {
			r.refuse("lease_release_failed", relErr.Error())
		}
	}()
	allHandles := boundHandlesSorted(baseline)
	if err := publish.LockHandles(allHandles...); err != nil {
		r.refuse("handle_lock_unavailable", err.Error())
		return r
	}

	expectedPublished := baseline
	expectedPublished.Revision = targetRev
	current, err := LoadBinding(req.Root)
	if err != nil || (!reflect.DeepEqual(current, baseline) && !reflect.DeepEqual(current, expectedPublished)) {
		r.refuse("binding_changed", "layout binding changed before confirmation")
		return r
	}
	ticket, err := LoadExecutionTicket(req.Root, req.Handle)
	if err != nil || ticket.LaunchNonce != seatNonce || !executionProviderReadyForState(ticket, exitedAfterExec) || ticket.TmuxPane == nil {
		r.refuse("seat_replace_unconfirmed", "replacement execution ticket is not acknowledged")
		return r
	}
	view, err := tmuxBackend.seatView(req.Context, paneID)
	if err != nil || view.generation != seatNonce || view.handle != req.Handle || view.layout != baseline.LaunchNonce {
		r.refuse("seat_replace_unconfirmed", "replacement pane generation is unconfirmed")
		return r
	}
	if err := verifySiblingsPresentInTmux(req.Context, tmuxBackend, baseline, req.Handle); err != nil {
		r.refuse("layout_changed", err.Error())
		return r
	}

	// Finalize conversation preserving wrapper-promoted CaptureReady.
	finalConv, err := keepPromotedCapture(req.Root, pendingConv)
	if err != nil {
		r.refuse("conversation_write_failed", err.Error())
		return r
	}
	if err := writeReplacementConversation(req, publish, finalConv); err != nil {
		r.refuse("conversation_write_failed", err.Error())
		return r
	}

	// Publish updated binding with rotated Revision (LaunchNonce unchanged).
	if !reflect.DeepEqual(current, expectedPublished) {
		if err := WriteBinding(req.Root, publish, expectedPublished); err != nil {
			r.refuse("binding_write_failed", err.Error())
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_binding_published"); err != nil {
			r.refuse("crash_injected", err.Error())
			return r
		}
	}

	// Clear RecoveryAttempt (recording RecoveryIssue if confirmed replacement already exited).
	completed := ticket
	prevGen := ""
	if completed.RecoveryAttempt != nil {
		prevGen = completed.RecoveryAttempt.PreviousGeneration
	}
	completed.RecoveryAttempt = nil
	completed.RecoveryIssue = nil
	if view.dead && validUUID(prevGen) && prevGen != completed.LaunchNonce {
		completed.RecoveryIssue = &TmuxRecoveryIssue{
			PreviousGeneration: prevGen,
			Detail:             "confirmed replacement exited before finish; run amq launch seat replace to replace it again",
		}
	}
	if err := writeExecutionTicket(req.Root, publish, completed, false); err != nil {
		r.refuse("ticket_write_failed", err.Error())
		return r
	}

	r.Generation = targetRev
	r.Binding = "updated"
	r.Target.ConversationDisposition = "fresh"
	if req.KeepConversation {
		r.Target.ConversationDisposition = string(DispositionResumed)
	}
	if view.dead {
		r.refuse("seat_replace_exited_after_ack",
			fmt.Sprintf("replacement for %s acknowledged its new conversation and then exited; binding revision updated and attempt finalized — fix .amq/launch.json if needed and rerun amq launch seat replace", req.Handle))
		return r
	}
	r.Outcome = "replaced"
	r.Reason = "replaced"
	r.ExitCode = 0
	r.ActionRequired = false
	r.Remedy = nil
	return r
}

func convergeExistingFreshAttempt(req SeatReplaceRequest, tmuxBackend *TmuxBackend, binding BindingRecord, paneID string, ticket ExecutionTicket, r SeatReplaceResult) SeatReplaceResult {
	attempt := ticket.RecoveryAttempt
	baseline := *attempt.BaselineBinding
	expectedPublished := baseline
	expectedPublished.Revision = attempt.TargetRevision
	r.SeatGeneration = ticket.LaunchNonce
	r.TrustDigest = attempt.Authority

	// Exact baseline or expectedPublished check on every rerun.
	isBaseline := reflect.DeepEqual(binding, baseline)
	isPublished := reflect.DeepEqual(binding, expectedPublished)
	if !isBaseline && !isPublished {
		r.refuse("binding_changed", "layout binding changed since the interrupted seat replacement; inspect binding.json before retrying")
		return r
	}

	view, viewErr := tmuxBackend.seatView(req.Context, paneID)
	if viewErr != nil {
		// Check global absence of paneID.
		moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(req.Context, baseline, paneID)
		if absErr != nil {
			r.refuse("seat_ownership_unverified", fmt.Sprintf("cannot verify pane %s absence: %v", paneID, absErr))
			return r
		}
		if moved {
			r.refuse("seat_leaf_moved", fmt.Sprintf("pane %s is still live outside its bound container", paneID))
			return r
		}
		// Target pane is globally absent.
		return handleAbsentFreshAttempt(req, tmuxBackend, baseline, paneID, ticket, r)
	}

	// Case 1: Crash after WriteBinding published expectedPublished and before clearing RecoveryAttempt.
	if isPublished {
		if req.AbandonFailed {
			r.refuse("seat_replace_progressed_evidence", "replacement binding is already published; run "+req.command()+" to finalize")
			return r
		}
		if view.generation != ticket.LaunchNonce || !executionProviderReadyForState(ticket, view.dead) {
			r.refuse("seat_replace_unfinished", "published seat replacement ticket is not acknowledged; inspect execution state")
			return r
		}
		if view.dead {
			if req.DryRun {
				r.refuse("seat_replace_exited_after_ack", "confirmed replacement exited after binding publication; rerun apply to clear the finalized attempt")
				return r
			}
			pendingConv, convErr := replacementConversation(req, "", ticket.LaunchNonce)
			if convErr != nil {
				r.refuse("conversation_unreadable", convErr.Error())
				return r
			}
			return finishFreshSeatReplacement(req, tmuxBackend, baseline, paneID, ticket.LaunchNonce, attempt.TargetRevision, pendingConv, r)
		}
		if req.DryRun {
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_finish_published", "would_finish_published", 0, false
			return r
		}
		pendingConv, convErr := replacementConversation(req, "", ticket.LaunchNonce)
		if convErr != nil {
			r.refuse("conversation_unreadable", convErr.Error())
			return r
		}
		return finishFreshSeatReplacement(req, tmuxBackend, baseline, paneID, ticket.LaunchNonce, attempt.TargetRevision, pendingConv, r)
	}

	// Case 2: Crash before respawnRetained executed (pane still dead at PreviousGeneration & ExitedAt).
	if view.dead && view.generation == attempt.PreviousGeneration && view.deadTime == attempt.ExitedAt {
		if req.AbandonFailed {
			r.refuse("no_failed_replace_to_abandon", "prior attempt never executed; run "+req.command()+" to roll back cleanly")
			return r
		}
		if req.DryRun {
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_rollback_clean", "would_rollback_clean", 0, false
			return r
		}
		lease, err := acquireLeaseWithPreflight(req.Root, ticket.LaunchNonce, req.Preflight, req.admission())
		if err != nil {
			r.refuse(seatLeaseErrorReason(err), seatLeaseErrorRemedy(err))
			return r
		}
		defer func() { _ = lease.Release() }()
		if err := lease.LockHandles(boundHandlesSorted(baseline)...); err != nil {
			r.refuse("handle_lock_unavailable", err.Error())
			return r
		}
		if err := restoreAttemptSnapshots(req.Root, lease, req.Handle, ticket.LaunchNonce, attempt.PriorTicket, attempt.PriorConversation, false); err != nil {
			r.refuse("seat_rollback_conflict", err.Error())
			return r
		}
		r.refuse("seat_op_aborted_clean", "previous seat replace attempt never executed and snapshots were restored cleanly; rerun "+req.command())
		return r
	}

	// Case 3: Dispatched and live at replacement generation (resume verification).
	if !view.dead && view.generation == ticket.LaunchNonce {
		if req.AbandonFailed {
			r.Target.StopState = "still_running"
			r.refuse("seat_live_or_unverified", fmt.Sprintf("replacement pane %s is still live; --abandon-failed never kills a live seat", paneID))
			return r
		}
		// Verify current declaration authority still matches attempt.Authority.
		amqExecutable, err := resolveLaunchAMQExecutable(req.AMQPath, req.ProjectRoot)
		if err != nil {
			r.refuse("amq_executable_unverified", err.Error())
			return r
		}
		_, _, freshDigest, _, _, planErr := buildSeatReplaceFreshPlan(req, req.Config, amqExecutable, ticket.LaunchNonce)
		if planErr != nil || freshDigest != attempt.Authority {
			r.refuse("launch_authority_changed", "outstanding replacement differs from the current declaration; restore .amq/launch.json before resuming verification")
			return r
		}
		if trusted, tErr := isSeatReplaceDigestTrusted(req.TrustStore, attempt.Authority); tErr != nil || !trusted {
			r.refuse("untrusted_config_digest", "outstanding replacement is no longer trusted; confirm trust before resuming verification")
			return r
		}
		if req.DryRun {
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_resume_verification", "would_resume_verification", 0, false
			return r
		}
		pendingConv, convErr := replacementConversation(req, "", ticket.LaunchNonce)
		if convErr != nil {
			r.refuse("conversation_unreadable", convErr.Error())
			return r
		}
		return finishFreshSeatReplacement(req, tmuxBackend, baseline, paneID, ticket.LaunchNonce, attempt.TargetRevision, pendingConv, r)
	}

	// Case 4: Retained pane is dead at replacement generation (v.dead && v.generation == ticket.LaunchNonce).
	if view.dead && view.generation == ticket.LaunchNonce {
		if executionProviderExitedProven(ticket) && ticket.LaunchNonce == r.SeatGeneration {
			if req.AbandonFailed {
				r.refuse("seat_replace_progressed_evidence", "replacement already acknowledged its conversation; run "+req.command()+" to finalize")
				return r
			}
			if req.DryRun {
				r.refuse("seat_replace_exited_after_ack", "replacement acknowledged its new conversation and then exited; rerun apply to finalize binding revision and clear the attempt")
				return r
			}
			pendingConv, convErr := replacementConversation(req, "", ticket.LaunchNonce)
			if convErr != nil {
				r.refuse("conversation_unreadable", convErr.Error())
				return r
			}
			return finishFreshSeatReplacement(req, tmuxBackend, baseline, paneID, ticket.LaunchNonce, attempt.TargetRevision, pendingConv, r)
		}
		// Unacknowledged dead replacement pane.
		if !req.AbandonFailed {
			remedy := fmt.Sprintf("pane %s exited unconfirmed (ticket=%s); inspect pane %s", paneID, ticket.State, paneID)
			if seatTicketAbandonable(ticket, r.SeatGeneration) {
				remedy += fmt.Sprintf(" and run amq launch seat replace --session %s --handle %s --abandon-failed to settle target only (siblings stay untouched)", req.Session, req.Handle)
			} else {
				remedy += "; ticket progressed beyond pending — inspect preserved evidence and conversation before reconciling"
			}
			r.refuse("seat_replace_exited_unconfirmed", remedy)
			return r
		}
		return executeAbandonFailed(req, tmuxBackend, baseline, paneID, &view, ticket, SeatSettlementAbandon, r)
	}

	r.refuse("seat_replace_unfinished", fmt.Sprintf("pane %s is in an unexpected state (dead=%t generation=%s); inspect before retrying", paneID, view.dead, view.generation))
	return r
}

func handleAbsentFreshAttempt(req SeatReplaceRequest, tmuxBackend *TmuxBackend, baseline BindingRecord, paneID string, ticket ExecutionTicket, r SeatReplaceResult) SeatReplaceResult {
	if FailedSeatTicketAbandonable(ticket, r.SeatGeneration) && !req.AbandonFailed {
		r.refuse("seat_replace_unfinished", fmt.Sprintf("replacement provider exec failed; run amq launch seat replace --session %s --handle %s --abandon-failed to settle target only (siblings stay untouched)", req.Session, req.Handle))
		return r
	}
	disposition := SeatSettlementSettleAbsent
	if req.AbandonFailed {
		disposition = SeatSettlementAbandon
	}
	return executeAbandonFailed(req, tmuxBackend, baseline, paneID, nil, ticket, disposition, r)
}

// FailedSeatTicketAbandonable identifies a provider spawn failure owned by
// the exact replacement generation. Its failed evidence is never discarded
// without an explicit --abandon-failed admission.
func FailedSeatTicketAbandonable(ticket ExecutionTicket, seatNonce string) bool {
	return ticket.LaunchNonce == seatNonce && (ticket.State == ExecutionPending || ticket.State == ExecutionSpawnAttempted) && ticket.Reason == "spawn_failed"
}

func stagedSeatTicketPending(ticket ExecutionTicket, seatNonce string) bool {
	return ticket.LaunchNonce == seatNonce && ticket.State == ExecutionPending
}

func seatTicketAbandonable(ticket ExecutionTicket, seatNonce string) bool {
	return stagedSeatTicketPending(ticket, seatNonce) || FailedSeatTicketAbandonable(ticket, seatNonce)
}

// replacementUnprogressed reports that conv holds nothing of the replacement
// seatNonce. A replacement that keeps the conversation stages no record, so conv
// is then still the prior one.
func replacementUnprogressed(conv ConversationRecord, seatNonce string, keep bool, prior *ConversationRecord) bool {
	if keep {
		return prior != nil && reflect.DeepEqual(conv, *prior)
	}
	return conv.State == CapturePending && conv.LaunchNonce == seatNonce
}

func executeAbandonFailed(req SeatReplaceRequest, tmuxBackend *TmuxBackend, baseline BindingRecord, paneID string, liveDeadView *tmuxSeatView, ticket ExecutionTicket, disposition string, r SeatReplaceResult) SeatReplaceResult {
	attempt := ticket.RecoveryAttempt
	// Joint unprogressed admissibility check: NEVER discard progressed provider evidence.
	if !seatTicketAbandonable(ticket, ticket.LaunchNonce) {
		reason := "seat_replace_unfinished"
		if req.AbandonFailed {
			reason = "seat_replace_progressed_evidence"
		}
		r.refuse(reason, fmt.Sprintf("replacement ticket progressed to %s; preserving ticket, conversation, and evidence untouched for operator reconciliation", ticket.State))
		return r
	}
	conv, hasConv, convErr := loadOptionalConversation(req.Root, req.Handle)
	if convErr != nil {
		r.refuse("conversation_unreadable", convErr.Error())
		return r
	}
	if !hasConv || !replacementUnprogressed(conv, ticket.LaunchNonce, attempt.KeepConversation, attempt.PriorConversation) {
		reason := "seat_replace_unfinished"
		if req.AbandonFailed {
			reason = "seat_replace_progressed_evidence"
		}
		r.refuse(reason, "replacement conversation is not in unprogressed pending state; preserving evidence untouched for operator reconciliation")
		return r
	}

	// Positive ownership & vacancy verification (zero sibling impact).
	if err := verifySiblingsPresentInTmux(req.Context, tmuxBackend, baseline, req.Handle); err != nil {
		r.refuse("layout_unverified", err.Error())
		return r
	}
	if liveDeadView != nil {
		if !liveDeadView.dead || liveDeadView.pane != paneID || liveDeadView.layout != baseline.LaunchNonce ||
			liveDeadView.handle != req.Handle || liveDeadView.generation != ticket.LaunchNonce ||
			strconv.Itoa(liveDeadView.serverPID) != parseTmuxEpoch(baseline) {
			r.refuse("seat_ownership_unverified", fmt.Sprintf("dead pane %s failed positive ownership verification", paneID))
			return r
		}
	}
	for _, holder := range ticket.seatProcesses() {
		if state, why := InspectHolder(holder); state != LeaseStale {
			r.refuse("seat_live_or_unverified", fmt.Sprintf("target process for %s (pid %d) is not proven exited (%s)", req.Handle, holder.PID, why))
			return r
		}
	}

	// Wake / --stop check before mutation.
	stopPlan, stopTargets, ok := preflightTargetVacancyOrStop(req, baseline, req.Handle, tmuxPaneResource(paneID), attempt.PriorTicket, &r)
	if !ok {
		return r
	}

	if req.DryRun {
		state, lErr := inspectLeaseLocked(req.Root)
		if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
			r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
			return r
		}
		if disposition == SeatSettlementAbandon {
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_abandon_failed", "would_abandon_failed", 0, false
		} else {
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_settle_absent", "would_settle_absent", 0, false
		}
		return r
	}

	// Build settlement record (surviving siblings vs sole-seat binding_absent).
	settlement := buildSeatOpSettlement(baseline, req.Handle, attempt.TargetRevision, disposition)
	journal, err := newSettlingAbsentJournal(req, baseline, attempt, ticket.LaunchNonce, tmuxPaneResource(paneID), settlement)
	if err != nil {
		r.refuse("journal_build_failed", err.Error())
		return r
	}

	lease, err := acquireLeaseWithPreflight(req.Root, ticket.LaunchNonce, req.Preflight, req.admission())
	if err != nil {
		r.refuse(seatLeaseErrorReason(err), seatLeaseErrorRemedy(err))
		return r
	}
	defer func() {
		if relErr := lease.Release(); relErr != nil && r.ExitCode == 0 {
			r.refuse("lease_release_failed", relErr.Error())
		}
	}()
	if err := lease.LockHandles(boundHandlesSorted(baseline)...); err != nil {
		r.refuse("handle_lock_unavailable", err.Error())
		return r
	}

	// Revalidate journal, binding/generation CAS, and unprogressed ticket under the lease.
	if _, hasJ, jErr := loadOptionalJournal(req.Root); jErr != nil || hasJ {
		r.refuse("launch_journal_unresolved", "launch journal appeared before lock acquisition; rerun to inspect current state")
		return r
	}
	liveBinding, bErr := LoadBinding(req.Root)
	if bErr != nil || !reflect.DeepEqual(liveBinding, baseline) {
		r.refuse("binding_changed", "launch binding changed before lock acquisition")
		return r
	}
	if req.Generation != "" && req.Generation != liveBinding.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before settling the failed seat")
		return r
	}
	liveTicket, hasLiveTicket, tErr := loadOptionalExecutionTicket(req.Root, req.Handle)
	if tErr != nil || !hasLiveTicket || liveTicket.LaunchNonce != ticket.LaunchNonce || !seatTicketAbandonable(liveTicket, ticket.LaunchNonce) {
		r.refuse("seat_replace_progressed_evidence", "replacement ticket changed before lock acquisition; preserving evidence untouched")
		return r
	}

	// Execute --stop wake retirement if needed.
	if req.Stop && stopPlan != nil {
		stopWait := req.Wait
		if stopWait == 0 {
			stopWait = DefaultCloseStopWait
		}
		stopCtx, cancel := context.WithTimeout(req.Context, stopWait)
		defer cancel()
		checkState := func() error {
			cur, bErr := LoadBinding(req.Root)
			if bErr != nil || !reflect.DeepEqual(cur, baseline) {
				return errors.New("launch binding changed during wake retirement")
			}
			return nil
		}
		_, wakeReason, wakeErr := stopPlan.Apply(stopCtx, stopTargets, checkState)
		r.Target.WakeState = stopTargets[0].WakeState
		if wakeErr != nil {
			if wakeReason == "" {
				wakeReason = "wake_retire_failed"
			}
			r.refuse(wakeReason, wakeErr.Error())
			return r
		}
	}

	// Step 1: Persist Phase: "settling_absent" journal BEFORE closing pane or modifying any file.
	if err := WriteJournal(req.Root, lease, journal); err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_settling_journal_written"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	return applySettlingAbsentSteps(req, tmuxBackend, lease, journal, r)
}

func preflightTargetVacancyOrStop(req SeatReplaceRequest, baseline BindingRecord, handle, resource string, priorTicket *ExecutionTicket, r *SeatReplaceResult) (StopSeatPlan, []LayoutCloseTarget, bool) {
	stopTargets := []LayoutCloseTarget{{Handle: handle, Resource: resource, Outcome: "not_attempted"}}
	if req.Stop {
		if req.PlanStopSeats == nil {
			r.refuse("runtime_unverified", "seat stop integration is unavailable")
			return nil, nil, false
		}
		stopWait := req.Wait
		if stopWait == 0 {
			stopWait = DefaultCloseStopWait
		}
		stopPlan, _, stopReason, err := req.PlanStopSeats(StopSeatsRequest{
			Root: req.Root, Binding: baseline, Targets: stopTargets, DryRun: req.DryRun, Wait: stopWait,
		})
		r.Target.WakeState = stopTargets[0].WakeState
		if err != nil {
			if stopReason == "" {
				stopReason = "wake_unverified"
			}
			r.refuse(stopReason, err.Error())
			return nil, nil, false
		}
		return stopPlan, stopTargets, true
	}
	if req.CheckTargetVacant != nil {
		if reason, rtErr := req.CheckTargetVacant(req.Root, handle); rtErr != nil {
			if reason == "" {
				reason = "runtime_unverified"
			}
			switch reason {
			case "wake_active_or_unverified":
				r.Target.WakeState = "still_active"
			case "seat_live_or_unverified":
				r.Target.StopState = "still_running"
			}
			r.refuse(reason, rtErr.Error())
			return nil, nil, false
		}
	}
	if req.CheckSeatRuntime != nil && priorTicket != nil {
		if _, rtErr := req.CheckSeatRuntime(*priorTicket, SeatExited); rtErr != nil {
			r.Target.WakeState = "still_active"
			r.refuse("wake_active_or_unverified", rtErr.Error())
			return nil, nil, false
		}
	}
	return nil, stopTargets, true
}

func validateSettlingAbsentBinding(wantGen string, op *SeatOpIntent, curBinding BindingRecord, hasBinding bool, r *SeatReplaceResult) bool {
	settlement := op.Settlement
	if hasBinding {
		r.setBindingGenerations(curBinding)
		if wantGen != "" && wantGen != curBinding.EffectiveGeneration() {
			r.refuse("generation_mismatch", "preview the current generation before resuming seat settlement")
			return false
		}
	} else {
		r.Binding = "absent"
		r.Generation = ""
		if wantGen != "" {
			r.refuse("generation_mismatch", "binding is already absent; rerun without a stale --if-generation")
			return false
		}
	}
	switch {
	case hasBinding && reflect.DeepEqual(curBinding, op.Baseline):
		return true
	case !settlement.BindingAbsent && hasBinding && settlement.SettledBinding != nil && reflect.DeepEqual(curBinding, *settlement.SettledBinding):
		return true
	case settlement.BindingAbsent && !hasBinding:
		return true
	default:
		r.refuse("binding_changed", "binding.json does not match the recorded settlement baseline or target")
		return false
	}
}

func reloadAndVerifySeatAuth(req SeatReplaceRequest, seatNonce, freshDigest string, authSnapshot seatAuthSnapshot, r *SeatReplaceResult) (ProjectConfig, plannedAgent, string, string, error) {
	reloadedCfg := req.Config
	if req.ReloadConfig != nil {
		var err error
		reloadedCfg, err = req.ReloadConfig()
		if err != nil {
			return ProjectConfig{}, plannedAgent{}, "", "launch_authority_changed", fmt.Errorf("re-read .amq/launch.json: %w", err)
		}
	}
	reloadedAMQ, err := resolveLaunchAMQExecutable(req.AMQPath, req.ProjectRoot)
	if err != nil {
		return ProjectConfig{}, plannedAgent{}, "", "launch_authority_changed", err
	}
	candidateReq := req
	originalCfg := reloadedCfg
	if req.ModelEdit != nil && !req.ModelEdit.Written {
		reloadedCfg.Agents = slices.Clone(originalCfg.Agents)
		for i := range reloadedCfg.Agents {
			reloadedCfg.Agents[i].Command = slices.Clone(originalCfg.Agents[i].Command)
			reloadedCfg.Agents[i].Env = maps.Clone(originalCfg.Agents[i].Env)
		}
		agent, found := findDeclaredAgent(reloadedCfg, req.Handle)
		if !found || !slices.Equal(agent.Command, req.ModelEdit.OriginalCommand) {
			return ProjectConfig{}, plannedAgent{}, "", "launch_authority_changed", errors.New("approved model declaration differs from the original invocation; retry")
		}
		var candidateErr error
		reloadedCfg, candidateErr = replaceDeclaredCommand(reloadedCfg, req.Handle, req.ModelEdit.Command)
		if candidateErr != nil {
			return ProjectConfig{}, plannedAgent{}, "", "launch_authority_changed", candidateErr
		}
		candidateReq.Config = reloadedCfg
	}
	_, targetPlanned, reloadedDigest, reloadedSnapshot, _, reloadErr := buildSeatReplaceFreshPlan(candidateReq, reloadedCfg, reloadedAMQ, seatNonce)
	if reloadErr == nil && req.KeepConversation {
		reloadErr = validateKeepConversationPreflight(&candidateReq, *req.KeepConversationPrevious, targetPlanned)
	}
	if reloadErr != nil || reloadedDigest != freshDigest || !reflect.DeepEqual(reloadedSnapshot, authSnapshot) {
		return ProjectConfig{}, plannedAgent{}, "", "launch_authority_changed", errors.New("launch declaration or executable identities changed before apply; retry")
	}
	approval := r.trustApproval
	currentTrust, trustFound, trustLegacy, trustErr := readSeatReplaceTrustRecord(req.TrustStore)
	if trustErr != nil || approval == nil || approval.digest != reloadedDigest ||
		trustFound != approval.previousFound || trustLegacy != approval.previousLegacy ||
		!reflect.DeepEqual(currentTrust, approval.previous) {
		return ProjectConfig{}, plannedAgent{}, "", "untrusted_config_digest", errors.New("trust record changed before apply; retry")
	}
	if req.ModelEdit != nil && !req.ModelEdit.Written {
		edit, updated, writeErr := writeApprovedModelDeclaration(*req.ModelEdit, originalCfg, seatNonce)
		if writeErr != nil {
			return ProjectConfig{}, plannedAgent{}, "", "declaration_edit_failed", writeErr
		}
		refreshModelEditResult(r, &edit)
		reloadedCfg = updated
	}
	return reloadedCfg, targetPlanned, reloadedAMQ, "", nil
}

func settlingTargetResource(op *SeatOpIntent) string {
	if op.NewResource != "" {
		return op.NewResource
	}
	return op.OldResource
}

func refuseFailedSeatWithoutAbandon(req SeatReplaceRequest, op *SeatOpIntent, r *SeatReplaceResult) bool {
	ticket, hasTicket, err := loadOptionalExecutionTicket(req.Root, op.Handle)
	if err != nil {
		r.refuse("ticket_unverified", err.Error())
		return true
	}
	if !hasTicket || !FailedSeatTicketAbandonable(ticket, op.SeatNonce) || req.AbandonFailed || op.abandonConsented() {
		return false
	}
	r.refuse("seat_replace_unfinished", fmt.Sprintf("replacement provider exec failed; run amq launch seat replace --session %s --handle %s --abandon-failed to settle target only (siblings stay untouched)", req.Session, op.Handle))
	return true
}

func resumeSettlingAbsentSeatOp(req SeatReplaceRequest, journal LaunchJournal, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	settlement := op.Settlement
	targetRes := settlingTargetResource(op)
	r.setBackend(op.Baseline.Backend)
	r.setBindingGenerations(op.Baseline)
	r.SeatGeneration = op.SeatNonce
	r.Target.PreviousResource = op.OldResource
	r.Target.Resource = targetRes
	r.SiblingsUntouched = siblingHandlesSorted(op.Baseline, op.Handle)

	// Accept live binding.json matching Baseline, *SettledBinding (!BindingAbsent),
	// OR absent (BindingAbsent == true), and enforce --if-generation CAS against
	// the live binding state (including after Step 5 publication or unlink).
	curBinding, hasBinding, bErr := loadOptionalBinding(req.Root)
	if bErr != nil {
		r.refuse("binding_unreadable", bErr.Error())
		return r
	}
	if !validateSettlingAbsentBinding(req.Generation, op, curBinding, hasBinding, &r) {
		return r
	}

	tmuxBackend, ok := req.Backends[LauncherTMux].(*TmuxBackend)
	if !ok || tmuxBackend == nil {
		r.refuse("backend_unsupported", "tmux backend is unavailable")
		return r
	}
	if err := tmuxBackend.validateBindingContext(op.Baseline); err != nil {
		r.refuse("backend_unverified", err.Error())
		return r
	}
	paneID, ok := parseTmuxPaneResource(targetRes)
	if !ok {
		r.refuse("invalid_bound_resource", fmt.Sprintf("invalid resource %q in settlement journal", targetRes))
		return r
	}

	// Independent caller check across all baseline bound seats.
	allHandles := boundHandlesSorted(op.Baseline)
	if err := verifyCallerOutsideBoundSeats(req.Root, op.Baseline, allHandles); err != nil {
		r.refuse("caller_in_target_session", err.Error())
		return r
	}
	if req.CheckCaller != nil {
		if reason, rtErr := req.CheckCaller(req.Root, allHandles); rtErr != nil {
			if reason == "" {
				reason = "runtime_unverified"
			}
			r.refuse(reason, rtErr.Error())
			return r
		}
	}

	// Verify surviving siblings remain intact when !BindingAbsent.
	if !settlement.BindingAbsent {
		if err := verifySiblingsPresentInTmux(req.Context, tmuxBackend, op.Baseline, op.Handle); err != nil {
			r.refuse("layout_unverified", err.Error())
			return r
		}
	}

	// Verify target ticket & conversation admissibility on retry (unprogressed or already settled).
	if refuseFailedSeatWithoutAbandon(req, op, &r) {
		return r
	}
	if err := verifySettlingAbsentArtifactsAdmissible(req.Root, op, req.AbandonFailed || op.abandonConsented()); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
		return r
	}

	// If target pane is still present (crash between Step 1 and Step 2), verify positive
	// ownership + fresh vacancy evidence (holders + wake/--stop preflight) before closing it.
	var stopPlan StopSeatPlan
	var stopTargets []LayoutCloseTarget
	paneStillPresent := false
	if view, vErr := tmuxBackend.recordedPane(req.Context, op.Baseline, paneID); vErr == nil {
		paneStillPresent = true
		if !view.dead || view.pane != paneID || view.layout != op.Baseline.LaunchNonce ||
			view.handle != op.Handle || view.generation != op.SeatNonce ||
			strconv.Itoa(view.serverPID) != parseTmuxEpoch(op.Baseline) {
			r.refuse("seat_ownership_unverified", fmt.Sprintf("pane %s failed positive ownership/vacancy check during settlement retry", paneID))
			return r
		}
		if curTicket, hasTicket, tErr := loadOptionalExecutionTicket(req.Root, op.Handle); tErr != nil {
			r.refuse("ticket_unverified", tErr.Error())
			return r
		} else if hasTicket {
			for _, holder := range curTicket.seatProcesses() {
				if state, why := InspectHolder(holder); state != LeaseStale {
					r.refuse("seat_live_or_unverified", fmt.Sprintf("target process for %s (pid %d) is not proven exited (%s)", op.Handle, holder.PID, why))
					return r
				}
			}
		}
		var ok bool
		stopPlan, stopTargets, ok = preflightTargetVacancyOrStop(req, op.Baseline, op.Handle, targetRes, op.PriorTicket, &r)
		if !ok {
			return r
		}
	} else {
		if moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(req.Context, op.Baseline, paneID); absErr != nil || moved {
			r.refuse("seat_leaf_moved", fmt.Sprintf("pane %s is not proven globally absent", paneID))
			return r
		}
	}

	if req.DryRun {
		state, lErr := inspectLeaseLocked(req.Root)
		if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
			r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
			return r
		}
		if req.AbandonFailed || settlement.Disposition == SeatSettlementAbandon {
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_abandon_failed", "would_abandon_failed", 0, false
		} else {
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_settle_absent", "would_settle_absent", 0, false
		}
		return r
	}

	lease, err := acquireLeaseWithPreflight(req.Root, op.SeatNonce, req.Preflight, req.admission())
	if err != nil {
		r.refuse(seatLeaseErrorReason(err), seatLeaseErrorRemedy(err))
		return r
	}
	defer func() {
		if relErr := lease.Release(); relErr != nil && r.ExitCode == 0 {
			r.refuse("lease_release_failed", relErr.Error())
		}
	}()
	if err := lease.LockHandles(boundHandlesSorted(op.Baseline)...); err != nil {
		r.refuse("handle_lock_unavailable", err.Error())
		return r
	}

	// Revalidate journal, live binding/generation CAS, and target artifacts under the lease
	// before applying any settlement mutation.
	liveJournal, hasLiveJournal, jErr := loadOptionalJournal(req.Root)
	if jErr != nil || !hasLiveJournal || !reflect.DeepEqual(liveJournal, journal) {
		r.refuse("launch_journal_unresolved", "launch settlement journal changed before lock acquisition; rerun to inspect current state")
		return r
	}
	liveBinding, hasLiveBinding, bErr := loadOptionalBinding(req.Root)
	if bErr != nil {
		r.refuse("binding_unreadable", bErr.Error())
		return r
	}
	if !validateSettlingAbsentBinding(req.Generation, liveJournal.SeatOp, liveBinding, hasLiveBinding, &r) {
		return r
	}
	liveJournal, err = recordSettlingAbsentAbandonConsent(req, lease, liveJournal)
	if err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}
	if err := verifySettlingAbsentArtifactsAdmissible(req.Root, liveJournal.SeatOp, liveJournal.SeatOp.abandonConsented()); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
		return r
	}
	if paneStillPresent {
		if req.Stop && stopPlan != nil {
			stopWait := req.Wait
			if stopWait == 0 {
				stopWait = DefaultCloseStopWait
			}
			stopCtx, cancel := context.WithTimeout(req.Context, stopWait)
			defer cancel()
			checkState := func() error {
				curJ, hasJ, cErr := loadOptionalJournal(req.Root)
				if cErr != nil || !hasJ || !reflect.DeepEqual(curJ, liveJournal) {
					return errors.New("launch settlement journal changed during wake retirement")
				}
				curB, hasB, cbErr := loadOptionalBinding(req.Root)
				if cbErr != nil || hasB != hasLiveBinding || (hasB && !reflect.DeepEqual(curB, liveBinding)) {
					return errors.New("launch binding changed during wake retirement")
				}
				return nil
			}
			_, wakeReason, wakeErr := stopPlan.Apply(stopCtx, stopTargets, checkState)
			r.Target.WakeState = stopTargets[0].WakeState
			if wakeErr != nil {
				if wakeReason == "" {
					wakeReason = "wake_retire_failed"
				}
				r.refuse(wakeReason, wakeErr.Error())
				return r
			}
		} else {
			if _, _, ok := preflightTargetVacancyOrStop(req, liveJournal.SeatOp.Baseline, liveJournal.SeatOp.Handle, settlingTargetResource(liveJournal.SeatOp), liveJournal.SeatOp.PriorTicket, &r); !ok {
				return r
			}
		}
	}
	return applySettlingAbsentSteps(req, tmuxBackend, lease, liveJournal, r)
}

func applySettlingAbsentSteps(req SeatReplaceRequest, tmuxBackend *TmuxBackend, lease *Lease, journal LaunchJournal, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	settlement := op.Settlement
	targetRes := settlingTargetResource(op)
	paneID, _ := parseTmuxPaneResource(targetRes)

	// Step 2: Close ONLY the positively verified vacant dead target pane if still present.
	if view, vErr := tmuxBackend.recordedPane(req.Context, op.Baseline, paneID); vErr == nil {
		if !view.dead || view.pane != paneID || view.layout != op.Baseline.LaunchNonce ||
			view.handle != op.Handle || view.generation != op.SeatNonce ||
			strconv.Itoa(view.serverPID) != parseTmuxEpoch(op.Baseline) {
			r.refuse("seat_ownership_unverified", fmt.Sprintf("dead pane %s failed positive ownership verification", paneID))
			return r
		}
		if err := tmuxBackend.closeDeadSeatPane(req.Context, view, op.Handle); err != nil {
			var stateChanged *seatPaneStateChangedError
			if errors.As(err, &stateChanged) {
				r.refuse("seat_state_changed", stateChanged.Error())
				return r
			}
			r.refuse("seat_close_failed", err.Error())
			return r
		}
	}
	if moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(req.Context, op.Baseline, paneID); absErr != nil || moved {
		r.refuse("seat_close_unconfirmed", fmt.Sprintf("pane %s is not confirmed globally absent", paneID))
		return r
	}
	if op.NewResource != "" && op.OldResource != "" && op.OldResource != op.NewResource {
		if oldPaneID, ok := parseTmuxPaneResource(op.OldResource); ok {
			if moved, absErr := tmuxBackend.verifyPaneAbsentGlobally(req.Context, op.Baseline, oldPaneID); absErr != nil || moved {
				r.refuse("seat_close_unconfirmed", fmt.Sprintf("old pane %s is not confirmed globally absent", oldPaneID))
				return r
			}
		}
	}
	if err := callCrashHook(req.CrashHook, "seat_settling_pane_closed"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	if op.Settlement != nil && op.Settlement.Disposition != SeatSettlementAbandon {
		curTicket, hasT, tErr := loadOptionalExecutionTicket(req.Root, op.Handle)
		if tErr != nil {
			r.refuse("ticket_unverified", tErr.Error())
			return r
		} else if hasT && FailedSeatTicketAbandonable(curTicket, op.SeatNonce) {
			r.refuse("seat_replace_unfinished", fmt.Sprintf("replacement provider exec failed; run amq launch seat replace --session %s --handle %s --abandon-failed to settle target only (siblings stay untouched)", req.Session, op.Handle))
			return r
		}
	}

	// Step 3: Idempotently restore PriorConversation.
	if err := restoreConversationSnapshot(req.Root, lease, op.Handle, op.SeatNonce, op.PriorConversation); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
		return r
	}

	// Step 4: Idempotently unlink the unprogressed ExecutionPending ticket for SeatNonce.
	if err := unlinkAbandonableSeatTicket(req.Root, lease, op.Handle, op.SeatNonce, op.abandonConsented()); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
		return r
	}

	// Step 5: Idempotently publish SettledBinding or unlink binding.json (sole seat).
	curBinding, hasBinding, bErr := loadOptionalBinding(req.Root)
	if bErr != nil {
		r.refuse("binding_unreadable", bErr.Error())
		return r
	}
	if settlement.BindingAbsent {
		if hasBinding {
			if !reflect.DeepEqual(curBinding, op.Baseline) {
				r.refuse("binding_changed", "binding changed before sole-seat unlink")
				return r
			}
			if err := unlinkBindingUnderLease(req.Root, lease); err != nil {
				r.refuse("binding_remove_failed", err.Error())
				return r
			}
		}
		r.Binding = "removed"
		r.Generation = ""
	} else {
		if !hasBinding {
			r.refuse("binding_changed", "binding disappeared before settlement publication")
			return r
		}
		if !reflect.DeepEqual(curBinding, *settlement.SettledBinding) {
			if !reflect.DeepEqual(curBinding, op.Baseline) {
				r.refuse("binding_changed", "binding changed before settlement publication")
				return r
			}
			if err := WriteBinding(req.Root, lease, *settlement.SettledBinding); err != nil {
				r.refuse("binding_write_failed", err.Error())
				return r
			}
		}
		r.Binding = "updated"
		r.Generation = op.TargetRevision
	}
	if err := callCrashHook(req.CrashHook, "seat_settling_binding_published"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Step 6: Clear journal and return outcome governed unconditionally by Settlement.Disposition.
	if err := ClearJournal(req.Root, lease, journal); err != nil {
		r.refuse("journal_clear_failed", err.Error())
		return r
	}
	if settlement.Disposition == SeatSettlementAbandon {
		r.Outcome = "abandoned_failed"
		r.Reason = "abandoned_failed"
		r.ExitCode = 0
		r.ActionRequired = false
		r.Remedy = nil
		r.Warning = settledSeatRestart(req.Session, op)
		return r
	}
	r.refuse("seat_replace_settled_absent", fmt.Sprintf("target pane %s vanished before progress; prior conversation restored and binding settled; %s", paneID, settledSeatRestart(req.Session, op)))
	return r
}

// settledSeatRestart names the launch that opens a settled tmux seat again. The
// settlement took the seat out of the binding, so a replacement refuses it.
func settledSeatRestart(session string, op *SeatOpIntent) string {
	command := []string{"amq", "launch", "--session", session, "--launcher", LauncherTMux}
	if !op.Settlement.BindingAbsent {
		command = append(command, "--on-live", OnLiveKeep)
	}
	return "to start " + op.Handle + " again, run " + commandLine("", nil, command)
}

// recordSettlingAbsentAbandonConsent upgrades an ordinary settling_absent
// journal to the Abandon disposition when the operator reruns with
// --abandon-failed. The consent is written under the lease before the
// post-lease artifact recheck, so every later check and the ticket unlink read
// consent from the journal only. Consent outlives a refused or interrupted run:
// if a later check in this run refuses (conversation load, holder liveness,
// wake) or the run crashes before the ticket unlink, the consent stays in the
// journal and the next plain rerun finishes the abandon. The settlement is
// copied from the journal's own settlement so it cannot drift from the creator;
// only Disposition is set to Abandon. It returns the journal to use downstream.
func recordSettlingAbsentAbandonConsent(req SeatReplaceRequest, lease *Lease, liveJournal LaunchJournal) (LaunchJournal, error) {
	if !req.AbandonFailed || liveJournal.SeatOp.abandonConsented() {
		return liveJournal, nil
	}
	op := liveJournal.SeatOp
	settling := liveJournal
	settlingOp := *op
	settlement := *op.Settlement
	settlement.Disposition = SeatSettlementAbandon
	settlingOp.Settlement = &settlement
	settling.SeatOp = &settlingOp
	if err := WriteJournal(req.Root, lease, settling); err != nil {
		return liveJournal, err
	}
	return settling, nil
}

func buildSeatOpSettlement(baseline BindingRecord, handle, targetRev, disposition string) *SeatOpSettlement {
	siblings := siblingHandlesSorted(baseline, handle)
	if len(siblings) == 0 {
		return &SeatOpSettlement{Disposition: disposition, BindingAbsent: true}
	}
	settled := baseline
	settled.Revision = targetRev
	kept := make([]ResourceIdentity, 0, len(baseline.Resources.Resources))
	for _, res := range baseline.Resources.Resources {
		if res.Agent == handle {
			continue
		}
		kept = append(kept, res)
	}
	settled.Resources = ResourceIdentitySet{Version: baseline.Resources.Version, Resources: kept}
	return &SeatOpSettlement{Disposition: disposition, SettledBinding: &settled}
}

func newSettlingAbsentJournal(req SeatReplaceRequest, baseline BindingRecord, attempt *TmuxSeatAttempt, seatNonce, oldResource string, settlement *SeatOpSettlement) (LaunchJournal, error) {
	projectPath, projectPhysical, err := canonicalDirectory(req.ProjectRoot)
	if err != nil {
		return LaunchJournal{}, err
	}
	rootPath, rootPhysical, err := canonicalDirectory(req.Root.Base())
	if err != nil {
		return LaunchJournal{}, err
	}
	return LaunchJournal{
		BootID:           baseline.BootID,
		Version:          JournalVersion,
		Phase:            JournalIntent,
		ProjectIdentity:  projectPath,
		RootIdentity:     rootPath,
		ProjectPhysical:  projectPhysical,
		RootPhysical:     rootPhysical,
		Session:          req.Session,
		Backend:          baseline.Backend,
		Profile:          baseline.Profile,
		HostIdentity:     baseline.HostIdentity,
		InstanceIdentity: baseline.InstanceIdentity,
		LaunchNonce:      seatNonce,
		CreatedAt:        time.Now().UTC(),
		SeatOp: &SeatOpIntent{
			Operation:         SeatOpReplace,
			Handle:            req.Handle,
			Phase:             SeatOpPhaseSettlingAbsent,
			Baseline:          baseline,
			PriorTicket:       attempt.PriorTicket,
			PriorConversation: attempt.PriorConversation,
			TargetRevision:    attempt.TargetRevision,
			SeatNonce:         seatNonce,
			OldResource:       oldResource,
			Settlement:        settlement,
			KeepConversation:  attempt.KeepConversation,
		},
	}, nil
}

func verifySettlingAbsentArtifactsAdmissible(root *fsq.DeliveryRoot, op *SeatOpIntent, abandon bool) error {
	ticket, hasTicket, err := loadOptionalExecutionTicket(root, op.Handle)
	if err != nil {
		return err
	}
	if hasTicket {
		stagedPending := stagedSeatTicketPending(ticket, op.SeatNonce)
		failedAbandon := abandon && FailedSeatTicketAbandonable(ticket, op.SeatNonce)
		exactPrior := op.PriorTicket != nil && reflect.DeepEqual(ticket, *op.PriorTicket)
		if !stagedPending && !failedAbandon && !exactPrior {
			return fmt.Errorf("ticket for %s is in state %q (nonce %s), not staged, explicitly abandoned, or exact prior snapshot", op.Handle, ticket.State, ticket.LaunchNonce)
		}
	}
	conv, hasConv, err := loadOptionalConversation(root, op.Handle)
	if err != nil {
		return err
	}
	if op.PriorConversation == nil {
		if hasConv && (conv.State != CapturePending || conv.LaunchNonce != op.SeatNonce) {
			return fmt.Errorf("conversation for %s progressed beyond staged pending", op.Handle)
		}
	} else if hasConv {
		if !reflect.DeepEqual(conv, *op.PriorConversation) && (conv.State != CapturePending || conv.LaunchNonce != op.SeatNonce) {
			return fmt.Errorf("conversation for %s matches neither prior snapshot nor staged pending", op.Handle)
		}
	}
	return nil
}

func requireLeaseHandleLock(lease *Lease, handle string) error {
	if lease == nil || !slices.Contains(lease.LockedHandles(), handle) {
		return fmt.Errorf("handle lock for %s is not held", handle)
	}
	return nil
}

// restoreAttemptSnapshots restores PriorConversation FIRST, then PriorTicket,
// because executions/<handle>.json carries the durable PriorConversation snapshot.
func restoreAttemptSnapshots(root *fsq.DeliveryRoot, lease *Lease, handle, seatNonce string, priorTicket *ExecutionTicket, priorConv *ConversationRecord, abandon bool) error {
	if err := restoreConversationSnapshot(root, lease, handle, seatNonce, priorConv); err != nil {
		return err
	}
	return restoreExecutionTicketSnapshot(root, lease, handle, seatNonce, priorTicket, abandon)
}

func restoreConversationSnapshot(root *fsq.DeliveryRoot, lease *Lease, handle, seatNonce string, prior *ConversationRecord) error {
	if err := lease.authorizeWrite(root); err != nil {
		return err
	}
	if err := requireLeaseHandleLock(lease, handle); err != nil {
		return err
	}
	current, exists, err := loadOptionalConversation(root, handle)
	if err != nil {
		return err
	}
	if prior == nil {
		if !exists {
			return nil
		}
		if current.State != CapturePending || current.LaunchNonce != seatNonce {
			return fmt.Errorf("conversation for %s progressed beyond staged pending", handle)
		}
		return removeConversationFile(root, handle)
	}
	if exists && reflect.DeepEqual(current, *prior) {
		return nil
	}
	if exists && (current.State != CapturePending || current.LaunchNonce != seatNonce) {
		return fmt.Errorf("conversation for %s progressed beyond staged pending", handle)
	}
	return writeConversationUncheckedNonce(root, lease, *prior)
}

func restoreExecutionTicketSnapshot(root *fsq.DeliveryRoot, lease *Lease, handle, seatNonce string, prior *ExecutionTicket, abandon bool) error {
	if err := lease.authorizeWrite(root); err != nil {
		return err
	}
	if err := requireLeaseHandleLock(lease, handle); err != nil {
		return err
	}
	current, exists, err := loadOptionalExecutionTicket(root, handle)
	if err != nil {
		return err
	}
	if prior == nil {
		if !exists {
			return nil
		}
		if !stagedSeatTicketPending(current, seatNonce) && (!abandon || !FailedSeatTicketAbandonable(current, seatNonce)) {
			return fmt.Errorf("execution ticket for %s progressed beyond staged pending", handle)
		}
		return removeExecutionTicketFile(root, handle)
	}
	if exists && reflect.DeepEqual(current, *prior) {
		return nil
	}
	if exists && !stagedSeatTicketPending(current, seatNonce) && (!abandon || !FailedSeatTicketAbandonable(current, seatNonce)) {
		return fmt.Errorf("execution ticket for %s progressed beyond staged pending", handle)
	}
	return writeExecutionTicketUncheckedNonce(root, lease, *prior)
}

func unlinkAbandonableSeatTicket(root *fsq.DeliveryRoot, lease *Lease, handle, seatNonce string, abandon bool) error {
	if err := lease.authorizeWrite(root); err != nil {
		return err
	}
	if err := requireLeaseHandleLock(lease, handle); err != nil {
		return err
	}
	current, exists, err := loadOptionalExecutionTicket(root, handle)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	if !seatTicketAbandonable(current, seatNonce) || (FailedSeatTicketAbandonable(current, seatNonce) && !abandon) {
		return fmt.Errorf("execution ticket for %s progressed beyond failed-seat abandonment", handle)
	}
	return removeExecutionTicketFile(root, handle)
}

func writeConversationUncheckedNonce(root *fsq.DeliveryRoot, lease *Lease, record ConversationRecord) error {
	if err := lease.authorizeWrite(root); err != nil {
		return err
	}
	if err := requireLeaseHandleLock(lease, record.Handle); err != nil {
		return err
	}
	if err := record.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = root.WriteFileAtomic(conversationDir, record.Handle+".json", data, 0o600)
	return err
}

func writeExecutionTicketUncheckedNonce(root *fsq.DeliveryRoot, lease *Lease, ticket ExecutionTicket) error {
	if err := lease.authorizeWrite(root); err != nil {
		return err
	}
	if err := requireLeaseHandleLock(lease, ticket.Handle); err != nil {
		return err
	}
	if err := ticket.Validate(); err != nil {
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

func removeConversationFile(root *fsq.DeliveryRoot, handle string) error {
	dir, err := openStateSubdir(root, "meta", "launch", "conversations")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	if err := dir.Remove(handle + ".json"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return dir.SyncDir(".")
}

func removeExecutionTicketFile(root *fsq.DeliveryRoot, handle string) error {
	dir, err := openStateSubdir(root, "meta", "launch", "executions")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	if err := dir.Remove(handle + ".json"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return dir.SyncDir(".")
}

func unlinkBindingUnderLease(root *fsq.DeliveryRoot, lease *Lease) error {
	if err := lease.authorizeWrite(root); err != nil {
		return err
	}
	dir, err := closeStateDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	// Unlike CloseLayout, this unlink represents no close. Retain only
	// consultant allocation history, without a timestamp or resumable identities.
	var binding *BindingRecord
	if current, present, err := loadOptionalBinding(root); err != nil {
		return err
	} else if present {
		binding = &current
	}
	var journal *LaunchJournal
	if current, present, err := loadOptionalJournal(root); err != nil {
		return err
	} else if present {
		journal = &current
	}
	history := readConsultantHistory(binding, journal, nil)
	if history.highWater == 0 {
		// No consultant history: keep the old unlink behavior, including
		// deletion of unreadable close evidence.
		if err := dir.Remove(lastCloseFilename); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else {
		var closed *closeRecord
		if current, err := readLastClose(dir); err == nil {
			closed = &current
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		history = readConsultantHistory(binding, journal, closed)
		if _, err := writeMarkOnlyClose(dir, history); err != nil {
			return err
		}
	}
	if err := dir.Remove(bindingFilename); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return dir.SyncDir(".")
}

func openStateSubdir(root *fsq.DeliveryRoot, parts ...string) (*fsq.DeliveryRoot, error) {
	cur := root
	var opened []*fsq.DeliveryRoot
	for _, part := range parts {
		next, err := cur.OpenDirectChild(part)
		if err != nil {
			for i := len(opened) - 1; i >= 0; i-- {
				_ = opened[i].Close()
			}
			return nil, err
		}
		opened = append(opened, next)
		cur = next
	}
	for i := 0; i < len(opened)-1; i++ {
		_ = opened[i].Close()
	}
	return cur, nil
}

func loadOptionalExecutionTicket(root *fsq.DeliveryRoot, handle string) (ExecutionTicket, bool, error) {
	t, err := LoadExecutionTicket(root, handle)
	if errors.Is(err, os.ErrNotExist) {
		return ExecutionTicket{}, false, nil
	}
	if err != nil {
		return ExecutionTicket{}, false, err
	}
	return t, true, nil
}

func loadOptionalConversation(root *fsq.DeliveryRoot, handle string) (ConversationRecord, bool, error) {
	c, err := LoadConversation(root, handle)
	if errors.Is(err, os.ErrNotExist) {
		return ConversationRecord{}, false, nil
	}
	if err != nil {
		return ConversationRecord{}, false, err
	}
	return c, true, nil
}

func findBoundResource(binding BindingRecord, handle string) (ResourceIdentity, int) {
	var found ResourceIdentity
	count := 0
	for _, res := range binding.Resources.Resources {
		if res.Agent == handle {
			found = res
			count++
		}
	}
	return found, count
}

func findDeclaredAgent(cfg ProjectConfig, handle string) (ProjectAgentConfig, bool) {
	for _, a := range cfg.Agents {
		if a.Handle == handle {
			return a, true
		}
	}
	return ProjectAgentConfig{}, false
}

func verifyCallerOutsideBoundSeats(root *fsq.DeliveryRoot, binding BindingRecord, handles []string) error {
	for _, h := range handles {
		ticket, ok, err := loadOptionalExecutionTicket(root, h)
		if err != nil || !ok {
			continue
		}
		for _, holder := range ticket.seatProcesses() {
			if RunsUnderProcess(holder) {
				return fmt.Errorf("run amq launch seat from outside the target session (caller is inside seat %s)", h)
			}
		}
	}
	return nil
}

func validateSeatTicketForBinding(root *fsq.DeliveryRoot, b BindingRecord, target ResourceIdentity, ticket ExecutionTicket) error {
	path, identity, err := canonicalDirectory(root.Base())
	if err != nil || path != ticket.SessionRoot || identity != ticket.SessionIdentity ||
		ticket.Handle != target.Agent || ticket.Backend != b.Backend || ticket.Profile != b.Profile {
		return fmt.Errorf("execution identity mismatch for %s", target.Agent)
	}
	layout := ticket.LaunchNonce
	resource := target.OpaqueID
	if ticket.TmuxPane != nil {
		layout = ticket.TmuxPane.LayoutNonce
		resource = tmuxPaneResource(ticket.TmuxPane.Pane)
	} else if ticket.RexSeat != nil {
		layout = ticket.RexSeat.Layout
		if ticket.RexSeat.Block != "" {
			resource = rexBlockPrefix + ticket.RexSeat.Block
		}
		if winID, _, wErr := parseRexWindowResource(b); wErr == nil && ticket.RexSeat.Window != "" && ticket.RexSeat.Window != winID {
			return fmt.Errorf("execution rex window differs for %s", target.Agent)
		}
		if ticket.RexSeat.Instance != "" && rexInstancePrefix+ticket.RexSeat.Instance != b.InstanceIdentity && !rexRestoredSeat(b, ticket) {
			return fmt.Errorf("execution rex server generation differs for %s", target.Agent)
		}
	} else if ticket.GhosttySeat != nil {
		layout = ticket.GhosttySeat.Layout
		if ticket.GhosttySeat.Terminal != "" {
			resource = ghosttyTerminalPrefix + ticket.GhosttySeat.Terminal
		}
	} else if ticket.CmuxSeat != nil {
		layout = ticket.CmuxSeat.Layout
		if ticket.CmuxSeat.Surface != "" {
			resource = cmuxSurfacePrefix + ticket.CmuxSeat.Surface
		}
		if wsID, _, wErr := parseCmuxWorkspaceResource(b); wErr == nil && ticket.CmuxSeat.Workspace != "" && ticket.CmuxSeat.Workspace != wsID {
			return fmt.Errorf("execution cmux workspace differs for %s", target.Agent)
		}
	} else if ticket.SeatLayoutNonce != "" {
		layout = ticket.SeatLayoutNonce
		if ticket.SeatResource != "" {
			resource = ticket.SeatResource
		}
	}
	if layout != b.LaunchNonce || !strings.EqualFold(resource, target.OpaqueID) {
		return fmt.Errorf("execution layout generation or resource differs for %s", target.Agent)
	}
	return nil
}

func verifySiblingsPresentInTmux(ctx context.Context, b *TmuxBackend, binding BindingRecord, targetHandle string) error {
	siblings := siblingHandlesSorted(binding, targetHandle)
	if len(siblings) == 0 {
		return nil
	}
	if err := b.validateBindingContext(binding); err != nil {
		return err
	}
	if b.recordedServerEnded(ctx, binding) {
		return nil // each pane ended with its server
	}
	// Check that every sibling pane that still exists belongs to this layout and
	// agent.
	paneByHandle := make(map[string]string, len(siblings))
	for _, res := range binding.Resources.Resources {
		if res.Agent == "" || res.Agent == targetHandle {
			continue
		}
		pane, ok := parseTmuxPaneResource(res.OpaqueID)
		if !ok {
			return fmt.Errorf("sibling %s has invalid bound tmux resource %q", res.Agent, res.OpaqueID)
		}
		paneByHandle[res.Agent] = pane
	}
	epoch := parseTmuxEpoch(binding)
	for _, h := range siblings {
		pane := paneByHandle[h]
		qCtx, cancel := context.WithTimeout(ctx, backendCommandTimeout)
		out, err := b.run(qCtx, b.args("display-message", "-p", "-t", pane,
			tmuxFormat("pane_id", "@amq_pane_agent", tmuxPaneNonceOption, "pid"))...)
		cancel()
		if err != nil || !strings.HasPrefix(out, pane+tmuxFieldSeparator) {
			// A pane that is gone from this tmux server ended with its program. It
			// does not block the replacement of another ended seat.
			if present, absentErr := b.verifyPaneAbsentGlobally(ctx, binding, pane); absentErr == nil && !present {
				continue
			}
		}
		if err != nil {
			return fmt.Errorf("surviving sibling %s pane %s is missing or unreadable: %w", h, pane, err)
		}
		fields := strings.Split(strings.TrimSuffix(out, "\n"), tmuxFieldSeparator)
		if len(fields) != 4 || fields[0] != pane || fields[1] != h || fields[2] != binding.LaunchNonce || fields[3] != epoch {
			return fmt.Errorf("surviving sibling %s pane %s no longer matches bound layout", h, pane)
		}
	}
	return nil
}

func captureFreshReplaceNeighbors(req SeatReplaceRequest, b *TmuxBackend, binding BindingRecord, targetHandle string) (map[string]tmuxNeighborState, error) {
	siblings := siblingHandlesSorted(binding, targetHandle)
	if len(siblings) == 0 {
		return nil, nil
	}
	neighbors := make(map[string]tmuxNeighborState, len(siblings))
	paneByHandle := make(map[string]string, len(siblings))
	for _, res := range binding.Resources.Resources {
		if res.Agent != "" && res.Agent != targetHandle {
			if pane, ok := parseTmuxPaneResource(res.OpaqueID); ok {
				paneByHandle[res.Agent] = pane
			}
		}
	}
	for _, h := range siblings {
		pane := paneByHandle[h]
		ticket, ok, err := loadOptionalExecutionTicket(req.Root, h)
		if err != nil {
			return nil, fmt.Errorf("read sibling %s ticket: %w", h, err)
		}
		if !ok || ticket.TmuxPane == nil {
			continue
		}
		view, err := b.seatView(req.Context, pane)
		if err != nil {
			continue
		}
		conv, _, _ := loadOptionalConversation(req.Root, h)
		digest, err := digestCanonical(conv)
		if err != nil {
			return nil, err
		}
		wakeID := ""
		if req.CheckSeatRuntime != nil {
			state := SeatLiveNeighbor
			if view.dead {
				state = SeatWaiting
			}
			wakeID, _ = req.CheckSeatRuntime(ticket, state)
		}
		neighbors[h] = tmuxNeighborState{
			Anchor:       *ticket.TmuxPane,
			Generation:   view.generation,
			Conversation: digest,
			Wake:         wakeID,
			ExitedAt:     view.deadTime,
		}
	}
	if len(neighbors) == 0 {
		return map[string]tmuxNeighborState{}, nil
	}
	return neighbors, nil
}

type seatAuthSnapshot struct {
	AMQPath          string
	AMQIdentity      string
	ProviderPath     string
	ProviderIdentity string
	WrapperPath      string
	WrapperIdentity  string
	Cwd              string
	CwdIdentity      string
}

func buildSeatReplaceFreshPlan(req SeatReplaceRequest, cfg ProjectConfig, amqPath, seatNonce string) (Plan, plannedAgent, string, seatAuthSnapshot, string, error) {
	if err := cfg.Validate(); err != nil {
		return Plan{}, plannedAgent{}, "", seatAuthSnapshot{}, "config_invalid", err
	}
	amqCanon, amqID, err := canonicalFile(amqPath)
	if err != nil {
		return Plan{}, plannedAgent{}, "", seatAuthSnapshot{}, "launch_authority_unverified", err
	}
	reconcileReq := ReconcileRequest{
		Context:                     req.Context,
		ProjectRoot:                 req.ProjectRoot,
		Session:                     req.Session,
		AMQPath:                     amqPath,
		AuthorizedAMQ:               &PreparedExecutable{Path: amqCanon, Identity: amqID},
		Root:                        req.Root,
		Admission:                   req.admission(),
		AdmissionSource:             req.AdmissionSource,
		Config:                      cfg,
		Adapters:                    req.Adapters,
		Fresh:                       true,
		FreshReplaceHandle:          req.Handle,
		RetainedConversationCarrier: req.KeepConversation,
		TrustDeclaration:            true,
		ExecutionOptions:            withAdapterExecution(cfg, req.Adapters, req.ExecutionOptions),
		CallerContext:               req.CallerContext,
		TrustAuthorityDigest:        req.TrustAuthorityDigest,
		AllowExternalCwd:            req.AllowExternalCwd,
		DryRun:                      req.DryRun,
	}
	var res ReconcileResult
	planned, err := buildReconcilePlan(reconcileReq, seatNonce, &res)
	if err != nil {
		return Plan{}, plannedAgent{}, "", seatAuthSnapshot{}, "seat_plan_failed", err
	}
	if len(planned) != len(cfg.Agents) {
		reason := firstReconcileReason(res.Agents, 6)
		if reason == "" {
			reason = "seat_plan_incomplete"
		}
		if res.Remedy != "" {
			return Plan{}, plannedAgent{}, "", seatAuthSnapshot{}, reason, fmt.Errorf("could not build complete fresh project plan (%s): %s", reason, res.Remedy)
		}
		return Plan{}, plannedAgent{}, "", seatAuthSnapshot{}, reason, fmt.Errorf("could not build complete fresh project plan (%s)", reason)
	}
	plan := Plan{RecoverExitedSeats: cfg.RecoverExitedSeats, Version: PlanVersion, Agents: make([]AgentPlan, 0, len(planned))}
	var target plannedAgent
	foundTarget := false
	for _, p := range planned {
		plan.Agents = append(plan.Agents, p.plan)
		if p.plan.Handle == req.Handle {
			target, foundTarget = p, true
		}
	}
	if !foundTarget {
		return Plan{}, plannedAgent{}, "", seatAuthSnapshot{}, "seat_not_declared", fmt.Errorf("handle %s not in fresh plan", req.Handle)
	}
	if req.KeepConversation {
		// A single saved conversation governs one-seat resume planning.
		// Untouched siblings are not required to be capture-ready or
		// resume-enabled. Their fresh carriers above retain the existing
		// whole-project trust contract without creating fresh tickets.
		for _, cfgAgent := range cfg.Agents {
			if cfgAgent.Handle == req.Handle {
				// The declared policy governs a normal launch. An explicit
				// --keep-conversation resumes a fresh seat for this one plan;
				// trust and the declaration below keep the declared policy.
				if cfgAgent.ResumePolicy == ResumeFresh {
					cfgAgent.ResumePolicy = ResumeEnabled
				}
				reconcileReq.Config.Agents = []ProjectAgentConfig{cfgAgent}
				break
			}
		}
		reconcileReq.Fresh = false
		reconcileReq.ResumeOnly = true
		resumed, resumeErr := buildReconcilePlan(reconcileReq, seatNonce, &res)
		if resumeErr != nil {
			return Plan{}, plannedAgent{}, "", seatAuthSnapshot{}, "keep_conversation_identity_unverified", fmt.Errorf("build target-only resume: %w", resumeErr)
		}
		if len(resumed) != 1 {
			return Plan{}, plannedAgent{}, "", seatAuthSnapshot{}, "keep_conversation_identity_unverified", fmt.Errorf("target-only resume produced %d rows", len(resumed))
		}
		target = resumed[0]
		reconcileReq.Config.Agents = cfg.Agents
		if target.plan.ConversationID == "" || target.record.State != CaptureReady || target.plan.ConversationID != target.record.Identity.ID {
			return Plan{}, plannedAgent{}, "", seatAuthSnapshot{}, "keep_conversation_identity_unverified", fmt.Errorf("target did not produce a validated resume plan")
		}
		for i := range plan.Agents {
			if plan.Agents[i].Handle == req.Handle {
				plan.Agents[i] = target.plan
			}
		}
	}
	trust, err := reconcileReq.planTrust(plan)
	if err != nil {
		return Plan{}, plannedAgent{}, "", seatAuthSnapshot{}, "trust_digest_failed", err
	}
	snapshot, err := captureSeatAuthSnapshot(req.ProjectRoot, amqPath, target.plan)
	if err != nil {
		return Plan{}, plannedAgent{}, "", seatAuthSnapshot{}, "launch_authority_unverified", err
	}
	return plan, target, trust.current, snapshot, "", nil
}

func captureSeatAuthSnapshot(projectRoot, amqPath string, plan AgentPlan) (seatAuthSnapshot, error) {
	amqCanon, amqID, err := canonicalFile(amqPath)
	if err != nil {
		return seatAuthSnapshot{}, err
	}
	providerExe, err := providerExecutable(plan)
	if err != nil {
		return seatAuthSnapshot{}, err
	}
	provCanon, provID, err := canonicalFile(providerExe)
	if err != nil {
		return seatAuthSnapshot{}, err
	}
	cwdCanon, err := resolvedPath(plan.Cwd)
	if err != nil {
		return seatAuthSnapshot{}, err
	}
	cwdID, err := fsq.StableTreeIdentity(cwdCanon)
	if err != nil {
		return seatAuthSnapshot{}, err
	}
	snap := seatAuthSnapshot{
		AMQPath: amqCanon, AMQIdentity: amqID,
		ProviderPath: provCanon, ProviderIdentity: provID,
		Cwd: cwdCanon, CwdIdentity: cwdID,
	}
	if plan.Wrapper != nil && plan.Wrapper.Executable != "" {
		wrapPath, wrapID, err := canonicalFile(plan.Wrapper.Executable)
		if err != nil {
			// Wrapper may be resolved relative to projectRoot or PATH; validate same as reconcile.
			if resolved, rErr := resolveExecutableInPath(plan.Wrapper.Executable, projectRoot); rErr == nil {
				wrapPath, wrapID, err = canonicalFile(resolved)
			}
			if err != nil {
				return seatAuthSnapshot{}, err
			}
		}
		snap.WrapperPath, snap.WrapperIdentity = wrapPath, wrapID
	}
	return snap, nil
}

func resolveExecutableInPath(name, projectRoot string) (string, error) {
	if filepath.IsAbs(name) {
		return name, nil
	}
	if strings.ContainsRune(name, filepath.Separator) {
		return filepath.Join(projectRoot, name), nil
	}
	return resolveLaunchAMQExecutable(name, projectRoot)
}

func seatReplaceTrustFacts(req SeatReplaceRequest) *TrustFacts {
	facts := declarationTrustFacts(ReconcileRequest{ProjectRoot: req.ProjectRoot, Config: req.Config})
	return &facts
}

func writeSeatReplaceTrust(req SeatReplaceRequest, r *SeatReplaceResult) bool {
	approval := r.trustApproval
	if approval == nil || !approval.needsWrite {
		return true
	}
	approval.writeAttempted = true
	if err := req.TrustStore.ReplaceWithFacts(TrustRecord{SemanticDigest: approval.digest}, seatReplaceTrustFacts(req)); err != nil {
		r.refuse("trust_state_unwritable", "the trust record could not be written; confirm trust before the next launch and retry: "+err.Error())
		return false
	}
	approval.needsWrite = false
	approval.written = true
	return true
}

func restoreSeatReplaceTrust(req SeatReplaceRequest, r *SeatReplaceResult) error {
	approval := r.trustApproval
	if approval == nil || !approval.written {
		return nil
	}
	var err error
	if approval.previousFound && !approval.previousLegacy {
		err = req.TrustStore.ReplaceWithFacts(approval.previous, approval.previousFacts)
	} else {
		err = req.TrustStore.remove()
	}
	if err == nil {
		approval.written = false
	}
	return err
}

// ensureSeatReplaceTrust admits the session-scoped declaration digest and
// records the authority to commit immediately before dispatch. It never writes
// trust before a refusal can roll back the corresponding declaration.
func ensureSeatReplaceTrust(req SeatReplaceRequest, plan Plan, digest, amqPath, seatNonce string, r *SeatReplaceResult) (bool, string, error) {
	if req.TrustStore == nil {
		return false, "untrusted_config_digest", nil
	}
	previous, previousFound, previousLegacy, err := readSeatReplaceTrustRecord(req.TrustStore)
	if err != nil {
		return false, "trust_state_unreadable", err
	}
	previousFacts, _ := req.TrustStore.readFacts()
	approval := &seatReplaceTrustApproval{digest: digest, previous: previous, previousFacts: previousFacts, previousFound: previousFound, previousLegacy: previousLegacy}
	if previousFound && previous.SemanticDigest == digest {
		r.trustApproval = approval
		return true, "", nil
	}
	// A model edit preserves the authority the owner already confirmed for the
	// current declaration. Rebuild that exact declaration and accept only when
	// its digest is the active trust record; every other change still refuses.
	if !req.DryRun && req.Model != "" && req.ModelEdit != nil && !req.ModelEdit.Written && declaredModelValue(req.ModelEdit.Command) == req.Model {
		currentConfig := req.Config
		currentConfig.Agents = slices.Clone(req.Config.Agents)
		currentConfig, configErr := replaceDeclaredCommand(currentConfig, req.Handle, req.ModelEdit.OriginalCommand)
		if configErr == nil {
			_, _, currentDigest, _, _, planErr := buildSeatReplaceFreshPlan(req, currentConfig, amqPath, seatNonce)
			if planErr == nil && previousFound && previous.SemanticDigest == currentDigest {
				approval.needsWrite = true
				r.trustApproval = approval
				return true, "", nil
			}
		}
	}
	confirmed := false
	if !req.DryRun && req.ConfirmTrust != nil {
		if confirmed, err = req.ConfirmTrust(plan, digest); err != nil {
			return false, "trust_confirmation_failed", err
		}
	}
	if !confirmed {
		textReq := req
		textReq.AMQPath = amqPath
		if r.TrustPlan, err = SeatReplaceTrustText(textReq, plan, digest); err != nil {
			return false, "trust_confirmation_failed", err
		}
		return false, "untrusted_config_digest", nil
	}
	approval.needsWrite = true
	r.trustApproval = approval
	return true, "", nil
}

func readSeatReplaceTrustRecord(store *TrustStore) (TrustRecord, bool, bool, error) {
	if store == nil {
		return TrustRecord{}, false, false, errors.New("missing trust store")
	}
	record, legacy, err := store.readWithLegacyFallback()
	if errors.Is(err, os.ErrNotExist) {
		return TrustRecord{}, false, false, nil
	}
	if err != nil {
		return TrustRecord{}, false, false, err
	}
	return record, true, legacy, nil
}

func isSeatReplaceDigestTrusted(store *TrustStore, digest string) (bool, error) {
	if store == nil {
		return false, nil
	}
	_, trusted, err := store.LoadForDigest(digest)
	return trusted, err
}
