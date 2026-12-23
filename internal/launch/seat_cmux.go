package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func (c *cmuxExecution) validate(ticket ExecutionTicket) error {
	if ticket.Backend != LauncherCMux || ticket.GhosttySeat != nil || ticket.RexSeat != nil || ticket.TmuxPane != nil ||
		!validUUID(c.Layout) ||
		(c.Workspace != "" && !validUUID(c.Workspace)) ||
		(c.Surface != "" && !validUUID(c.Surface)) ||
		(c.Holder != nil && (c.Holder.PID <= 0 || c.Holder.BootID == "" || c.Holder.ProcessStart == "")) {
		return errors.New("invalid cmux seat execution identity")
	}
	return nil
}

func (c *cmuxExecution) authorize(template *ExecutionTicket, _ ExecutionTicket) {
	template.CmuxSeat = &cmuxExecution{Layout: c.Layout, Workspace: c.Workspace, Surface: c.Surface}
}

func (c *cmuxExecution) setHolder(holder *HolderIdentity) { c.Holder = holder }
func (c *cmuxExecution) execHolder() *HolderIdentity      { return c.Holder }

func (c *cmuxExecution) prepare(root *fsq.DeliveryRoot, _ *Lease, ticket *ExecutionTicket) error {
	if c.Surface == "" {
		return nil
	}
	return verifyCmuxDispatch(root, *ticket)
}

// verifyCmuxDispatch ensures the wrapper consumes a cmux replacement ticket
// only while its exact dispatched SeatOp split is pending.
func verifyCmuxDispatch(root *fsq.DeliveryRoot, ticket ExecutionTicket) error {
	j, err := LoadJournal(root)
	if err != nil {
		return err
	}
	c := ticket.CmuxSeat
	if ticket.State != ExecutionPending || c == nil || j.SeatOp == nil {
		return errors.New("cmux ticket differs from pending seat replacement")
	}
	op := j.SeatOp
	if op.Operation != SeatOpReplace || op.Phase != SeatOpPhaseMutated || !op.Dispatched ||
		op.Handle != ticket.Handle || op.SeatNonce != ticket.LaunchNonce || j.LaunchNonce != ticket.LaunchNonce ||
		op.CandidateBinding == nil || op.Baseline.LaunchNonce != c.Layout {
		return errors.New("cmux ticket differs from pending seat replacement")
	}
	wsID, _, err := parseCmuxWorkspaceResource(*op.CandidateBinding)
	if err != nil || (c.Workspace != "" && wsID != c.Workspace) {
		return errors.New("cmux workspace differs from pending seat replacement")
	}
	res, count := findBoundResource(*op.CandidateBinding, ticket.Handle)
	if count != 1 {
		return errors.New("cmux candidate binding does not bind handle")
	}
	surfaceID, err := parseCmuxSurfaceResource(res.OpaqueID)
	if err != nil || surfaceID != c.Surface {
		return errors.New("cmux surface differs from pending seat replacement")
	}
	if envSurface := strings.TrimSpace(os.Getenv("CMUX_SURFACE_ID")); envSurface != "" {
		norm, normErr := normalizeCmuxUUID(envSurface)
		if normErr != nil || norm != c.Surface {
			return errors.New("CMUX_SURFACE_ID differs from pending seat replacement")
		}
	}
	if envWS := strings.TrimSpace(os.Getenv("CMUX_WORKSPACE_ID")); envWS != "" && c.Workspace != "" {
		norm, normErr := normalizeCmuxUUID(envWS)
		if normErr != nil || norm != c.Workspace {
			return errors.New("CMUX_WORKSPACE_ID differs from pending seat replacement")
		}
	}
	base, err := LoadBinding(root)
	if err != nil || !reflect.DeepEqual(base, op.Baseline) {
		return errors.New("original cmux binding changed before dispatch")
	}
	return nil
}

func resolveCmuxSeatBackend(backends map[string]Backend) (*CmuxBackend, error) {
	cmuxBackend, ok := backends[LauncherCMux].(*CmuxBackend)
	if !ok || cmuxBackend == nil {
		return nil, errors.New("cmux backend is unavailable")
	}
	return cmuxBackend, nil
}

