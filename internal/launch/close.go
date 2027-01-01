package launch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const (
	DefaultCloseStopWait = 15 * time.Second
	MinCloseStopWait     = 1 * time.Second
	MaxCloseStopWait     = 120 * time.Second
)

// StopSeatPlan executes the exact immutable wake plan captured during --stop
// preflight, enforcing captured generation/owner expectations and ctx deadline.
type StopSeatPlan interface {
	Apply(ctx context.Context, targets []LayoutCloseTarget, checkState func() error) (handle, reason string, err error)
}

// StopSeatsRequest passes the verified binding and ordered targets to the
// supervisor integration for read-only --stop preflight planning.
type StopSeatsRequest struct {
	Root    *fsq.DeliveryRoot
	Binding BindingRecord
	Targets []LayoutCloseTarget
	DryRun  bool
	Wait    time.Duration
	// ModelOnlyReplacement requires a bridge-owned wake so no external
	// injector can write to the provider while native shutdown is in flight.
	ModelOnlyReplacement bool
	// Layout close and native model replacement can plan live exits. Other
	// replacement and removal paths prove the exit themselves because the
	// current ticket may name their new seat.
	StopLive bool
	// Only a full layout close can prove ownership of a disposable terminal.
	closeBackend Backend
}

// LayoutCloseRequest targets a pinned session. Wake inspection lives with the
// supervisor integration; native process vacancy is verified by the backend.
type LayoutCloseRequest struct {
	Root                *fsq.DeliveryRoot
	Admission           *zapgate.Handle
	Session, Generation string
	DryRun              bool
	Stop                bool
	Wait                time.Duration
	RemoveWorktrees     bool
	ProjectRoot         string
	AuditWorktrees      func(context.Context, string) (workspace.WorktreeAudit, error)
	RemoveWorktree      func(context.Context, string, workspace.WorktreeAuditEntry) (string, error)
	LaunchRoots         func() ([]LaunchRoot, error)
	Backends            map[string]Backend
	CheckRuntime        func(*fsq.DeliveryRoot, []LayoutCloseTarget) (handle, reason string, err error)
	PlanStopSeats       func(StopSeatsRequest) (StopSeatPlan, string, string, error)
	CallerHandle        string
}

type LayoutCloseTarget struct {
	Handle        string `json:"handle"`
	Resource      string `json:"resource"`
	Outcome       string `json:"outcome"`
	StopSeam      string `json:"stop_seam,omitempty"`
	StopState     string `json:"stop_state,omitempty"`
	StopPreflight string `json:"stop_preflight,omitempty"`
	StopDetail    string `json:"stop_detail,omitempty"`
	ResumeCommand string `json:"resume_command,omitempty"`
	WakeState     string `json:"wake_state,omitempty"`
}

type LayoutCloseResult struct {
	Schema          string                `json:"schema"`
	Session         *string               `json:"session"`
	Backend         *string               `json:"backend"`
	Generation      *string               `json:"generation"`
	DryRun          bool                  `json:"dry_run"`
	Stop            bool                  `json:"stop,omitempty"`
	StopWarning     string                `json:"stop_warning,omitempty"`
	WaitSeconds     float64               `json:"wait_seconds,omitempty"`
	Outcome         string                `json:"outcome"`
	Reason          string                `json:"reason"`
	ExitCode        int                   `json:"exit_code"`
	ActionRequired  bool                  `json:"action_required"`
	Binding         string                `json:"binding"`
	ClosedAt        string                `json:"closed_at,omitempty"`
	Targets         []LayoutCloseTarget   `json:"targets"`
	RemoveWorktrees bool                  `json:"remove_worktrees,omitempty"`
	Worktrees       []LayoutCloseWorktree `json:"worktrees,omitempty"`
	WorktreeError   string                `json:"worktree_error,omitempty"`
	Remedy          *string               `json:"remedy"`
}

func NewLayoutCloseResult(session string, preview bool) LayoutCloseResult {
	r := LayoutCloseResult{Schema: "amq/launch-close/v1", DryRun: preview, Binding: "unknown", Targets: []LayoutCloseTarget{}}
	if session != "" {
		r.Session = &session
	}
	return r
}

func (r *LayoutCloseResult) refuse(reason, remedy string) {
	r.ExitCode, r.ActionRequired, r.Outcome = exitcode.ExitActionRequired, true, "action_required"
	r.Reason, r.Remedy = reason, &remedy
}

func tryCloseHandleLock(file *os.File) error {
	ok, err := lock.TryLock(file)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("seat lock is held; retry when the seat operation finishes")
	}
	return nil
}

type vacantClose struct {
	absent  []string // Leaves proven absent throughout the bound backend generation.
	preview bool
	recheck func() error
	// stopping names the leaves of live seats that the stop plan ends before
	// the close, keyed by lowercase terminal id. Only a preview reads it: the
	// backend still proves each pane's ownership, and the close itself still
	// needs every pane vacant.
	stopping map[string]bool
}

// endsBeforeClose reports whether an occupied leaf is one the plan stops.
func (v *vacantClose) endsBeforeClose(id string) bool {
	return v.preview && v.stopping[strings.ToLower(id)]
}

// StopSeamPiBridge marks a target whose live pi seat the stop plan ends
// through its bridge's conditional shutdown.
const StopSeamPiBridge = "pi_bridge_shutdown"

// StopSeamClaudeTerminal marks a target whose live Claude Code seat the
// stop plan checks through its verified terminal wake without typing.
const StopSeamClaudeTerminal = "claude_terminal_exit"

const StopSeamCodexSignal = "codex_signal"

const ClaudeStopWarning = "A Claude seat without its dialog hook gets one stop signal. Text typed but not sent is lost."
const CodexStopWarning = "Codex seats get a stop signal. Text typed but not sent is lost."

func CloseStopWarning(claudeSeat, codexSeat bool) string {
	var warnings []string
	if claudeSeat {
		warnings = append(warnings, ClaudeStopWarning)
	}
	if codexSeat {
		warnings = append(warnings, CodexStopWarning)
	}
	return strings.Join(warnings, " ")
}

// stopVacancyPoll spaces the vacancy checks between a seat's exit and the
// terminal's own report of it.
const stopVacancyPoll = 50 * time.Millisecond

// Pin both components so a binding unlink cannot follow a replaced parent.
func closeStateDir(root *fsq.DeliveryRoot) (*fsq.DeliveryRoot, error) {
	meta, err := root.OpenDirectChild("meta")
	if err != nil {
		return nil, err
	}
	defer func() { _ = meta.Close() }()
	return meta.OpenDirectChild("launch")
}

func checkCloseState(root, dir *fsq.DeliveryRoot, lease *Lease, expected bindingSnapshot) error {
	if err := root.VerifyBase(); err != nil {
		return err
	}
	if lease != nil {
		if err := lease.authorizeWrite(root); err != nil {
			return err
		}
	}
	if dir == nil {
		now, err := closeStateDir(root)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		_ = now.Close()
		return errors.New("launch state appeared during preview; retry")
	}
	if err := dir.VerifyBase(); err != nil {
		return err
	}
	if _, err := dir.Lstat(journalFilename); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return unfinishedLaunchError(root)
	}
	current, err := readCloseBinding(dir)
	if err != nil {
		return err
	}
	if !expected.same(current) {
		return errors.New("launch binding changed; preview the current generation")
	}
	return dir.VerifyBase()
}