func cmuxBoundSurfacesChecked(binding BindingRecord) ([]string, error) {
	seenIDs := make(map[string]struct{})
	seenHandles := make(map[string]struct{})
	var ids []string
	for _, res := range binding.Resources.Resources {
		if res.Agent == "" {
			continue
		}
		if _, dup := seenHandles[res.Agent]; dup {
			return nil, fmt.Errorf("duplicate bound cmux handle %s", res.Agent)
		}
		seenHandles[res.Agent] = struct{}{}
		id, err := parseCmuxSurfaceResource(res.OpaqueID)
		if err != nil {
			return nil, fmt.Errorf("invalid cmux surface identity %q for %s: %w", res.OpaqueID, res.Agent, err)
		}
		if _, dup := seenIDs[id]; dup {
			return nil, fmt.Errorf("duplicate bound cmux surface %s", id)
		}
		seenIDs[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, errors.New("cmux binding has no bound surfaces")
	}
	return ids, nil
}

func cmuxSiblingSurfaces(binding BindingRecord, targetHandle string) ([]string, error) {
	seen := make(map[string]struct{})
	var ids []string
	for _, res := range binding.Resources.Resources {
		if res.Agent == "" || res.Agent == targetHandle {
			continue
		}
		id, err := parseCmuxSurfaceResource(res.OpaqueID)
		if err != nil {
			return nil, fmt.Errorf("invalid cmux sibling surface identity %q for %s: %w", res.OpaqueID, res.Agent, err)
		}
		if _, dup := seen[id]; dup {
			return nil, fmt.Errorf("duplicate cmux sibling surface %s", id)
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids, nil
}

func buildCmuxSeatCandidateBinding(baseline BindingRecord, handle, targetRev, newSurfaceID string) BindingRecord {
	cand := baseline
	cand.Revision = targetRev
	updated := make([]ResourceIdentity, len(baseline.Resources.Resources))
	normalized := strings.ToLower(strings.TrimSpace(newSurfaceID))
	for i, res := range baseline.Resources.Resources {
		if res.Agent == handle {
			res.OpaqueID = cmuxSurfacePrefix + normalized
		}
		updated[i] = res
	}
	cand.Resources = ResourceIdentitySet{Version: baseline.Resources.Version, Resources: updated}
	return cand
}

type cmuxPinnedSession struct {
	scoped      *CmuxBackend
	socket      string
	pinnedPath  string
	workspaceID string
	generation  string
	cleanup     func()
}

func (p *cmuxPinnedSession) verifyGeneration() error {
	live, err := p.scoped.generation(p.pinnedPath)
	if err := verifyCloseGeneration(p.generation, live, err); err != nil {
		return err
	}
	if p.pinnedPath != p.socket {
		livePub, pubErr := p.scoped.generation(p.socket)
		if err := verifyCloseGeneration(p.generation, livePub, pubErr); err != nil {
			return err
		}
	}
	return nil
}

func pinCmuxSeatSession(b *CmuxBackend, binding BindingRecord, pinForWrite bool) (*cmuxPinnedSession, error) {
	if err := b.validateBindingContext(binding); err != nil {
		return nil, err
	}
	workspaceID, nonce, err := parseCmuxWorkspaceResource(binding)
	if err != nil {
		return nil, err
	}
	if nonce != binding.LaunchNonce {
		return nil, errors.New("cmux workspace nonce differs from binding")
	}
	socket := strings.TrimPrefix(binding.InstanceIdentity, cmuxInstancePrefix)
	if strings.TrimSpace(socket) == "" {
		return nil, errors.New("cmux binding has no socket identity")
	}
	generation := closeGeneration(binding)

	pinnedPath := socket
	cleanup := func() {}
	if pinForWrite {
		dir, mkErr := os.MkdirTemp("/tmp", "amq-cmux-")
		if mkErr != nil {
			return nil, fmt.Errorf("create cmux socket pin dir: %w", mkErr)
		}
		pinned := filepath.Join(dir, "s")
		if linkErr := os.Link(socket, pinned); linkErr != nil {
			_ = os.RemoveAll(dir)
			return nil, fmt.Errorf("pin cmux socket: %w", linkErr)
		}
		cleanup = func() { _ = os.RemoveAll(dir) }
		pinnedPath = pinned
	}
	copied := *b
	copied.run = func(ctx context.Context, args ...string) (string, error) {
		return b.run(ctx, append([]string{"--socket", pinnedPath}, args...)...)
	}
	scoped := &copied

	session := &cmuxPinnedSession{
		scoped:      scoped,
		socket:      socket,
		pinnedPath:  pinnedPath,
		workspaceID: workspaceID,
		generation:  generation,
		cleanup:     cleanup,
	}
	if err := session.verifyGeneration(); err != nil {
		cleanup()
		return nil, err
	}
	return session, nil
}

// inspectCmuxWorkspaceInventory reads workspaceID's terminal surfaces from the
// all-window cmux tree so workspaces in non-current cmux windows are resolved
// identically on dry-run, apply, and recovery.
func inspectCmuxWorkspaceInventory(ctx context.Context, b *CmuxBackend, workspaceID string) (bool, []string, error) {
	tree, err := b.allTree(ctx)
	if err != nil {
		return false, nil, err
	}
	var matched *cmuxTreeWorkspace
	for i := range tree.Workspaces {
		ws := &tree.Workspaces[i]
		if ws.ID == "" {
			return false, nil, errors.New("incomplete cmux all-window workspace inventory")
		}
		if ws.ID == workspaceID {
			if matched != nil {
				return false, nil, fmt.Errorf("duplicate cmux workspace %s", workspaceID)
			}
			matched = ws
		}
	}
	if matched == nil {
		return false, nil, nil
	}
	seen := make(map[string]struct{}, len(matched.Surfaces))
	var ids []string
	for _, sf := range matched.Surfaces {
		if sf.Type != "" && sf.Type != "terminal" {
			continue
		}
		if _, dup := seen[sf.ID]; dup {
			return false, nil, fmt.Errorf("duplicate cmux surface %s in workspace %s", sf.ID, workspaceID)
		}
		seen[sf.ID] = struct{}{}
		ids = append(ids, sf.ID)
	}
	if len(ids) == 0 {
		return false, nil, fmt.Errorf("cmux workspace %s has no terminal surfaces", workspaceID)
	}
	return true, ids, nil
}

// cmuxSurfacePresentGlobally queries the complete all-window cmux tree and
// reports whether targetSurfaceID exists anywhere on the server.
func cmuxSurfacePresentGlobally(ctx context.Context, b *CmuxBackend, targetSurfaceID string) (bool, error) {
	tree, err := b.allTree(ctx)
	if err != nil {
		return false, err
	}
	want := strings.ToLower(strings.TrimSpace(targetSurfaceID))
	_, ok := tree.Surfaces[want]
	return ok, nil
}

// cmuxWindowSelectedWorkspace returns the bound window ID and the currently
// selected workspace ID in that window using the all-window tree. Returns
// empty strings if the window or a distinct selected workspace cannot be
// established.
func cmuxWindowSelectedWorkspace(ctx context.Context, b *CmuxBackend, workspaceID string) (string, string) {
	tree, err := b.allTree(ctx)
	if err != nil {
		return "", ""
	}
	var targetWin string
	for _, ws := range tree.Workspaces {
		if ws.ID == workspaceID {
			targetWin = ws.WindowID
			break
		}
	}
	if targetWin == "" {
		return "", ""
	}
	for _, ws := range tree.Workspaces {
		if ws.WindowID == targetWin && ws.Selected && ws.ID != "" && ws.ID != workspaceID {
			return targetWin, ws.ID
		}
	}
	return "", ""
}

// restoreCmuxWindowSelectedWorkspace restores previousSelected only if both
// workspaces still belong to the preserved windowID and temporarySelected is
// still the active selection in that window.
func restoreCmuxWindowSelectedWorkspace(b *CmuxBackend, windowID, previousSelected, temporarySelected string) {
	if windowID == "" || previousSelected == "" || temporarySelected == "" || previousSelected == temporarySelected {
		return
	}
	ctx, cancel := b.inspectCallContext()
	defer cancel()
	tree, err := b.allTree(ctx)
	if err != nil {
		return
	}
	tempCurrent := false
	prevEligible := false
	for _, ws := range tree.Workspaces {
		if ws.WindowID != windowID {
			continue
		}
		if ws.ID == temporarySelected && ws.Selected {
			tempCurrent = true
		}
		if ws.ID == previousSelected && !ws.Selected {
			prevEligible = true
		}
	}
	if !tempCurrent || !prevEligible {
		return
	}
	_, _ = b.run(ctx, "select-workspace", "--workspace", previousSelected)
}

func refuseOpenCmuxSurface(handle, surfaceID, operation string, priorTicket *ExecutionTicket, stop bool, r *SeatReplaceResult) {
	reason := "seat_live_or_unverified"
	if stop {
		provider := ""
		if priorTicket != nil {
			provider = priorTicket.Provider
		}
		reason = StopLiveSeatReason(provider)
	}
	r.Target.StopSeam = "none"
	r.Target.StopState = "still_running"
	r.refuse(reason, fmt.Sprintf("cmux cannot verify whether open surface %s for %s is idle; exit and close surface %s in cmux, then rerun amq launch seat %s", surfaceID, handle, surfaceID, operation))
}

// replaceCmuxSeat executes `amq launch seat replace` on a cmux managed layout.
// Because cmux exposes no per-surface foreground process inspection, an open
// target surface is refused fail-closed until closed by the operator; once
// globally absent via tree --all, a new split is created off a surviving
// sibling over the vnode-pinned cmux socket.
func replaceCmuxSeat(req SeatReplaceRequest, binding BindingRecord, r SeatReplaceResult) SeatReplaceResult {
	if req.AbandonFailed {
		r.refuse("no_failed_replace_to_abandon", fmt.Sprintf("no unresolved failed seat replacement exists for %s", req.Handle))
		return r
	}
	cmuxBackend, err := resolveCmuxSeatBackend(req.Backends)
	if err != nil {
		r.refuse("backend_unsupported", err.Error())
		return r
	}

	targetRes, count := findBoundResource(binding, req.Handle)
	if count != 1 {
		r.refuse("seat_not_bound", fmt.Sprintf("handle %s is not bound in session %s", req.Handle, req.Session))
		return r
	}
	r.Target.PreviousResource = targetRes.OpaqueID
	r.Target.Resource = ""
	oldSurfaceID, err := parseCmuxSurfaceResource(targetRes.OpaqueID)
	if err != nil {
		r.refuse("invalid_bound_resource", fmt.Sprintf("bound resource %q for %s is not a cmux surface", targetRes.OpaqueID, req.Handle))
		return r
	}

	// Independent caller guard across all bound seats.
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
		r.refuse("seat_replace_unresolved", fmt.Sprintf("unresolved seat replace for %s; rerun amq launch seat replace --session %s --handle %s", other, req.Session, other))
		return r
	}

	// Load and validate prior ticket (when present).
	priorTicket, hasPriorTicket, tErr := loadOptionalExecutionTicket(req.Root, req.Handle)
	if tErr != nil {
		r.refuse("ticket_unverified", tErr.Error())
		return r
	}
	var priorTicketPtr *ExecutionTicket
	if hasPriorTicket {
		if err := validateSeatTicketForBinding(req.Root, binding, targetRes, priorTicket); err != nil {
			r.refuse("ticket_unverified", err.Error())
			return r
		}
		if priorTicket.Provider == CodexProvider && priorTicket.PreSpawnAcquire && priorTicket.State != ExecutionAcknowledged {
			r.refuse("ticket_acquisition_in_progress", fmt.Sprintf("codex pre-spawn acquisition for %s is not acknowledged; resolve it before replacing", req.Handle))
			return r
		}
		if !verifyRemoveTicketHoldersStale(&priorTicket, req.Handle, req.Stop, &r) {
			return r
		}
		pt := priorTicket
		priorTicketPtr = &pt
	}

	// Verify cmux context, server generation, workspace inventory, and global
	// absence of the previous surface (read-only preflight uses no socket link).
	pinned, ctxErr := pinCmuxSeatSession(cmuxBackend, binding, false)
	if ctxErr != nil {
		r.refuse("backend_unverified", ctxErr.Error())
		return r
	}
	defer pinned.cleanup()

	boundSurfaces, err := cmuxBoundSurfacesChecked(binding)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	siblingSurfaces, err := cmuxSiblingSurfaces(binding, req.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	hasWS, liveSurfaces, invErr := inspectCmuxWorkspaceInventory(req.Context, pinned.scoped, pinned.workspaceID)
	if invErr != nil {
		r.refuse("layout_unverified", invErr.Error())
		return r
	}
	if hasWS && slices.Contains(liveSurfaces, oldSurfaceID) {
		if sameStringSet(liveSurfaces, boundSurfaces) {
			refuseOpenCmuxSurface(req.Handle, oldSurfaceID, SeatOpReplace, priorTicketPtr, req.Stop, &r)
			return r
		}
		r.refuse("layout_unverified", fmt.Sprintf("bound cmux workspace %s surface inventory differs from binding", pinned.workspaceID))
		return r
	}
	presentGlobally, absErr := cmuxSurfacePresentGlobally(req.Context, pinned.scoped, oldSurfaceID)
	if absErr != nil {
		r.refuse("layout_unverified", fmt.Sprintf("cannot verify global absence of cmux surface %s: %v", oldSurfaceID, absErr))
		return r
	}
	if presentGlobally {
		r.refuse("seat_leaf_moved", fmt.Sprintf("cmux surface %s for %s is still live outside its bound workspace %s", oldSurfaceID, req.Handle, pinned.workspaceID))
		return r
	}
	if len(siblingSurfaces) == 0 {
		r.refuse("seat_terminal_absent", fmt.Sprintf("cmux workspace %s for sole seat %s has no surviving sibling to split; run amq launch or amq launch close", pinned.workspaceID, req.Handle))
		return r
	}
	if !hasWS || !sameStringSet(liveSurfaces, siblingSurfaces) {
		r.refuse("layout_unverified", fmt.Sprintf("bound cmux workspace %s surface inventory differs from binding", pinned.workspaceID))
		return r
	}

	// Build fresh plan and verify session-scoped declaration trust before locking.
	seatNonce, err := generateNonce()
	if err != nil {
		r.refuse("internal_error", err.Error())
		return r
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
	allFreshPlan, targetPlanned, freshDigest, authSnapshot, planReason, planErr := buildSeatReplaceFreshPlan(req, req.Config, amqExecutable, seatNonce)
	if planErr != nil {
		if planReason == "" {
			planReason = "seat_plan_failed"
		}
		r.refuse(planReason, planErr.Error())
		return r
	}
	r.TrustDigest = freshDigest
	r.Warning = targetPlanned.plan.SeatStatusWarning
	r.Target.ConversationDisposition = string(DispositionFresh)
	if req.KeepConversation {
		r.Target.ConversationDisposition = string(DispositionResumed)
		if priorTicketPtr == nil {
			r.refuse("ticket_unverified", "a previous execution ticket is required to compare a resumed seat")
			return r
		}
		req.KeepConversationPrevious = priorTicketPtr
		if err := validateKeepConversationPreflight(&req, *priorTicketPtr, targetPlanned); err != nil {
			r.refuse("keep_conversation_requires_model_only", err.Error())
			return r
		}
	}

	trusted, trustReason, trustErr := ensureSeatReplaceTrust(req, allFreshPlan, freshDigest, amqExecutable, seatNonce, &r)
	if trustErr != nil {
		r.refuse(trustReason, trustErr.Error())
		return r
	}
	if !trusted {
		r.refuse("untrusted_config_digest", "the launch plan requires local trust confirmation: run amq launch seat replace from a terminal and confirm it")
		return r
	}

	r.Target.StopSeam = "none"
	r.Target.StopState = "already_exited"
	r.Target.WakeState = "none"
	stopPlan, stopTargets, ok := preflightTargetVacancyOrStop(req, binding, req.Handle, targetRes.OpaqueID, priorTicketPtr, &r)
	if !ok {
		return r
	}
	if req.Stop && len(stopTargets) > 0 && stopTargets[0].StopState != "" {
		r.Target.StopState = stopTargets[0].StopState
	}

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
		r.Remedy = nil
		return r
	}

	// Acquire session lease and sorted handle locks across all bound handles.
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

	// Revalidate under held lease before any mutation.
	if _, jPresent, jErr := loadOptionalJournal(req.Root); jErr != nil || jPresent {
		r.refuse("launch_journal_unresolved", "a competing launch journal appeared before mutation")
		return r
	}
	liveBinding, bErr := LoadBinding(req.Root)
	if bErr != nil || !reflect.DeepEqual(liveBinding, binding) {
		r.refuse("binding_changed", "launch binding changed before seat replacement")
		return r
	}
	if req.Generation != "" && req.Generation != liveBinding.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before replacing the seat")
		return r
	}
	if other, uErr := unresolvedFreshSeatReplace(req.Root, binding, ""); uErr != nil || other != "" {
		r.refuse("seat_replace_unresolved", "a competing seat replacement appeared before mutation")
		return r
	}
	if err := verifyTicketMatchesPreflight(req.Root, req.Handle, priorTicketPtr); err != nil {
		r.refuse("ticket_changed", err.Error())
		return r
	}
	reloadedCfg, targetPlanned, reloadedAMQ, authReason, authErr := reloadAndVerifySeatAuth(req, seatNonce, freshDigest, authSnapshot, &r)
	if authErr != nil {
		r.refuse(authReason, authErr.Error())
		return r
	}
	r.SeatGeneration = seatNonce

	// Pin the cmux socket vnode before any mutating CLI call.
	pinnedWrite, pinErr := pinCmuxSeatSession(cmuxBackend, binding, true)
	if pinErr != nil {
		r.refuse("layout_changed", pinErr.Error())
		return r
	}
	defer pinnedWrite.cleanup()

	hasWS, liveSurfaces, invErr = inspectCmuxWorkspaceInventory(req.Context, pinnedWrite.scoped, pinnedWrite.workspaceID)
	if invErr != nil {
		r.refuse("layout_changed", invErr.Error())
		return r
	}
	presentGlobally, absErr = cmuxSurfacePresentGlobally(req.Context, pinnedWrite.scoped, oldSurfaceID)
	if absErr != nil || presentGlobally || !hasWS || !sameStringSet(liveSurfaces, siblingSurfaces) {
		r.refuse("layout_changed", fmt.Sprintf("bound cmux workspace %s changed before seat replacement", pinnedWrite.workspaceID))
		return r
	}

	// Retire leftover wake under the lease when --stop is set.
	if req.Stop && stopPlan != nil {
		stopWait := req.Wait
		if stopWait == 0 {
			stopWait = DefaultCloseStopWait
		}
		stopCtx, cancel := context.WithTimeout(req.Context, stopWait)
		defer cancel()
		checkState := func() error {
			cur, cErr := LoadBinding(req.Root)
			if cErr != nil || !reflect.DeepEqual(cur, binding) {
				return errors.New("launch binding changed during wake retirement")
			}
			if _, jp, je := loadOptionalJournal(req.Root); je != nil || jp {
				return errors.New("launch journal appeared during wake retirement")
			}
			return nil
		}
		_, wakeReason, wakeErr := stopPlan.Apply(stopCtx, stopTargets, checkState)
		if len(stopTargets) > 0 {
			r.Target.WakeState = stopTargets[0].WakeState
		}
		if wakeErr != nil {
			if wakeReason == "" {
				wakeReason = "wake_retire_failed"
			}
			r.refuse(wakeReason, wakeErr.Error())
			return r
		}
		if err := pinnedWrite.verifyGeneration(); err != nil {
			r.refuse("layout_changed", err.Error())
			return r
		}
		hasWS, liveSurfaces, invErr = inspectCmuxWorkspaceInventory(req.Context, pinnedWrite.scoped, pinnedWrite.workspaceID)
		if invErr != nil {
			r.refuse("layout_changed", invErr.Error())
			return r
		}
		presentGlobally, absErr = cmuxSurfacePresentGlobally(req.Context, pinnedWrite.scoped, oldSurfaceID)
		if absErr != nil || presentGlobally || !hasWS || !sameStringSet(liveSurfaces, siblingSurfaces) {
			r.refuse("layout_changed", fmt.Sprintf("bound cmux workspace %s changed during wake retirement", pinnedWrite.workspaceID))
			return r
		}
	} else {
		if _, _, ok := preflightTargetVacancyOrStop(req, binding, req.Handle, targetRes.OpaqueID, priorTicketPtr, &r); !ok {
			return r
		}
	}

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
	replacementTicket, err := plannedExecutionTicket(reconcileReq, targetPlanned, reloadedAMQ, LauncherCMux, binding.Profile)
	if err != nil {
		r.refuse("ticket_build_failed", err.Error())
		return r
	}
	line := agentCommand(CreateRequest{Root: req.Root, AMQPath: reloadedAMQ, ProjectRoot: req.ProjectRoot, Session: req.Session}, targetPlanned.plan)

	// Remember previously selected workspace and window in case waitHealthy temporarily selects workspaceID.
	selectionWindow, previousSelected := cmuxWindowSelectedWorkspace(req.Context, pinnedWrite.scoped, pinnedWrite.workspaceID)
	didSelect := false
	defer func() {
		if didSelect {
			restoreCmuxWindowSelectedWorkspace(pinnedWrite.scoped, selectionWindow, previousSelected, pinnedWrite.workspaceID)
		}
	}()

	// Snapshot prior conversation and ticket, then persist Phase: "intent".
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
	journal, err := newPathBSeatOpJournal(req, binding, priorTicketPtr, priorConvCopy, seatNonce, targetRev, targetRes.OpaqueID, freshDigest)
	if err != nil {
		r.refuse("journal_build_failed", err.Error())
		return r
	}
	if err := WriteJournal(req.Root, lease, journal); err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_cmux_intent_written"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	if !writeSeatReplaceTrust(req, &r) {
		return r
	}
	journal.SeatOp.Dispatched = true
	if err := WriteJournal(req.Root, lease, journal); err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_cmux_dispatched"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	if err := pinnedWrite.verifyGeneration(); err != nil {
		r.refuse("seat_replace_indeterminate", fmt.Sprintf("cmux generation changed before split: %v", err))
		return r
	}
	splitRaw, splitErr := pinnedWrite.scoped.runJSON(req.Context, "new-split", paneSplitDirection(binding.Placement.Effective.Layout),
		"--workspace", pinnedWrite.workspaceID, "--surface", liveSurfaces[len(liveSurfaces)-1], "--focus", "false")
	if splitErr != nil {
		r.refuse("seat_replace_indeterminate", fmt.Sprintf("cmux did not confirm creating replacement split: %v; inspect cmux workspaces and run amq cleanup --launch-journal --root %s --dry-run", splitErr, shellQuote(req.Root.Base())))
		return r
	}
	newSurfaceID, parseErr := parseCmuxSplitSurface(splitRaw)
	if parseErr != nil || slices.Contains(boundSurfaces, newSurfaceID) || slices.Contains(siblingSurfaces, newSurfaceID) {
		r.refuse("seat_replace_indeterminate", fmt.Sprintf("cmux split did not return a distinct replacement surface (%q)", strings.TrimSpace(splitRaw)))
		return r
	}

	cand := buildCmuxSeatCandidateBinding(binding, req.Handle, targetRev, newSurfaceID)
	journal.Phase = JournalCreated
	journal.SeatOp.Phase = SeatOpPhaseMutated
	journal.SeatOp.NewResource = cmuxSurfacePrefix + newSurfaceID
	journal.SeatOp.CandidateBinding = &cand
	if err := WriteJournal(req.Root, lease, journal); err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_cmux_mutated"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	expectedSurfaces := append(slices.Clone(siblingSurfaces), newSurfaceID)
	if err := pinnedWrite.verifyGeneration(); err != nil {
		r.Target.Resource = journal.SeatOp.NewResource
		r.refuse("seat_replace_partial", fmt.Sprintf("cmux server generation changed after split %s: %v", newSurfaceID, err))
		return r
	}
	hasWSNow, liveNow, iErr := inspectCmuxWorkspaceInventory(req.Context, pinnedWrite.scoped, pinnedWrite.workspaceID)
	if iErr != nil || !hasWSNow || !sameStringSet(liveNow, expectedSurfaces) {
		r.Target.Resource = journal.SeatOp.NewResource
		r.refuse("seat_replace_partial", fmt.Sprintf("cmux workspace %s inventory changed after split %s", pinnedWrite.workspaceID, newSurfaceID))
		return r
	}
	var hErr error
	if didSelect, hErr = pinnedWrite.scoped.waitHealthy(req.Context, pinnedWrite.workspaceID, len(expectedSurfaces)); hErr != nil {
		r.Target.Resource = journal.SeatOp.NewResource
		r.refuse("seat_replace_partial", fmt.Sprintf("cmux replacement surface %s did not become ready: %v", newSurfaceID, hErr))
		return r
	}

	pendingConv := targetPlanned.record
	if err := writeReplacementConversation(req, lease, pendingConv); err != nil {
		r.refuse("conversation_write_failed", err.Error())
		return r
	}
	replacementTicket.CmuxSeat = &cmuxExecution{Layout: binding.LaunchNonce, Workspace: pinnedWrite.workspaceID, Surface: newSurfaceID}
	if err := WriteExecutionTicket(req.Root, lease, replacementTicket); err != nil {
		r.refuse("ticket_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_cmux_ticket_staged"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Final pre-input verification of pinned socket generation and exact
	// workspace inventory immediately before sending the command line.
	if err := pinnedWrite.verifyGeneration(); err != nil {
		r.Target.Resource = journal.SeatOp.NewResource
		r.refuse("seat_replace_indeterminate", fmt.Sprintf("cmux server generation changed before submitting command to %s: %v", newSurfaceID, err))
		return r
	}
	hasWSNow, liveNow, iErr = inspectCmuxWorkspaceInventory(req.Context, pinnedWrite.scoped, pinnedWrite.workspaceID)
	if iErr != nil || !hasWSNow || !sameStringSet(liveNow, expectedSurfaces) {
		r.Target.Resource = journal.SeatOp.NewResource
		r.refuse("seat_replace_indeterminate", fmt.Sprintf("cmux workspace %s inventory changed before submitting command to %s", pinnedWrite.workspaceID, newSurfaceID))
		return r
	}
	if _, err := pinnedWrite.scoped.run(req.Context, "send", "--workspace", pinnedWrite.workspaceID, "--surface", newSurfaceID, "--", line); err != nil {
		r.Target.Resource = journal.SeatOp.NewResource
		r.refuse("seat_replace_indeterminate", fmt.Sprintf("cmux failed to send command to surface %s: %v", newSurfaceID, err))
		return r
	}
	if _, err := pinnedWrite.scoped.run(req.Context, "send-key", "--workspace", pinnedWrite.workspaceID, "--surface", newSurfaceID, "enter"); err != nil {
		r.Target.Resource = journal.SeatOp.NewResource
		r.refuse("seat_replace_indeterminate", fmt.Sprintf("cmux failed to submit command in surface %s: %v", newSurfaceID, err))
		return r
	}

	// Release lease so amq __launch-exec inside newSurfaceID can acquire its
	// execution lease, pass verifyCmuxDispatch, promote capture, and acknowledge.
	leaseReleased = true
	if err := lease.Release(); err != nil {
		r.refuse("lease_release_failed", err.Error())
		return r
	}

	return finishCmuxSeatReplacement(req, cmuxBackend, pinnedWrite, journal, newSurfaceID, pendingConv, r)
}

func proveCmuxSeatReplacement(ctx context.Context, req SeatReplaceRequest, pinned *cmuxPinnedSession, op *SeatOpIntent, newSurfaceID string) (exitedAfterAck bool, confirmed bool, fatalReason string, fatalErr error) {
	ticket, tErr := LoadExecutionTicket(req.Root, op.Handle)
	if tErr != nil || ticket.LaunchNonce != op.SeatNonce {
		return false, false, "", nil
	}
	dead := false
	if ticket.CmuxSeat != nil && ticket.CmuxSeat.Holder != nil {
		if state, _ := InspectHolder(*ticket.CmuxSeat.Holder); state == LeaseStale {
			dead = true
		}
	}
	if !dead {
		if present, pErr := cmuxSurfacePresentGlobally(ctx, pinned.scoped, newSurfaceID); pErr == nil && !present {
			dead = true
		}
	}
	if !executionProviderReadyForState(ticket, dead) {
		if present, pErr := cmuxSurfacePresentGlobally(ctx, pinned.scoped, newSurfaceID); pErr == nil && !present {
			return false, false, "seat_replace_exited_unconfirmed",
				fmt.Errorf("replacement cmux surface %s vanished before acknowledgement (ticket=%s); rerun amq launch seat replace --session %s --handle %s to settle absent",
					newSurfaceID, ticket.State, req.Session, op.Handle)
		}
		return false, false, "", nil
	}
	if ticket.CmuxSeat == nil || ticket.CmuxSeat.Layout != op.Baseline.LaunchNonce ||
		ticket.CmuxSeat.Workspace != pinned.workspaceID || ticket.CmuxSeat.Surface != newSurfaceID || ticket.CmuxSeat.Holder == nil {
		return false, false, "seat_replace_unconfirmed", errors.New("replacement execution ticket cmux anchor does not match replacement surface")
	}
	holder := *ticket.CmuxSeat.Holder
	state, _ := InspectHolder(holder)
	if state == LeaseStale {
		return true, true, "", nil
	}
	if state != LeaseValid {
		if present, pErr := cmuxSurfacePresentGlobally(ctx, pinned.scoped, newSurfaceID); pErr == nil && !present {
			return true, true, "", nil
		}
		return false, false, "", nil
	}
	image, err := ProcessExecutable(holder.PID)
	if err != nil {
		if st, _ := InspectHolder(holder); st == LeaseStale {
			return true, true, "", nil
		}
		return false, false, "", nil
	}
	path, identity, err := canonicalFile(image)
	if err != nil || path == ticket.AMQExecutable || identity == ticket.AMQExecutableIdentity {
		return false, false, "", nil
	}
	if req.CheckSeatRuntime != nil {
		wake, rtErr := req.CheckSeatRuntime(ticket, SeatReplacement)
		if rtErr != nil || wake == "" {
			if st, _ := InspectHolder(holder); st == LeaseStale {
				return true, true, "", nil
			}
			return false, false, "", nil
		}
	}
	if st, _ := InspectHolder(holder); st == LeaseStale {
		return true, true, "", nil
	} else if st != LeaseValid {
		return false, false, "", nil
	}
	return false, true, "", nil
}

func finishCmuxSeatReplacement(req SeatReplaceRequest, cmuxBackend *CmuxBackend, pinned *cmuxPinnedSession, journal LaunchJournal, newSurfaceID string, pendingConv ConversationRecord, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	r.SeatGeneration = op.SeatNonce
	r.Target.Resource = op.NewResource

	timeout, poll := cmuxBackend.healthBudget()
	ctx, cancel := context.WithTimeout(req.Context, timeout)
	defer cancel()
	exitedAfterAck := false
	for {
		exited, ok, fatalReason, fatalErr := proveCmuxSeatReplacement(ctx, req, pinned, op, newSurfaceID)
		if fatalErr != nil {
			r.refuse(fatalReason, fatalErr.Error())
			return r
		}
		if ok {
			exitedAfterAck = exited
			break
		}
		if cmuxBackend.doSleep(ctx, poll) != nil || ctx.Err() != nil {
			r.refuse("seat_replace_unconfirmed",
				fmt.Sprintf("replacement in cmux surface %s did not acknowledge within %s; rerun amq launch seat replace --session %s --handle %s",
					newSurfaceID, timeout, req.Session, op.Handle))
			return r
		}
	}

	return publishCmuxSeatReplacement(req, pinned, journal, newSurfaceID, pendingConv, exitedAfterAck, r)
}

func publishCmuxSeatReplacement(req SeatReplaceRequest, pinned *cmuxPinnedSession, journal LaunchJournal, newSurfaceID string, pendingConv ConversationRecord, exitedAfterAck bool, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	cand := *op.CandidateBinding

	publish, err := acquireExecutionLease(req.Root, op.SeatNonce)
	if err != nil {
		r.refuse(seatLeaseErrorReason(err), seatLeaseErrorRemedy(err))
		return r
	}
	defer func() {
		if relErr := publish.Release(); relErr != nil && r.ExitCode == 0 {
			r.refuse("lease_release_failed", relErr.Error())
		}
	}()
	if err := publish.LockHandles(boundHandlesSorted(op.Baseline)...); err != nil {
		r.refuse("handle_lock_unavailable", err.Error())
		return r
	}

	liveJournal, hasLiveJournal, jErr := loadOptionalJournal(req.Root)
	if jErr != nil || !hasLiveJournal || !reflect.DeepEqual(liveJournal, journal) {
		r.refuse("launch_journal_unresolved", "seat replacement journal changed before publication; rerun to inspect current state")
		return r
	}
	current, bErr := LoadBinding(req.Root)
	if bErr != nil || (!reflect.DeepEqual(current, op.Baseline) && !reflect.DeepEqual(current, cand)) {
		r.refuse("binding_changed", "layout binding changed before confirmation")
		return r
	}
	if req.Generation != "" && req.Generation != current.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before finishing seat replacement")
		return r
	}
	ticket, tErr := LoadExecutionTicket(req.Root, op.Handle)
	if tErr != nil || ticket.LaunchNonce != op.SeatNonce || !executionProviderReadyForState(ticket, exitedAfterAck) {
		r.refuse("seat_replace_unconfirmed", "replacement execution ticket is not acknowledged")
		return r
	}
	if ticket.CmuxSeat == nil || ticket.CmuxSeat.Layout != op.Baseline.LaunchNonce ||
		ticket.CmuxSeat.Workspace != pinned.workspaceID || ticket.CmuxSeat.Surface != newSurfaceID || ticket.CmuxSeat.Holder == nil {
		r.refuse("seat_replace_unconfirmed", "replacement execution ticket cmux anchor does not match replacement surface")
		return r
	}

	if err := pinned.verifyGeneration(); err != nil {
		r.refuse("layout_changed", fmt.Sprintf("cmux server generation changed before publication: %v", err))
		return r
	}
	candSurfaces, err := cmuxBoundSurfacesChecked(cand)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	siblingSurfaces, err := cmuxSiblingSurfaces(op.Baseline, op.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	hasWS, liveSurfaces, invErr := inspectCmuxWorkspaceInventory(req.Context, pinned.scoped, pinned.workspaceID)
	if invErr != nil {
		r.refuse("layout_changed", invErr.Error())
		return r
	}
	switch {
	case hasWS && sameStringSet(liveSurfaces, candSurfaces):
		if st, _ := InspectHolder(*ticket.CmuxSeat.Holder); st == LeaseStale {
			exitedAfterAck = true
		}
	default:
		present, pErr := cmuxSurfacePresentGlobally(req.Context, pinned.scoped, newSurfaceID)
		if pErr != nil {
			r.refuse("layout_changed", pErr.Error())
			return r
		}
		if present {
			r.refuse("seat_leaf_moved", fmt.Sprintf("replacement cmux surface %s moved outside bound workspace %s", newSurfaceID, pinned.workspaceID))
			return r
		}
		if (len(siblingSurfaces) > 0 && hasWS && sameStringSet(liveSurfaces, siblingSurfaces)) || (len(siblingSurfaces) == 0 && !hasWS) {
			exitedAfterAck = true
		} else {
			r.refuse("layout_changed", fmt.Sprintf("bound cmux workspace %s changed before publication", pinned.workspaceID))
			return r
		}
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

	// Publish CandidateBinding (with NewResource and rotated Revision).
	if !reflect.DeepEqual(current, cand) {
		if err := WriteBinding(req.Root, publish, cand); err != nil {
			r.refuse("binding_write_failed", err.Error())
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_cmux_binding_published"); err != nil {
			r.refuse("crash_injected", err.Error())
			return r
		}
	}

	if err := ClearJournal(req.Root, publish, liveJournal); err != nil {
		r.refuse("journal_clear_failed", err.Error())
		return r
	}

	r.Generation = op.TargetRevision
	r.Binding = "updated"
	r.Target.Resource = op.NewResource
	r.Target.ConversationDisposition = string(DispositionFresh)
	if req.KeepConversation {
		r.Target.ConversationDisposition = string(DispositionResumed)
	}
	if exitedAfterAck {
		r.refuse("seat_replace_exited_after_ack",
			fmt.Sprintf("replacement for %s acknowledged its new conversation and then exited; binding updated and journal cleared — fix .amq/launch.json if needed and rerun amq launch seat replace", op.Handle))
		return r
	}
	r.Outcome = "replaced"
	r.Reason = "replaced"
	r.ExitCode = 0
	r.ActionRequired = false
	r.Remedy = nil
	return r
}

func resumeCmuxSeatReplace(req SeatReplaceRequest, journal LaunchJournal, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	r.setBackend(op.Baseline.Backend)
	r.setBindingGenerations(op.Baseline)
	r.SeatGeneration = op.SeatNonce
	r.TrustDigest = op.TrustDigest
	r.Target.PreviousResource = op.OldResource
	r.Target.Resource = op.NewResource
	r.SiblingsUntouched = siblingHandlesSorted(op.Baseline, op.Handle)
	if refuseFailedSeatWithoutAbandon(req, op, &r) {
		return r
	}

	curBinding, hasBinding, bErr := loadOptionalBinding(req.Root)
	if bErr != nil {
		r.refuse("binding_unreadable", bErr.Error())
		return r
	}
	if !hasBinding {
		r.Binding = "absent"
		r.Generation = ""
		if req.Generation != "" {
			r.refuse("generation_mismatch", "binding is absent; inspect before retrying")
			return r
		}
		r.refuse("binding_changed", "binding.json disappeared during interrupted seat replacement")
		return r
	}
	r.setBindingGenerations(curBinding)
	if req.Generation != "" && req.Generation != curBinding.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before resuming seat replacement")
		return r
	}
	isBaseline := reflect.DeepEqual(curBinding, op.Baseline)
	isPublished := op.CandidateBinding != nil && reflect.DeepEqual(curBinding, *op.CandidateBinding)
	if !isBaseline && !isPublished {
		r.refuse("binding_changed", "binding.json does not match the recorded seat replacement baseline or candidate")
		return r
	}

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

	cmuxBackend, err := resolveCmuxSeatBackend(req.Backends)
	if err != nil {
		r.refuse("backend_unsupported", err.Error())
		return r
	}
	pinned, ctxErr := pinCmuxSeatSession(cmuxBackend, op.Baseline, !req.DryRun)
	if ctxErr != nil {
		r.refuse("backend_unverified", ctxErr.Error())
		return r
	}
	defer pinned.cleanup()

	oldSurfaceID, err := parseCmuxSurfaceResource(op.OldResource)
	if err != nil {
		r.refuse("invalid_bound_resource", fmt.Sprintf("invalid old resource %q in cmux seat journal", op.OldResource))
		return r
	}
	siblingSurfaces, err := cmuxSiblingSurfaces(op.Baseline, op.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	hasWS, liveSurfaces, invErr := inspectCmuxWorkspaceInventory(req.Context, pinned.scoped, pinned.workspaceID)
	if invErr != nil {
		r.refuse("layout_unverified", invErr.Error())
		return r
	}

	// Row 1: Crash after WriteBinding published CandidateBinding and before ClearJournal.
	if isPublished {
		if req.AbandonFailed {
			r.refuse("seat_replace_progressed_evidence", "replacement binding is already published; rerun without --abandon-failed to finalize")
			return r
		}
		newSurfaceID, err := parseCmuxSurfaceResource(op.NewResource)
		if err != nil {
			r.refuse("invalid_bound_resource", fmt.Sprintf("invalid new resource %q in cmux seat journal", op.NewResource))
			return r
		}
		ticket, hasTicket, tErr := loadOptionalExecutionTicket(req.Root, op.Handle)
		if tErr != nil || !hasTicket || ticket.LaunchNonce != op.SeatNonce ||
			ticket.CmuxSeat == nil || ticket.CmuxSeat.Layout != op.Baseline.LaunchNonce ||
			ticket.CmuxSeat.Workspace != pinned.workspaceID || ticket.CmuxSeat.Surface != newSurfaceID || ticket.CmuxSeat.Holder == nil {
			r.refuse("seat_replace_unfinished", "published seat replacement ticket is not acknowledged; inspect execution state")
			return r
		}
		candSurfaces, err := cmuxBoundSurfacesChecked(*op.CandidateBinding)
		if err != nil {
			r.refuse("invalid_bound_resource", err.Error())
			return r
		}
		exitedAfterAck := false
		switch {
		case hasWS && sameStringSet(liveSurfaces, candSurfaces):
			if st, _ := InspectHolder(*ticket.CmuxSeat.Holder); st == LeaseStale {
				exitedAfterAck = true
			}
		default:
			present, pErr := cmuxSurfacePresentGlobally(req.Context, pinned.scoped, newSurfaceID)
			if pErr != nil {
				r.refuse("layout_unverified", pErr.Error())
				return r
			}
			if present {
				r.refuse("seat_leaf_moved", fmt.Sprintf("published replacement cmux surface %s moved outside bound workspace %s", newSurfaceID, pinned.workspaceID))
				return r
			}
			if (len(siblingSurfaces) > 0 && hasWS && sameStringSet(liveSurfaces, siblingSurfaces)) || (len(siblingSurfaces) == 0 && !hasWS) {
				exitedAfterAck = true
			} else {
				r.refuse("layout_unverified", fmt.Sprintf("bound cmux workspace %s does not match published candidate binding", pinned.workspaceID))
				return r
			}
		}
		if !executionProviderReadyForState(ticket, exitedAfterAck) {
			r.refuse("seat_replace_unfinished", "published replacement ticket has no confirmed execution evidence; inspect execution state")
			return r
		}
		if req.DryRun {
			state, lErr := inspectLeaseLocked(req.Root)
			if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
				r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
				return r
			}
			if exitedAfterAck {
				r.refuse("seat_replace_exited_after_ack", "confirmed replacement exited after binding publication; rerun apply to clear the finalized journal")
				return r
			}
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_finish_published", "would_finish_published", 0, false
			return r
		}
		pendingConv, convErr := replacementConversation(req, "", op.SeatNonce)
		if convErr != nil {
			r.refuse("conversation_unreadable", convErr.Error())
			return r
		}
		return publishCmuxSeatReplacement(req, pinned, journal, newSurfaceID, pendingConv, exitedAfterAck, r)
	}

	// Row 2: Crash after Phase: "intent".
	if op.Phase == SeatOpPhaseIntent {
		if req.AbandonFailed {
			r.refuse("no_failed_replace_to_abandon", "intent journal has no confirmed replacement surface; rerun without --abandon-failed to inspect or roll back")
			return r
		}
		oldPresent, oldErr := cmuxSurfacePresentGlobally(req.Context, pinned.scoped, oldSurfaceID)
		if oldErr != nil {
			r.refuse("layout_unverified", oldErr.Error())
			return r
		}
		// Never treat exact sibling inventory as zero effect once new-split was
		// dispatched: the operator may have moved the unrecorded split to another
		// cmux workspace or window.
		zeroEffect := !op.Dispatched && hasWS && len(siblingSurfaces) > 0 && sameStringSet(liveSurfaces, siblingSurfaces) && !oldPresent
		if !zeroEffect {
			if op.Dispatched {
				r.refuse("seat_replace_unfinished",
					fmt.Sprintf("cmux split for %s was dispatched without recording the new surface id; inspect cmux workspaces (including workspace %s and any moved split) and run amq cleanup --launch-journal --root %s --dry-run before retrying",
						op.Handle, pinned.workspaceID, shellQuote(req.Root.Base())))
				return r
			}
			r.refuse("seat_replace_unfinished",
				fmt.Sprintf("cmux workspace %s state differs from baseline before rollback; inspect cmux workspaces and run amq cleanup --launch-journal --root %s --dry-run before retrying",
					pinned.workspaceID, shellQuote(req.Root.Base())))
			return r
		}
		if err := verifyPathBIntentRollbackAdmissible(req.Root, op); err != nil {
			r.refuse("seat_rollback_conflict", err.Error())
			return r
		}
		if req.DryRun {
			state, lErr := inspectLeaseLocked(req.Root)
			if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
				r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
				return r
			}
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_rollback_clean", "would_rollback_clean", 0, false
			return r
		}
		return rollbackCmuxIntentUnderLease(req, pinned, journal, siblingSurfaces, oldSurfaceID, r)
	}

	// Row 4 / 5 / 6: Phase: "mutated" (NewResource recorded in journal, binding still Baseline).
	newSurfaceID, err := parseCmuxSurfaceResource(op.NewResource)
	if err != nil {
		r.refuse("invalid_bound_resource", fmt.Sprintf("invalid new resource %q in cmux seat journal", op.NewResource))
		return r
	}
	oldPresent, oldErr := cmuxSurfacePresentGlobally(req.Context, pinned.scoped, oldSurfaceID)
	if oldErr != nil {
		r.refuse("layout_unverified", oldErr.Error())
		return r
	}
	if oldPresent {
		r.refuse("seat_replace_partial",
			fmt.Sprintf("old cmux surface %s is still live alongside replacement surface %s; close both surfaces and rerun amq launch seat replace --session %s --handle %s",
				oldSurfaceID, newSurfaceID, req.Session, op.Handle))
		return r
	}

	candSurfaces, err := cmuxBoundSurfacesChecked(*op.CandidateBinding)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}

	curTicket, hasTicket, tErr := loadOptionalExecutionTicket(req.Root, op.Handle)
	if tErr != nil {
		r.refuse("ticket_unverified", tErr.Error())
		return r
	}
	ticketForSeatNonce := hasTicket && curTicket.LaunchNonce == op.SeatNonce

	newPresent, newErr := cmuxSurfacePresentGlobally(req.Context, pinned.scoped, newSurfaceID)
	if newErr != nil {
		r.refuse("layout_unverified", newErr.Error())
		return r
	}

	// Case A: Both OldResource and NewResource are globally absent.
	if !newPresent {
		if len(siblingSurfaces) > 0 && (!hasWS || !sameStringSet(liveSurfaces, siblingSurfaces)) {
			r.refuse("layout_unverified", fmt.Sprintf("surviving siblings in cmux workspace %s do not match baseline", pinned.workspaceID))
			return r
		}
		if err := verifySettlingAbsentArtifactsAdmissible(req.Root, op, req.AbandonFailed); err != nil {
			if req.AbandonFailed {
				r.refuse("seat_replace_progressed_evidence", fmt.Sprintf("cannot abandon progressed seat replace for %s: %v", op.Handle, err))
			} else {
				r.refuse("seat_replace_unfinished", fmt.Sprintf("cmux replacement surface %s is absent while artifacts progressed (%v); inspect before reconciling", newSurfaceID, err))
			}
			return r
		}
		if !verifyRemoveTicketHoldersStale(op.PriorTicket, op.Handle, req.Stop, &r) {
			return r
		}
		if ticketForSeatNonce && !verifyRemoveTicketHoldersStale(&curTicket, op.Handle, req.Stop, &r) {
			return r
		}
		stopPlan, stopTargets, ok := preflightTargetVacancyOrStop(req, op.Baseline, op.Handle, settlingTargetResource(op), op.PriorTicket, &r)
		if !ok {
			return r
		}
		if req.Stop && len(stopTargets) > 0 && stopTargets[0].StopState != "" {
			r.Target.StopState = stopTargets[0].StopState
		}
		disposition := SeatSettlementSettleAbsent
		if req.AbandonFailed {
			disposition = SeatSettlementAbandon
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
		return enterCmuxSettlingAbsentFromMutated(req, pinned, journal, disposition, stopPlan, stopTargets, r)
	}

	// NewResource is still present somewhere in cmux.
	if !hasWS || !sameStringSet(liveSurfaces, candSurfaces) {
		r.refuse("seat_leaf_moved", fmt.Sprintf("replacement cmux surface %s moved outside bound workspace %s or sibling inventory drifted", newSurfaceID, pinned.workspaceID))
		return r
	}

	// Crash after Phase: "mutated" BEFORE SeatNonce ticket was written:
	// never write a late ticket after OS lease release and never close an open
	// cmux surface whose foreground state cannot be verified.
	if !ticketForSeatNonce {
		if req.AbandonFailed {
			refuseOpenCmuxSurface(op.Handle, newSurfaceID, SeatOpReplace, op.PriorTicket, req.Stop, &r)
			return r
		}
		r.refuse("seat_replace_partial",
			fmt.Sprintf("cmux created replacement surface %s before the replacement ticket was written; close surface %s in cmux and rerun amq launch seat replace --session %s --handle %s to settle absent",
				newSurfaceID, newSurfaceID, req.Session, op.Handle))
		return r
	}

	// Ticket for SeatNonce IS on disk and newSurfaceID is in the bound workspace.
	exitedAfterAck := false
	if curTicket.CmuxSeat != nil && curTicket.CmuxSeat.Holder != nil {
		if st, _ := InspectHolder(*curTicket.CmuxSeat.Holder); st == LeaseStale {
			exitedAfterAck = true
		}
	}
	if executionProviderReadyForState(curTicket, exitedAfterAck) {
		if req.AbandonFailed {
			r.refuse("seat_replace_progressed_evidence", "replacement already acknowledged its new conversation; rerun without --abandon-failed to finalize")
			return r
		}
		if req.DryRun {
			state, lErr := inspectLeaseLocked(req.Root)
			if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
				r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
				return r
			}
			if exitedAfterAck {
				r.refuse("seat_replace_exited_after_ack", "replacement acknowledged its new conversation and then exited; rerun apply to publish updated binding and clear journal")
				return r
			}
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_resume_verification", "would_resume_verification", 0, false
			return r
		}
		pendingConv, convErr := replacementConversation(req, "", op.SeatNonce)
		if convErr != nil {
			r.refuse("conversation_unreadable", convErr.Error())
			return r
		}
		if exitedAfterAck {
			return publishCmuxSeatReplacement(req, pinned, journal, newSurfaceID, pendingConv, true, r)
		}
		return finishCmuxSeatReplacement(req, cmuxBackend, pinned, journal, newSurfaceID, pendingConv, r)
	}

	// Ticket is NOT yet acknowledged while newSurfaceID is still open in cmux.
	if req.AbandonFailed {
		refuseOpenCmuxSurface(op.Handle, newSurfaceID, SeatOpReplace, op.PriorTicket, req.Stop, &r)
		return r
	}
	if req.DryRun {
		state, lErr := inspectLeaseLocked(req.Root)
		if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
			r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
			return r
		}
		r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_resume_verification", "would_resume_verification", 0, false
		return r
	}
	pendingConv, convErr := replacementConversation(req, "", op.SeatNonce)
	if convErr != nil {
		r.refuse("conversation_unreadable", convErr.Error())
		return r
	}
	return finishCmuxSeatReplacement(req, cmuxBackend, pinned, journal, newSurfaceID, pendingConv, r)
}