// unfinishedLaunchError names the command that settles the recovery journal. A
// journal of one seat is not removed: only its own command knows the seat.
func unfinishedLaunchError(root *fsq.DeliveryRoot) error {
	journal, present, err := loadOptionalJournal(root)
	if err != nil {
		return err
	}
	if present && journal.SeatOp != nil {
		op := journal.SeatOp
		return fmt.Errorf("a seat %s for %s did not finish; run %s, then close again", op.Operation, op.Handle, op.command(journal.Session))
	}
	if intent := journal.seatIntent(); present && intent != nil {
		_, remedy := intent.unfinished(journal, root)
		return errors.New(remedy)
	}
	return fmt.Errorf("a launch of this session did not finish and left a recovery journal; run %s and then close again",
		commandLine("", nil, []string{"amq", "cleanup", "--launch-journal", "--root", root.Base()}))
}

func CloseLayout(req LayoutCloseRequest) (r LayoutCloseResult) {
	r = NewLayoutCloseResult(req.Session, req.DryRun)
	r.RemoveWorktrees = req.RemoveWorktrees
	var worktreeCandidates []closeWorktreeCandidate
	var worktreeCandidateErr error
	defer func() { finishCloseWorktrees(req, &r, worktreeCandidates, worktreeCandidateErr) }()
	stopWait := req.Wait
	if req.Stop {
		if stopWait == 0 {
			stopWait = DefaultCloseStopWait
		}
		r.Stop = true
		r.WaitSeconds = stopWait.Seconds()
	}
	root := req.Root
	dir, err := closeStateDir(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		r.refuse("launch_state_unresolved", err.Error())
		return
	}
	if dir != nil {
		defer func() { _ = dir.Close() }()
	}
	var lease *Lease
	if req.DryRun {
		state, err := inspectLeaseLocked(root)
		if err != nil || state.State != LeaseStale && state.State != LeaseMissing {
			r.refuse("lease_unavailable", "Inspect the current launch lease before retrying.")
			return
		}
	} else {
		var err error
		lease, err = AcquireLease(root, "", req.Admission)
		if err != nil {
			r.refuse("lease_unavailable", err.Error())
			return
		}
		defer func() {
			if err := lease.Release(); err != nil {
				r.refuse("lease_release_failed", err.Error())
			}
		}()
	}
	if dir == nil && lease != nil {
		dir, err = closeStateDir(root)
		if err != nil {
			r.refuse("launch_state_unresolved", err.Error())
			return
		}
		defer func() { _ = dir.Close() }()
	}
	saved, err := readCloseBinding(dir)
	if err != nil {
		r.refuse("binding_unreadable", err.Error())
		return
	}
	binding, exists := orderedCloseBinding(saved.record), saved.info != nil
	if exists {
		gen := binding.EffectiveGeneration()
		r.Binding, r.Backend, r.Generation = "retained", &binding.Backend, &gen
		for _, resource := range binding.Resources.Resources {
			if resource.Agent != "" {
				r.Targets = append(r.Targets, LayoutCloseTarget{Handle: resource.Agent, Resource: resource.OpaqueID, Outcome: "not_attempted"})
			}
		}
	} else {
		r.Binding = "absent"
	}
	if lease != nil && exists {
		handles := make([]string, 0, len(r.Targets))
		for _, t := range r.Targets {
			handles = append(handles, t.Handle)
		}
		if err := lease.lockHandles(tryCloseHandleLock, handles...); err != nil {
			r.refuse("handle_lock_unavailable", err.Error())
			return
		}
	}
	checkState := func() error { return checkCloseState(root, dir, lease, saved) }
	if err := checkState(); err != nil {
		r.refuse("launch_state_unresolved", err.Error())
		return
	}
	if !exists {
		record, err := lastCloseOrLegacy(dir)
		if err != nil {
			r.refuse("close_record_unreadable", err.Error())
			return
		}
		if !record.ClosedAt.IsZero() {
			r.ClosedAt = record.ClosedAt.Format(time.RFC3339Nano)
		}
		if !req.DryRun {
			if err := forgetLaunchRoot(root.Base()); err != nil {
				r.refuse("launch_index_cleanup_failed", err.Error())
				return
			}
		}
		r.Outcome, r.Reason = "already_closed", "already_closed"
		return
	}
	if req.Generation != "" && req.Generation != binding.EffectiveGeneration() {
		r.refuse("generation_mismatch", "Preview the current generation before closing.")
		return
	}
	if req.RemoveWorktrees {
		worktreeCandidates, worktreeCandidateErr = closeWorktreeCandidates(req, r.Targets)
	}
	backend := req.Backends[binding.Backend]
	if backend == nil || !binding.Closable() {
		r.refuse("backend_unsupported", "Inspect the bound backend and its terminal identities.")
		return
	}

	prefix := map[string]string{LauncherTMux: "tmux:v1:pane:", LauncherRex: rexBlockPrefix, LauncherGhostty: ghosttyTerminalPrefix, LauncherCMux: cmuxSurfacePrefix}[binding.Backend]
	indices := make(map[string]int, len(r.Targets))
	for i, t := range r.Targets {
		id, ok := strings.CutPrefix(t.Resource, prefix)
		key := strings.ToLower(id)
		if _, dup := indices[key]; prefix == "" || !ok || id == "" || dup {
			r.refuse("invalid_bound_resource", "Inspect the bound terminal identities.")
			return
		}
		indices[key] = i
	}
	checkSeats := func() error { return req.checkSeats(binding, &r) }
	var stopCtx context.Context
	if req.Stop {
		var cancel context.CancelFunc
		var ok bool
		stopCtx, cancel, ok = req.runStopPhases(binding, backend, indices, stopWait, checkState, &r)
		if cancel != nil {
			defer cancel()
		}
		if !ok {
			return
		}
		if req.DryRun {
			return
		}
	}
	if err := checkSeats(); err != nil {
		return
	}
	if stopCtx != nil && stopCtx.Err() != nil {
		r.refuse("stop_timed_out", fmt.Sprintf("stop deadline (%s) expired before layout close", stopWait))
		return
	}
	policy := &vacantClose{preview: req.DryRun, recheck: func() error {
		if err := checkState(); err != nil {
			return err
		}
		return checkSeats()
	}}
	result, err := backend.Close(CloseRequest{Root: root, Binding: binding, vacant: policy})
	if !r.recordBackendResult(result, err, indices) {
		return
	}
	if err := checkSeats(); err != nil {
		return
	}
	if err := checkState(); err != nil {
		r.Binding = "unknown"
		r.refuse("launch_state_changed", err.Error())
		return
	}
	if !req.DryRun {
		record, err := writeLastClose(dir, binding.EffectiveGeneration(), binding)
		if err != nil {
			r.refuse("close_record_write_failed", err.Error())
			return
		}
		r.ClosedAt = record.ClosedAt.Format(time.RFC3339Nano)
		if err := dir.Remove(bindingFilename); err != nil {
			r.refuse("binding_remove_failed", err.Error())
			return
		}
		r.Binding = "unknown"
		if err := dir.SyncDir("."); err != nil {
			r.refuse("binding_sync_failed", err.Error())
			return
		}
		r.Binding = "removed"
		if err := forgetLaunchRoot(root.Base()); err != nil {
			r.refuse("launch_index_cleanup_failed", err.Error())
			return
		}
	}
	r.Outcome, r.Reason = string(result.Outcome), string(result.Outcome)
	return
}

// checkSeat proves one seat exited. With planStop, a verified live seat with
// a conditional exit seam is left to the stop planner.
func (req LayoutCloseRequest) checkSeat(b BindingRecord, t LayoutCloseTarget, planStop bool) (string, error) {
	if req.CallerHandle == t.Handle {
		return "caller_in_target_session", errors.New("run close from outside the targeted seat")
	}
	ticket, err := LoadExecutionTicket(req.Root, t.Handle)
	if errors.Is(err, os.ErrNotExist) {
		// The backend must still prove the terminal vacant or absent.
		return "", nil
	}
	if err != nil {
		return "ticket_unverified", err
	}
	path, identity, err := canonicalDirectory(req.Root.Base())
	if err != nil || path != ticket.SessionRoot || identity != ticket.SessionIdentity || ticket.Handle != t.Handle || ticket.Backend != b.Backend || ticket.Profile != b.Profile {
		return "ticket_unverified", fmt.Errorf("inspect the execution identity for %s", t.Handle)
	}
	if ticket.RecoveryAttempt != nil && ticket.RecoveryAttempt.FreshReplace {
		return "seat_replace_unresolved", errors.New(unresolvedReplaceRemedy(req.Root, req.Session, t.Handle) + ", then close again")
	}
	layout, resource := ticket.SeatLayout()
	if resource == "" {
		resource = t.Resource
	}
	if ticket.CmuxSeat != nil {
		if wsID, _, wErr := parseCmuxWorkspaceResource(b); wErr == nil && ticket.CmuxSeat.Workspace != "" && ticket.CmuxSeat.Workspace != wsID {
			return "ticket_unverified", fmt.Errorf("execution cmux workspace differs for %s", t.Handle)
		}
	}
	if layout != b.LaunchNonce || !strings.EqualFold(resource, t.Resource) {
		return "ticket_unverified", fmt.Errorf("execution generation differs for %s", t.Handle)
	}
	for _, holder := range ticket.seatProcesses() {
		if RunsUnderProcess(holder) {
			return "caller_in_target_session", errors.New("run close outside the targeted seat")
		}
		if state, why := InspectHolder(holder); state != LeaseStale {
			why = fmt.Sprintf("pid %d: %s", holder.PID, why)
			if planStop && state == LeaseValid && (HasConditionalStopSeam(ticket.Provider) || ticket.Provider == CodexProvider) {
				continue
			}
			if req.Stop {
				if state == LeaseValid {
					return StopLiveSeatReason(ticket.Provider), fmt.Errorf("live %s seat %s has no native conditional stop seam yet (%s); exit it gracefully, then retry", ticket.Provider, t.Handle, why)
				}
				if HolderFromOtherNamespace(holder) {
					return "seat_ownership_unverified", SeatExitRefusal(t.Handle, holder, why)
				}
				return "seat_ownership_unverified", fmt.Errorf("seat process identity for %s is unverified (%s)", t.Handle, why)
			}
			return "seat_live_or_unverified", SeatExitRefusal(t.Handle, holder, why)
		}
	}
	return "", nil
}