func rollbackCmuxIntentUnderLease(req SeatReplaceRequest, pinned *cmuxPinnedSession, journal LaunchJournal, siblingSurfaces []string, oldSurfaceID string, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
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
	liveJournal, hasLiveJournal, jErr := loadOptionalJournal(req.Root)
	if jErr != nil || !hasLiveJournal || !reflect.DeepEqual(liveJournal, journal) {
		r.refuse("launch_journal_unresolved", "seat replacement journal changed before lock acquisition")
		return r
	}
	liveBinding, bErr := LoadBinding(req.Root)
	if bErr != nil || !reflect.DeepEqual(liveBinding, op.Baseline) {
		r.refuse("binding_changed", "binding changed before clean rollback")
		return r
	}
	if err := pinned.verifyGeneration(); err != nil {
		r.refuse("layout_changed", err.Error())
		return r
	}
	hasWS, liveSurfaces, invErr := inspectCmuxWorkspaceInventory(req.Context, pinned.scoped, pinned.workspaceID)
	if invErr != nil {
		r.refuse("layout_changed", invErr.Error())
		return r
	}
	oldPresent, oldErr := cmuxSurfacePresentGlobally(req.Context, pinned.scoped, oldSurfaceID)
	if oldErr != nil {
		r.refuse("layout_changed", oldErr.Error())
		return r
	}
	zeroEffect := !op.Dispatched && hasWS && len(siblingSurfaces) > 0 && sameStringSet(liveSurfaces, siblingSurfaces) && !oldPresent
	if !zeroEffect {
		r.refuse("seat_replace_unfinished",
			fmt.Sprintf("cmux workspace state cannot prove zero effect before rollback; inspect cmux workspaces and run amq cleanup --launch-journal --root %s --dry-run before retrying",
				shellQuote(req.Root.Base())))
		return r
	}
	if err := restoreAttemptSnapshots(req.Root, lease, op.Handle, op.SeatNonce, op.PriorTicket, op.PriorConversation, false); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
		return r
	}
	if err := ClearJournal(req.Root, lease, liveJournal); err != nil {
		r.refuse("journal_clear_failed", err.Error())
		return r
	}
	r.refuse("seat_op_aborted_clean", "previous cmux seat replace attempt made no backend mutation and snapshots were restored cleanly; rerun amq launch seat replace")
	return r
}