// HasConditionalStopSeam reports whether close may ask a live provider to
// exit gracefully. It never permits a signal or force kill.
func HasConditionalStopSeam(provider string) bool {
	return provider == PiProvider || provider == ClaudeProvider
}

// StopLiveSeatReason classifies a live seat refusal under --stop.
func StopLiveSeatReason(provider string) string {
	if IsACPHostProvider(provider) || HarnessForProvider(provider) == harness.Other {
		return "stop_unsupported_provider"
	}
	return "stop_preconditions_unproven"
}

func (req LayoutCloseRequest) runStopPhases(binding BindingRecord, backend Backend, indices map[string]int, wait time.Duration, checkState func() error, r *LayoutCloseResult) (context.Context, context.CancelFunc, bool) {
	if req.PlanStopSeats == nil {
		r.refuse("runtime_unverified", "seat stop integration is unavailable")
		return nil, nil, false
	}
	// Leave uninspected targets honestly unknown so an early refusal never
	// reports later targets as already exited or wake-free.
	for i := range r.Targets {
		r.Targets[i].StopState = "unknown"
		r.Targets[i].WakeState = "unknown"
	}
	for i, t := range r.Targets {
		reason, err := req.checkSeat(binding, t, true)
		if err != nil {
			r.Targets[i].StopSeam = "none"
			if reason == "stop_preconditions_unproven" || reason == "stop_unsupported_provider" {
				r.Targets[i].StopState = "still_running"
			}
			r.Targets[i].Outcome = "refused"
			r.refuse(reason, err.Error())
			return nil, nil, false
		}
		r.Targets[i].StopSeam = "none"
	}
	plan, handle, reason, err := req.PlanStopSeats(StopSeatsRequest{
		Root: req.Root, Binding: binding, Targets: r.Targets, DryRun: req.DryRun, Wait: wait, StopLive: true, closeBackend: backend,
	})
	r.StopWarning = CloseStopWarning(
		slices.ContainsFunc(r.Targets, func(t LayoutCloseTarget) bool { return t.StopSeam == StopSeamClaudeTerminal }),
		slices.ContainsFunc(r.Targets, func(t LayoutCloseTarget) bool { return t.StopSeam == StopSeamCodexSignal }),
	)
	if err != nil {
		r.refuse(reason, err.Error())
		markTargetRefused(r.Targets, handle)
		return nil, nil, false
	}
	stopping := map[string]bool{}
	for id, i := range indices {
		if r.Targets[i].StopSeam != "" && r.Targets[i].StopSeam != "none" {
			stopping[id] = true
		}
	}
	// Verify backend generation and per-leaf ownership before stopping a seat
	// or mutating any wake.
	preview := func(stopping map[string]bool) (CloseResult, error) {
		return backend.Close(CloseRequest{Root: req.Root, Binding: binding, vacant: &vacantClose{preview: true, recheck: checkState, stopping: stopping}})
	}
	previewResult, previewErr := preview(stopping)
	if !recordStopPreview(r, previewResult, previewErr, indices) {
		return nil, nil, false
	}
	for i, t := range r.Targets {
		if t.StopSeam != "" && t.StopSeam != "none" && t.Outcome == "absent" {
			r.Targets[i].StopState = "still_running"
			r.Targets[i].Outcome = "refused"
			r.refuse("seat_ownership_unverified", fmt.Sprintf("the live seat %s runs outside its bound terminal; exit it, then retry", t.Handle))
			return nil, nil, false
		}
	}
	// The preview accepted these terminals as vacant or absent, which proves
	// the exit of a seat that left no process record.
	for i := range r.Targets {
		if r.Targets[i].StopState == "unknown" {
			r.Targets[i].StopState = "already_exited"
		}
	}
	if req.DryRun {
		r.Outcome, r.Reason = string(OutcomeWouldClose), string(OutcomeWouldClose)
		return nil, nil, true
	}
	if plan == nil {
		r.refuse("runtime_unverified", "seat stop plan is unavailable")
		return nil, nil, false
	}
	for i := range r.Targets {
		if r.Targets[i].Outcome == "planned" {
			r.Targets[i].Outcome = "not_attempted"
		}
	}
	stopCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(wait))
	handle, reason, err = plan.Apply(stopCtx, r.Targets, checkState)
	if err != nil {
		cancel()
		r.refuse(reason, err.Error())
		markTargetRefused(r.Targets, handle)
		return nil, nil, false
	}
	if stopCtx.Err() != nil {
		cancel()
		r.refuse("stop_timed_out", fmt.Sprintf("stop deadline (%s) expired before layout close", wait))
		return nil, nil, false
	}
	// A terminal reports its pane vacant shortly after the seat's process
	// ends. Wait for that report; the close repeats the full vacancy check.
	if slices.ContainsFunc(r.Targets, func(t LayoutCloseTarget) bool { return t.StopState == "stopped" }) {
		for {
			result, err := preview(nil)
			if err != nil || len(result.Occupied) == 0 {
				break
			}
			select {
			case <-stopCtx.Done():
				cancel()
				r.refuse("stop_timed_out", fmt.Sprintf("%s after its seat exited; no terminal was closed", result.Reason))
				return nil, nil, false
			case <-time.After(stopVacancyPoll):
			}
		}
	}
	return stopCtx, cancel, true
}

func recordStopPreview(r *LayoutCloseResult, result CloseResult, err error, indices map[string]int) bool {
	savedDry := r.DryRun
	r.DryRun = true
	ok := r.recordBackendResult(result, err, indices)
	r.DryRun = savedDry
	if !ok {
		// Nothing will be stopped, so a planned stop is a seat that still runs.
		for i := range r.Targets {
			if r.Targets[i].StopState == "would_stop" {
				r.Targets[i].StopState = "still_running"
			}
		}
	}
	// Without a verified holder, only positive occupancy evidence proves that
	// a refused target is live.
	for _, id := range result.Refused {
		i, found := indices[strings.ToLower(id)]
		if !found || r.Targets[i].StopSeam == StopSeamPiBridge {
			continue
		}
		unrecorded := r.Targets[i].StopState == "unknown"
		r.Targets[i].StopState = "unknown"
		if slices.Contains(result.Occupied, id) {
			r.Targets[i].StopState = "still_running"
			if unrecorded && err == nil {
				r.refuse("seat_ownership_unverified", fmt.Sprintf("%s, and no launch record names the process of seat %s; exit it, then retry", result.Reason, r.Targets[i].Handle))
			}
		}
	}
	return ok
}

func markTargetRefused(targets []LayoutCloseTarget, handle string) {
	for i, t := range targets {
		if t.Handle == handle && (t.Outcome == "not_attempted" || t.Outcome == "planned") {
			targets[i].Outcome = "refused"
		}
	}
}