func enterCmuxSettlingAbsentFromMutated(req SeatReplaceRequest, pinned *cmuxPinnedSession, journal LaunchJournal, disposition string, stopPlan StopSeatPlan, stopTargets []LayoutCloseTarget, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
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
	liveJournal, hasLiveJournal, jErr := loadOptionalJournal(req.Root)
	if jErr != nil || !hasLiveJournal || !reflect.DeepEqual(liveJournal, journal) {
		r.refuse("launch_journal_unresolved", "seat replacement journal changed before settlement")
		return r
	}
	liveBinding, bErr := LoadBinding(req.Root)
	if bErr != nil || !reflect.DeepEqual(liveBinding, op.Baseline) {
		r.refuse("binding_changed", "binding changed before settlement")
		return r
	}
	if err := verifySettlingAbsentArtifactsAdmissible(req.Root, op, req.AbandonFailed); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
		return r
	}
	if !verifyRemoveTicketHoldersStale(op.PriorTicket, op.Handle, req.Stop, &r) {
		return r
	}
	if curTicket, hasT, tErr := loadOptionalExecutionTicket(req.Root, op.Handle); tErr != nil {
		r.refuse("ticket_unverified", tErr.Error())
		return r
	} else if hasT && !verifyRemoveTicketHoldersStale(&curTicket, op.Handle, req.Stop, &r) {
		return r
	}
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
				return errors.New("seat replacement journal changed during wake retirement")
			}
			curB, cbErr := LoadBinding(req.Root)
			if cbErr != nil || !reflect.DeepEqual(curB, op.Baseline) {
				return errors.New("launch binding changed during wake retirement")
			}
			return nil
		}
		_, wakeReason, wakeErr := stopPlan.Apply(stopCtx, stopTargets, checkState)
		if len(stopTargets) > 0 {
			r.Target.WakeState = stopTargets[0].WakeState
		}
		if wakeErr != nil {
			if wakeReason == "" {
				wakeReason = "wake_retire_failed"
			}
			r.refuse(wakeReason, wakeErr.Error())
			return r
		}
	} else {
		if _, _, ok := preflightTargetVacancyOrStop(req, op.Baseline, op.Handle, settlingTargetResource(op), op.PriorTicket, &r); !ok {
			return r
		}
	}

	settlement := buildSeatOpSettlement(op.Baseline, op.Handle, op.TargetRevision, disposition)
	settling := liveJournal
	settlingOp := *liveJournal.SeatOp
	settlingOp.Phase = SeatOpPhaseSettlingAbsent
	settlingOp.CandidateBinding = nil
	settlingOp.Settlement = settlement
	settling.SeatOp = &settlingOp
	if err := WriteJournal(req.Root, lease, settling); err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_cmux_settling_written"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}
	return applyCmuxSettlingAbsentSteps(req, pinned, lease, settling, r)
}