func (r *LayoutCloseResult) recordBackendResult(result CloseResult, err error, indices map[string]int) bool {
	for _, group := range []struct {
		state string
		ids   []string
	}{
		{"planned", result.Planned}, {"absent", result.Absent}, {"closed", result.Closed}, {"unknown", result.Uncertain}, {"refused", result.Refused},
	} {
		for _, id := range group.ids {
			if i, ok := indices[strings.ToLower(id)]; ok {
				r.Targets[i].Outcome = group.state
			} else {
				r.refuse("invalid_close_result", "Inspect the backend; its result named an unbound terminal.")
				return false
			}
		}
	}
	if err != nil {
		r.refuse("backend_close_failed", err.Error())
		return false
	}
	expected := OutcomeClosed
	if r.DryRun {
		expected = OutcomeWouldClose
	}
	if result.Outcome != expected {
		if !r.ActionRequired {
			reason := "ownership_unverified"
			if len(result.Closed) > 0 || len(result.Uncertain) > 0 {
				reason = "partial_close"
			}
			r.refuse(reason, result.Reason)
		}
		return false
	}
	required := "closed"
	if r.DryRun {
		required = "planned"
	}
	for _, t := range r.Targets {
		if t.Outcome != required && t.Outcome != "absent" {
			r.refuse("incomplete_close_result", "Inspect the backend; it did not account for every bound terminal.")
			return false
		}
	}
	return true
}

func orderedCloseBinding(binding BindingRecord) BindingRecord {
	// Keep the original record for the compare. Native closes follow handle
	// order, including when the saved layout uses a different placement order.
	ordered := binding
	ordered.Resources.Resources = slices.Clone(binding.Resources.Resources)
	slices.SortStableFunc(ordered.Resources.Resources, func(a, b ResourceIdentity) int {
		if a.Agent == "" && b.Agent == "" {
			return 0
		}
		return cmp.Or(cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.OpaqueID, b.OpaqueID))
	})
	return ordered
}

func (req LayoutCloseRequest) checkSeats(binding BindingRecord, r *LayoutCloseResult) error {
	if req.CheckRuntime == nil {
		err := errors.New("seat runtime inspection is unavailable")
		r.refuse("runtime_unverified", err.Error())
		return err
	}
	handle, reason, err := req.CheckRuntime(req.Root, r.Targets)
	if err == nil {
		for _, t := range r.Targets {
			reason, err = req.checkSeat(binding, t, false)
			if err != nil {
				handle = t.Handle
				break
			}
		}
	}
	if err != nil {
		r.refuse(reason, err.Error())
		for i, t := range r.Targets {
			if t.Handle == handle && (t.Outcome == "not_attempted" || t.Outcome == "planned") {
				r.Targets[i].Outcome = "refused"
			}
		}
	}
	return err
}