func resumeCmuxSettlingAbsentSeatOp(req SeatReplaceRequest, journal LaunchJournal, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	settlement := op.Settlement
	targetRes := settlingTargetResource(op)
	r.setBackend(op.Baseline.Backend)
	r.setBindingGenerations(op.Baseline)
	r.SeatGeneration = op.SeatNonce
	r.Target.PreviousResource = op.OldResource
	r.Target.Resource = targetRes
	r.SiblingsUntouched = siblingHandlesSorted(op.Baseline, op.Handle)

	curBinding, hasBinding, bErr := loadOptionalBinding(req.Root)
	if bErr != nil {
		r.refuse("binding_unreadable", bErr.Error())
		return r
	}
	if !validateSettlingAbsentBinding(req.Generation, op, curBinding, hasBinding, &r) {
		return r
	}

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

	cmuxBackend, err := resolveCmuxSeatBackend(req.Backends)
	if err != nil {
		r.refuse("backend_unsupported", err.Error())
		return r
	}
	pinned, ctxErr := pinCmuxSeatSession(cmuxBackend, op.Baseline, !req.DryRun)
	if ctxErr != nil {
		r.refuse("backend_unverified", ctxErr.Error())
		return r
	}
	defer pinned.cleanup()

	targetSurfaceID, err := parseCmuxSurfaceResource(targetRes)
	if err != nil {
		r.refuse("invalid_bound_resource", fmt.Sprintf("invalid cmux resource %q in settlement journal", targetRes))
		return r
	}
	siblingSurfaces, err := cmuxSiblingSurfaces(op.Baseline, op.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	if refuseFailedSeatWithoutAbandon(req, op, &r) {
		return r
	}
	if err := verifySettlingAbsentArtifactsAdmissible(req.Root, op, req.AbandonFailed || op.abandonConsented()); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
		return r
	}

	present, pErr := cmuxSurfacePresentGlobally(req.Context, pinned.scoped, targetSurfaceID)
	if pErr != nil {
		r.refuse("layout_unverified", pErr.Error())
		return r
	}
	if present {
		refuseOpenCmuxSurface(op.Handle, targetSurfaceID, SeatOpReplace, op.PriorTicket, req.Stop, &r)
		return r
	}
	if !settlement.BindingAbsent {
		hasWS, liveSurfaces, invErr := inspectCmuxWorkspaceInventory(req.Context, pinned.scoped, pinned.workspaceID)
		if invErr != nil || !hasWS || !sameStringSet(liveSurfaces, siblingSurfaces) {
			r.refuse("layout_unverified", fmt.Sprintf("surviving siblings in cmux workspace %s do not match baseline", pinned.workspaceID))
			return r
		}
	}
	if !verifyRemoveTicketHoldersStale(op.PriorTicket, op.Handle, req.Stop, &r) {
		return r
	}
	if curTicket, hasT, tErr := loadOptionalExecutionTicket(req.Root, op.Handle); tErr != nil {
		r.refuse("ticket_unverified", tErr.Error())
		return r
	} else if hasT && !verifyRemoveTicketHoldersStale(&curTicket, op.Handle, req.Stop, &r) {
		return r
	}
	stopPlan, stopTargets, ok := preflightTargetVacancyOrStop(req, op.Baseline, op.Handle, targetRes, op.PriorTicket, &r)
	if !ok {
		return r
	}
	if req.Stop && len(stopTargets) > 0 && stopTargets[0].StopState != "" {
		r.Target.StopState = stopTargets[0].StopState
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
	liveJournal, hasLiveJournal, jErr := loadOptionalJournal(req.Root)
	if jErr != nil || !hasLiveJournal || !reflect.DeepEqual(liveJournal, journal) {
		r.refuse("launch_journal_unresolved", "launch settlement journal changed before lock acquisition")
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
	if !verifyRemoveTicketHoldersStale(liveJournal.SeatOp.PriorTicket, liveJournal.SeatOp.Handle, req.Stop, &r) {
		return r
	}
	if curTicket, hasT, tErr := loadOptionalExecutionTicket(req.Root, liveJournal.SeatOp.Handle); tErr != nil {
		r.refuse("ticket_unverified", tErr.Error())
		return r
	} else if hasT && !verifyRemoveTicketHoldersStale(&curTicket, liveJournal.SeatOp.Handle, req.Stop, &r) {
		return r
	}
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
		if len(stopTargets) > 0 {
			r.Target.WakeState = stopTargets[0].WakeState
		}
		if wakeErr != nil {
			if wakeReason == "" {
				wakeReason = "wake_retire_failed"
			}
			r.refuse(wakeReason, wakeErr.Error())
			return r
		}
	} else {
		if _, _, ok := preflightTargetVacancyOrStop(req, liveJournal.SeatOp.Baseline, liveJournal.SeatOp.Handle, targetRes, liveJournal.SeatOp.PriorTicket, &r); !ok {
			return r
		}
	}
	return applyCmuxSettlingAbsentSteps(req, pinned, lease, liveJournal, r)
}

func applyCmuxSettlingAbsentSteps(req SeatReplaceRequest, pinned *cmuxPinnedSession, lease *Lease, journal LaunchJournal, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	settlement := op.Settlement
	targetRes := settlingTargetResource(op)
	targetSurfaceID, _ := parseCmuxSurfaceResource(targetRes)

	if err := pinned.verifyGeneration(); err != nil {
		r.refuse("layout_changed", err.Error())
		return r
	}
	siblingSurfaces, err := cmuxSiblingSurfaces(op.Baseline, op.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}

	// Confirm global absence of targetSurfaceID (and OldResource if distinct)
	// and exact surviving sibling inventory before mutating durable artifacts.
	if present, pErr := cmuxSurfacePresentGlobally(req.Context, pinned.scoped, targetSurfaceID); pErr != nil || present {
		if pErr == nil && present {
			refuseOpenCmuxSurface(op.Handle, targetSurfaceID, SeatOpReplace, op.PriorTicket, req.Stop, &r)
			return r
		}
		r.refuse("seat_close_unconfirmed", fmt.Sprintf("cmux surface %s is not confirmed globally absent: %v", targetSurfaceID, pErr))
		return r
	}
	if op.NewResource != "" && op.OldResource != "" && op.OldResource != op.NewResource {
		if oldSurfaceID, pErr := parseCmuxSurfaceResource(op.OldResource); pErr == nil {
			if oldPresent, oErr := cmuxSurfacePresentGlobally(req.Context, pinned.scoped, oldSurfaceID); oErr != nil || oldPresent {
				r.refuse("seat_close_unconfirmed", fmt.Sprintf("old cmux surface %s is not confirmed globally absent", oldSurfaceID))
				return r
			}
		}
	}
	if !settlement.BindingAbsent {
		hasWS, liveSurfaces, invErr := inspectCmuxWorkspaceInventory(req.Context, pinned.scoped, pinned.workspaceID)
		if invErr != nil || !hasWS || !sameStringSet(liveSurfaces, siblingSurfaces) {
			r.refuse("layout_changed", fmt.Sprintf("surviving siblings in cmux workspace %s changed before settlement commit", pinned.workspaceID))
			return r
		}
	}
	if err := callCrashHook(req.CrashHook, "seat_settling_pane_closed"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Step 3: Idempotently restore PriorConversation.
	if err := restoreConversationSnapshot(req.Root, lease, op.Handle, op.SeatNonce, op.PriorConversation); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_settling_conv_restored"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Step 4: Idempotently unlink staged SeatNonce ticket OR retire untouched PriorTicket.
	curTicket, hasTicket, tErr := loadOptionalExecutionTicket(req.Root, op.Handle)
	if tErr != nil {
		r.refuse("ticket_unverified", tErr.Error())
		return r
	}
	if hasTicket {
		if stagedSeatTicketPending(curTicket, op.SeatNonce) || op.abandonConsented() && FailedSeatTicketAbandonable(curTicket, op.SeatNonce) {
			if err := unlinkAbandonableSeatTicket(req.Root, lease, op.Handle, op.SeatNonce, op.abandonConsented()); err != nil {
				r.refuse("seat_rollback_conflict", err.Error())
				return r
			}
		} else if op.PriorTicket != nil && reflect.DeepEqual(curTicket, *op.PriorTicket) {
			if _, err := RetireRemovedSeatTicket(req.Root, lease, op.Handle, op.PriorTicket); err != nil {
				r.refuse("seat_rollback_conflict", err.Error())
				return r
			}
		} else {
			r.refuse("seat_rollback_conflict", fmt.Sprintf("execution ticket for %s is neither staged pending nor exact prior snapshot", op.Handle))
			return r
		}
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
		r.Binding = "absent"
		r.Generation = ""
	} else {
		if !hasBinding {
			r.refuse("binding_changed", "binding disappeared before sibling settlement")
			return r
		}
		if !reflect.DeepEqual(curBinding, *settlement.SettledBinding) {
			if !reflect.DeepEqual(curBinding, op.Baseline) {
				r.refuse("binding_changed", "binding changed before sibling settlement")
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
	if err := callCrashHook(req.CrashHook, "seat_settling_binding_done"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Step 6: Clear journal and report disposition outcome.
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
		return r
	}
	r.refuse("seat_replace_settled_absent",
		fmt.Sprintf("absent cmux seat %s was settled cleanly and binding was updated; run amq launch to recreate or remove it from .amq/launch.json", op.Handle))
	return r
}

// removeCmuxSeat executes declaration-first `amq launch seat remove` on cmux.
func removeCmuxSeat(req SeatRemoveRequest, binding BindingRecord, r SeatReplaceResult) SeatReplaceResult {
	cmuxBackend, err := resolveCmuxSeatBackend(req.Backends)
	if err != nil {
		r.refuse("backend_unverified", err.Error())
		return r
	}

	targetRes, count := findBoundResource(binding, req.Handle)
	if count != 1 {
		r.refuse("seat_not_bound", fmt.Sprintf("handle %s is not uniquely bound in session %s", req.Handle, req.Session))
		return r
	}
	r.Target.PreviousResource = targetRes.OpaqueID
	siblings := siblingHandlesSorted(binding, req.Handle)
	r.SiblingsUntouched = siblings
	if len(siblings) == 0 {
		r.refuse("last_bound_seat", fmt.Sprintf("%s is the last remaining bound seat in session %s; run amq launch close --session %s [--stop]", req.Handle, req.Session, req.Session))
		return r
	}

	// Declaration-first guard: fail closed while --handle is still declared.
	if reason, dErr := verifyHandleUndeclared(req.LoadConfig, req.Handle); dErr != nil {
		r.refuse(reason, dErr.Error())
		return r
	}

	// Load and validate prior execution ticket (when present).
	priorTicket, hasPriorTicket, tErr := loadOptionalExecutionTicket(req.Root, req.Handle)
	if tErr != nil {
		r.refuse("ticket_unverified", tErr.Error())
		return r
	}
	var priorTicketPtr *ExecutionTicket
	if hasPriorTicket {
		if err := validateSeatTicketForBinding(req.Root, binding, targetRes, priorTicket); err != nil {
			r.refuse("ticket_unverified", err.Error())
			return r
		}
		if priorTicket.Provider == CodexProvider && priorTicket.PreSpawnAcquire && priorTicket.State != ExecutionAcknowledged {
			r.refuse("ticket_acquisition_in_progress", fmt.Sprintf("codex pre-spawn acquisition for %s is not acknowledged; resolve it before removing", req.Handle))
			return r
		}
		if !verifyRemoveTicketHoldersStale(&priorTicket, req.Handle, req.Stop, &r) {
			return r
		}
		pt := priorTicket
		priorTicketPtr = &pt
	}

	oldSurfaceID, err := parseCmuxSurfaceResource(targetRes.OpaqueID)
	if err != nil {
		r.refuse("invalid_bound_resource", fmt.Sprintf("bound resource %q for %s is not a cmux surface", targetRes.OpaqueID, req.Handle))
		return r
	}
	pinned, ctxErr := pinCmuxSeatSession(cmuxBackend, binding, false)
	if ctxErr != nil {
		r.refuse("layout_unverified", ctxErr.Error())
		return r
	}
	defer pinned.cleanup()

	boundSurfaces, err := cmuxBoundSurfacesChecked(binding)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	siblingSurfaces, err := cmuxSiblingSurfaces(binding, req.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	hasWS, liveSurfaces, invErr := inspectCmuxWorkspaceInventory(req.Context, pinned.scoped, pinned.workspaceID)
	if invErr != nil {
		r.refuse("layout_unverified", invErr.Error())
		return r
	}
	if hasWS && slices.Contains(liveSurfaces, oldSurfaceID) {
		if sameStringSet(liveSurfaces, boundSurfaces) {
			refuseOpenCmuxSurface(req.Handle, oldSurfaceID, SeatOpRemove, priorTicketPtr, req.Stop, &r)
			return r
		}
		r.refuse("layout_unverified", fmt.Sprintf("bound cmux workspace %s surface inventory differs from binding", pinned.workspaceID))
		return r
	}
	presentGlobally, absErr := cmuxSurfacePresentGlobally(req.Context, pinned.scoped, oldSurfaceID)
	if absErr != nil {
		r.refuse("layout_unverified", absErr.Error())
		return r
	}
	if presentGlobally {
		r.refuse("seat_leaf_moved", fmt.Sprintf("cmux surface %s for %s is still live outside its bound workspace %s", oldSurfaceID, req.Handle, pinned.workspaceID))
		return r
	}
	if !hasWS || !sameStringSet(liveSurfaces, siblingSurfaces) {
		r.refuse("layout_unverified", fmt.Sprintf("bound cmux workspace %s surface inventory differs from binding", pinned.workspaceID))
		return r
	}

	r.Target.StopSeam = "none"
	r.Target.StopState = "already_exited"
	r.Target.WakeState = "none"
	stopPlan, stopTargets, ok := preflightRemoveVacancyOrStop(req, binding, targetRes.OpaqueID, priorTicketPtr, &r)
	if !ok {
		return r
	}
	if req.Stop && len(stopTargets) > 0 && stopTargets[0].StopState != "" {
		r.Target.StopState = stopTargets[0].StopState
	}

	if req.DryRun {
		state, lErr := inspectLeaseLocked(req.Root)
		if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
			r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
			return r
		}
		r.Target.Ticket = "absent"
		if hasPriorTicket {
			r.Target.Ticket = "would_remove"
		}
		r.Outcome = "would_remove"
		r.Reason = "would_remove"
		r.ExitCode = 0
		r.ActionRequired = false
		r.Remedy = nil
		return r
	}

	targetRev, err := generateNonce()
	if err != nil {
		r.refuse("internal_error", err.Error())
		return r
	}

	lease, err := AcquireLease(req.Root, targetRev, req.Admission)
	if err != nil {
		r.refuse(seatLeaseErrorReason(err), seatLeaseErrorRemedy(err))
		return r
	}
	defer func() {
		if relErr := lease.Release(); relErr != nil && r.ExitCode == 0 {
			r.refuse("lease_release_failed", relErr.Error())
		}
	}()
	if err := lease.LockHandles(boundHandlesSorted(binding)...); err != nil {
		r.refuse("handle_lock_unavailable", err.Error())
		return r
	}

	// Revalidate under held lease before any mutation.
	if _, jPresent, jErr := loadOptionalJournal(req.Root); jErr != nil || jPresent {
		r.refuse("launch_journal_unresolved", "a competing launch journal appeared before seat removal")
		return r
	}
	liveBinding, bErr := LoadBinding(req.Root)
	if bErr != nil || !reflect.DeepEqual(liveBinding, binding) {
		r.refuse("binding_changed", "launch binding changed before seat removal")
		return r
	}
	if req.Generation != "" && req.Generation != liveBinding.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before removing the seat")
		return r
	}
	if pendingHandle, err := unresolvedFreshSeatReplace(req.Root, binding, ""); err != nil || pendingHandle != "" {
		r.refuse("seat_replace_unresolved", "a competing seat replacement appeared before seat removal")
		return r
	}
	if reason, dErr := verifyHandleUndeclared(req.LoadConfig, req.Handle); dErr != nil {
		r.refuse(reason, dErr.Error())
		return r
	}
	if err := verifyTicketMatchesPreflight(req.Root, req.Handle, priorTicketPtr); err != nil {
		r.refuse("ticket_changed", err.Error())
		return r
	}
	pinnedWrite, pinErr := pinCmuxSeatSession(cmuxBackend, binding, true)
	if pinErr != nil {
		r.refuse("layout_changed", pinErr.Error())
		return r
	}
	defer pinnedWrite.cleanup()

	hasWS, liveSurfaces, invErr = inspectCmuxWorkspaceInventory(req.Context, pinnedWrite.scoped, pinnedWrite.workspaceID)
	if invErr != nil {
		r.refuse("layout_changed", invErr.Error())
		return r
	}
	presentGlobally, absErr = cmuxSurfacePresentGlobally(req.Context, pinnedWrite.scoped, oldSurfaceID)
	if absErr != nil || presentGlobally || !hasWS || !sameStringSet(liveSurfaces, siblingSurfaces) {
		r.refuse("layout_changed", fmt.Sprintf("bound cmux workspace %s changed before seat removal", pinnedWrite.workspaceID))
		return r
	}

	if req.Stop && stopPlan != nil {
		stopWait := req.Wait
		if stopWait == 0 {
			stopWait = DefaultCloseStopWait
		}
		stopCtx, cancel := context.WithTimeout(req.Context, stopWait)
		defer cancel()
		checkState := func() error {
			cur, cErr := LoadBinding(req.Root)
			if cErr != nil || !reflect.DeepEqual(cur, binding) {
				return errors.New("launch binding changed during wake retirement")
			}
			if _, jp, je := loadOptionalJournal(req.Root); je != nil || jp {
				return errors.New("launch journal appeared during wake retirement")
			}
			return nil
		}
		_, wakeReason, wakeErr := stopPlan.Apply(stopCtx, stopTargets, checkState)
		if len(stopTargets) > 0 {
			r.Target.WakeState = stopTargets[0].WakeState
		}
		if wakeErr != nil {
			if wakeReason == "" {
				wakeReason = "wake_retire_failed"
			}
			r.refuse(wakeReason, wakeErr.Error())
			return r
		}
		if err := pinnedWrite.verifyGeneration(); err != nil {
			r.refuse("layout_changed", err.Error())
			return r
		}
		hasWS, liveSurfaces, invErr = inspectCmuxWorkspaceInventory(req.Context, pinnedWrite.scoped, pinnedWrite.workspaceID)
		if invErr != nil {
			r.refuse("layout_changed", invErr.Error())
			return r
		}
		presentGlobally, absErr = cmuxSurfacePresentGlobally(req.Context, pinnedWrite.scoped, oldSurfaceID)
		if absErr != nil || presentGlobally || !hasWS || !sameStringSet(liveSurfaces, siblingSurfaces) {
			r.refuse("layout_changed", fmt.Sprintf("bound cmux workspace %s changed during wake retirement", pinnedWrite.workspaceID))
			return r
		}
	} else {
		if _, _, ok := preflightRemoveVacancyOrStop(req, binding, targetRes.OpaqueID, priorTicketPtr, &r); !ok {
			return r
		}
	}

	cand := buildSeatRemoveCandidateBinding(binding, req.Handle, targetRev)
	journal, err := newSeatRemoveJournal(req, binding, priorTicketPtr, targetRev, targetRes.OpaqueID)
	if err != nil {
		r.refuse("journal_build_failed", err.Error())
		return r
	}
	journal.Phase = JournalCreated
	journal.SeatOp.Phase = SeatOpPhaseMutated
	journal.SeatOp.CandidateBinding = &cand
	if err := WriteJournal(req.Root, lease, journal); err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_remove_mutated"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Revalidate declaration-first, cmux inventory, and target vacancy right before
	// publishing so any newly arrived wake, redeclaration, or workspace drift
	// preserves the mutated journal.
	if reason, dErr := verifyHandleUndeclared(req.LoadConfig, req.Handle); dErr != nil {
		r.refuse(reason, dErr.Error())
		return r
	}
	if err := pinnedWrite.verifyGeneration(); err != nil {
		r.refuse("layout_changed", err.Error())
		return r
	}
	if oldPresent, absErr := cmuxSurfacePresentGlobally(req.Context, pinnedWrite.scoped, oldSurfaceID); absErr != nil || oldPresent {
		if absErr == nil && oldPresent {
			r.refuse("seat_leaf_moved", fmt.Sprintf("cmux surface %s still exists", oldSurfaceID))
			return r
		}
		r.refuse("layout_changed", fmt.Sprintf("cannot confirm absence of cmux surface %s: %v", oldSurfaceID, absErr))
		return r
	}
	if hasWSNow, liveNow, invErr := inspectCmuxWorkspaceInventory(req.Context, pinnedWrite.scoped, pinnedWrite.workspaceID); invErr != nil || !hasWSNow || !sameStringSet(liveNow, siblingSurfaces) {
		r.refuse("layout_changed", fmt.Sprintf("surviving siblings in cmux workspace %s changed before seat removal commit", pinnedWrite.workspaceID))
		return r
	}
	if !verifyRemoveTicketHoldersStale(priorTicketPtr, req.Handle, req.Stop, &r) {
		return r
	}
	if !verifyRemovePostCloseVacant(req, binding, targetRes.OpaqueID, priorTicketPtr, &r) {
		return r
	}

	return commitRemoveSeatUnderLease(req, lease, journal, cand, priorTicketPtr, r)
}

func recoverRemoveCmuxSeatOp(req SeatRemoveRequest, journal LaunchJournal, curBinding, cand BindingRecord, isPublished bool, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	cmuxBackend, err := resolveCmuxSeatBackend(req.Backends)
	if err != nil {
		r.refuse("backend_unverified", err.Error())
		return r
	}
	oldSurfaceID, err := parseCmuxSurfaceResource(op.OldResource)
	if err != nil {
		r.refuse("invalid_bound_resource", fmt.Sprintf("invalid old resource %q in cmux seat remove journal", op.OldResource))
		return r
	}
	pinned, ctxErr := pinCmuxSeatSession(cmuxBackend, op.Baseline, !req.DryRun)
	if ctxErr != nil {
		r.refuse("layout_unverified", ctxErr.Error())
		return r
	}
	defer pinned.cleanup()

	siblingSurfaces, err := cmuxSiblingSurfaces(op.Baseline, op.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	hasWS, liveSurfaces, invErr := inspectCmuxWorkspaceInventory(req.Context, pinned.scoped, pinned.workspaceID)
	if invErr != nil {
		r.refuse("layout_unverified", invErr.Error())
		return r
	}
	oldPresent, absErr := cmuxSurfacePresentGlobally(req.Context, pinned.scoped, oldSurfaceID)
	if absErr != nil {
		r.refuse("layout_unverified", absErr.Error())
		return r
	}

	// Row 1: Crash after WriteBinding published CandidateBinding and before ClearJournal.
	if isPublished {
		if oldPresent {
			r.refuse("seat_leaf_moved", fmt.Sprintf("removed cmux surface %s still exists", oldSurfaceID))
			return r
		}
		if !hasWS || !sameStringSet(liveSurfaces, siblingSurfaces) {
			r.refuse("layout_unverified", fmt.Sprintf("surviving siblings in cmux workspace %s do not match published binding", pinned.workspaceID))
			return r
		}
		if err := verifyTicketMatchesOrAbsent(req.Root, op.Handle, op.PriorTicket); err != nil {
			r.refuse("ticket_changed", err.Error())
			return r
		}
		if req.DryRun {
			state, lErr := inspectLeaseLocked(req.Root)
			if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
				r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
				return r
			}
			r.Target.Ticket = "absent"
			if op.PriorTicket != nil {
				r.Target.Ticket = "removed"
			}
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_finish_published", "would_finish_published", 0, false
			return r
		}
		return finalizeRemoveCmuxSeatUnderLease(req, pinned, journal, *op.CandidateBinding, siblingSurfaces, oldSurfaceID, true, nil, nil, r)
	}

	// Row 3 (defensive): Crash after Phase: "intent".
	if op.Phase == SeatOpPhaseIntent {
		r.refuse("seat_remove_unfinished", fmt.Sprintf("unexpected cmux seat remove intent journal for %s; inspect cmux workspace %s and run amq cleanup --launch-journal --root %s --dry-run", op.Handle, pinned.workspaceID, shellQuote(req.Root.Base())))
		return r
	}

	// Row 7: Crash after Phase: "mutated" (OldResource globally absent, binding still Baseline).
	if oldPresent {
		r.refuse("seat_leaf_moved", fmt.Sprintf("cmux surface %s still exists", oldSurfaceID))
		return r
	}
	if !hasWS || !sameStringSet(liveSurfaces, siblingSurfaces) {
		r.refuse("layout_unverified", fmt.Sprintf("surviving siblings in cmux workspace %s do not match baseline", pinned.workspaceID))
		return r
	}
	if reason, dErr := verifyHandleUndeclared(req.LoadConfig, op.Handle); dErr != nil {
		r.refuse(reason, dErr.Error())
		return r
	}
	if err := verifyTicketMatchesOrAbsent(req.Root, op.Handle, op.PriorTicket); err != nil {
		r.refuse("ticket_changed", err.Error())
		return r
	}
	if !verifyRemoveTicketHoldersStale(op.PriorTicket, op.Handle, req.Stop, &r) {
		return r
	}
	r.Target.StopSeam = "none"
	r.Target.StopState = "already_exited"
	r.Target.WakeState = "none"
	stopPlan, stopTargets, ok := preflightRemoveVacancyOrStop(req, op.Baseline, op.OldResource, op.PriorTicket, &r)
	if !ok {
		return r
	}
	if req.Stop && len(stopTargets) > 0 && stopTargets[0].StopState != "" {
		r.Target.StopState = stopTargets[0].StopState
	}
	if req.DryRun {
		state, lErr := inspectLeaseLocked(req.Root)
		if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
			r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
			return r
		}
		r.Target.Ticket = "absent"
		if op.PriorTicket != nil {
			if _, hasT, _ := loadOptionalExecutionTicket(req.Root, op.Handle); hasT {
				r.Target.Ticket = "would_remove"
			} else {
				r.Target.Ticket = "removed"
			}
		}
		r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_finish_remove", "would_finish_remove", 0, false
		return r
	}
	return finalizeRemoveCmuxSeatUnderLease(req, pinned, journal, *op.CandidateBinding, siblingSurfaces, oldSurfaceID, false, stopPlan, stopTargets, r)
}

func finalizeRemoveCmuxSeatUnderLease(req SeatRemoveRequest, pinned *cmuxPinnedSession, journal LaunchJournal, cand BindingRecord, siblingSurfaces []string, oldSurfaceID string, expectPublished bool, stopPlan StopSeatPlan, stopTargets []LayoutCloseTarget, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	lease, err := AcquireLease(req.Root, op.TargetRevision, req.Admission)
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
	liveJournal, hasLiveJournal, jErr := loadOptionalJournal(req.Root)
	if jErr != nil || !hasLiveJournal || !reflect.DeepEqual(liveJournal, journal) {
		r.refuse("launch_journal_unresolved", "seat removal journal changed before lock acquisition")
		return r
	}
	curBinding, bErr := LoadBinding(req.Root)
	if bErr != nil {
		r.refuse("binding_unreadable", bErr.Error())
		return r
	}
	if expectPublished {
		if !reflect.DeepEqual(curBinding, cand) {
			r.refuse("binding_changed", "binding changed after seat removal publication")
			return r
		}
	} else if !reflect.DeepEqual(curBinding, op.Baseline) && !reflect.DeepEqual(curBinding, cand) {
		r.refuse("binding_changed", "binding changed before seat removal finalization")
		return r
	}
	if req.Generation != "" && req.Generation != curBinding.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before finalizing seat removal")
		return r
	}
	if err := pinned.verifyGeneration(); err != nil {
		r.refuse("layout_changed", err.Error())
		return r
	}
	if oldPresent, absErr := cmuxSurfacePresentGlobally(req.Context, pinned.scoped, oldSurfaceID); absErr != nil || oldPresent {
		if absErr == nil && oldPresent {
			r.refuse("seat_leaf_moved", fmt.Sprintf("cmux surface %s still exists", oldSurfaceID))
			return r
		}
		r.refuse("layout_changed", fmt.Sprintf("cannot confirm absence of cmux surface %s: %v", oldSurfaceID, absErr))
		return r
	}
	hasWS, liveSurfaces, invErr := inspectCmuxWorkspaceInventory(req.Context, pinned.scoped, pinned.workspaceID)
	if invErr != nil || !hasWS || !sameStringSet(liveSurfaces, siblingSurfaces) {
		r.refuse("layout_changed", fmt.Sprintf("surviving siblings in cmux workspace %s changed before finalization", pinned.workspaceID))
		return r
	}
	if !expectPublished {
		if reason, dErr := verifyHandleUndeclared(req.LoadConfig, op.Handle); dErr != nil {
			r.refuse(reason, dErr.Error())
			return r
		}
		if !verifyRemoveTicketHoldersStale(op.PriorTicket, op.Handle, req.Stop, &r) {
			return r
		}
		if req.Stop && stopPlan != nil {
			stopWait := req.Wait
			if stopWait == 0 {
				stopWait = DefaultCloseStopWait
			}
			stopCtx, cancel := context.WithTimeout(req.Context, stopWait)
			defer cancel()
			checkState := func() error {
				cur, cErr := LoadBinding(req.Root)
				if cErr != nil || !reflect.DeepEqual(cur, op.Baseline) {
					return errors.New("launch binding changed during wake retirement")
				}
				lj, hp, je := loadOptionalJournal(req.Root)
				if je != nil || !hp || !reflect.DeepEqual(lj, journal) {
					return errors.New("seat removal journal changed during wake retirement")
				}
				return nil
			}
			_, wakeReason, wakeErr := stopPlan.Apply(stopCtx, stopTargets, checkState)
			if len(stopTargets) > 0 {
				r.Target.WakeState = stopTargets[0].WakeState
			}
			if wakeErr != nil {
				if wakeReason == "" {
					wakeReason = "wake_retire_failed"
				}
				r.refuse(wakeReason, wakeErr.Error())
				return r
			}
		} else {
			if _, _, ok := preflightRemoveVacancyOrStop(req, op.Baseline, op.OldResource, op.PriorTicket, &r); !ok {
				return r
			}
		}
	}
	return commitRemoveSeatUnderLease(req, lease, journal, cand, op.PriorTicket, r)
}
