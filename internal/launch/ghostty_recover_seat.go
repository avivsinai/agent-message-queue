package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// The original binding remains authoritative until the candidate is published.
// The attempt nonce belongs to the seat's wrapper, not to the whole window.
type ghosttySeatIntent struct {
	Handle   string        `json:"handle"`
	Baseline BindingRecord `json:"baseline"`
}

func (intent ghosttySeatIntent) validate(j LaunchJournal) error {
	base := intent.Baseline
	if j.Phase != JournalIntent || j.JoinBinding != nil || j.Binding != nil || j.Backend != LauncherGhostty ||
		base.Backend != j.Backend || base.HostIdentity != j.HostIdentity || base.InstanceIdentity != j.InstanceIdentity ||
		base.Profile != j.Profile || base.LaunchNonce == j.LaunchNonce || !reflect.DeepEqual(base.CallerContext, j.CallerContext) ||
		!slices.ContainsFunc(j.Plan.Agents, func(a AgentPlan) bool { return a.Handle == intent.Handle }) {
		return errors.New("invalid Ghostty seat recovery intent")
	}
	if err := base.Validate(); err != nil {
		return err
	}
	_, layout, err := parseGhosttyWindowResource(base)
	if err != nil || layout != base.LaunchNonce || !j.Plan.RecoverExitedSeats {
		return errors.New("invalid Ghostty layout generation in seat intent")
	}
	index, old, err := ghosttySeatIndex(base, intent.Handle)
	if err != nil {
		return err
	}
	if j.CandidateBinding == nil {
		return nil
	}
	candidate := *j.CandidateBinding
	if reflect.DeepEqual(candidate, base) {
		return nil
	}
	if err := candidate.Validate(); err != nil {
		return err
	}
	_, newID, err := ghosttySeatIndex(candidate, intent.Handle)
	if err != nil {
		return errors.New("invalid replacement Ghostty terminal")
	}
	if candidate.BootID != base.BootID {
		current, err := currentHolder()
		if err != nil || CompareBootID(candidate.BootID, current.BootID) != BootIDMatch {
			return errors.New("invalid Ghostty recovery boot transition")
		}
	}
	expected := base
	expected.BootID = candidate.BootID
	if old == newID {
		if reflect.DeepEqual(expected, candidate) {
			return nil
		}
		return errors.New("invalid replacement Ghostty terminal")
	}
	if slices.Contains(ghosttyBoundTerminals(base), newID) {
		return errors.New("invalid replacement Ghostty terminal")
	}
	expected.Resources.Resources = slices.Clone(base.Resources.Resources)
	expected.Resources.Resources[index].OpaqueID = ghosttyTerminalPrefix + newID
	if !reflect.DeepEqual(expected, candidate) {
		return errors.New("ghostty seat candidate changes other binding resources")
	}
	return nil
}

func ghosttySeatIndex(b BindingRecord, handle string) (int, string, error) {
	idx := -1
	for i, r := range b.Resources.Resources {
		if r.Agent != handle {
			continue
		}
		if idx != -1 {
			return -1, "", fmt.Errorf("multiple Ghostty terminals for %s", handle)
		}
		idx = i
	}
	if idx < 0 {
		return -1, "", fmt.Errorf("no bound terminal for %s", handle)
	}
	id, err := parseGhosttyTerminalResource(b.Resources.Resources[idx].OpaqueID)
	return idx, id, err
}

func (j LaunchJournal) ghosttyRecoveryRemedy() string {
	window, _, _ := parseGhosttyWindowResource(j.GhosttySeat.Baseline)
	seat := j.GhosttySeat.Handle
	target := "the window for a partial split"
	if j.CandidateBinding != nil {
		_, id, _ := ghosttySeatIndex(*j.CandidateBinding, seat)
		target = "terminal " + id
	}
	return fmt.Sprintf("inspect %s for seat %s in Ghostty window %s. Let surviving turns finish before closing the window. "+
		"Inspect the saved intent with amq cleanup --launch-journal --root %s --dry-run. After resolving the partial launch, "+
		"repeat without --dry-run to abandon it and run amq launch --session %s from %s",
		target, seat, window, shellQuote(j.RootIdentity), shellQuote(j.Session), shellQuote(j.ProjectIdentity))
}

func settleGhosttyIntent(r ReconcileRequest, j LaunchJournal, result ReconcileResult) ReconcileResult {
	result.AggregateCode, result.Outcome, result.Reason, result.Remedy = 6, OutcomeActionRequired, "ghostty_seat_recovery_unfinished", j.ghosttyRecoveryRemedy()
	if err := j.ValidateRequest(r); err != nil {
		result.Evidence = err.Error()
		return result
	}
	if j.CandidateBinding == nil || reflect.DeepEqual(*j.CandidateBinding, j.GhosttySeat.Baseline) || r.HeldLease != nil {
		return result
	}
	if err := clearPublishedGhosttyIntent(r, j); err != nil {
		result.Evidence = err.Error()
		return result
	}
	result.Backend, result.AggregateCode, result.Outcome, result.Reason, result.Remedy = LauncherGhostty, 0, OutcomeRecovered, "", ""
	return result
}

func clearPublishedGhosttyIntent(r ReconcileRequest, j LaunchJournal) (returned error) {
	lease, err := acquireLeaseWithPreflight(r.Root, j.LaunchNonce, r.Preflight)
	if err != nil {
		return err
	}
	defer func() { returned = errors.Join(returned, lease.Release()) }()
	if err := lease.LockHandles(j.GhosttySeat.Handle); err != nil {
		return err
	}
	current, err := LoadJournal(r.Root)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(current, j) {
		return errors.New("saved Ghostty seat intent changed")
	}
	binding, err := LoadBinding(r.Root)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(binding, *j.CandidateBinding) {
		return errors.New("candidate Ghostty binding is unpublished")
	}
	backend, ok := r.Backends[LauncherGhostty].(*GhosttyBackend)
	if !ok {
		return errors.New("bound Ghostty backend is unavailable")
	}
	if _, err := backend.seatAuthority(r, binding); err != nil {
		return err
	}
	return ClearJournal(r.Root, lease, j)
}

func (b *GhosttyBackend) seatAuthority(r ReconcileRequest, binding BindingRecord) (DetectResult, error) {
	d := b.Detect()
	current := d.hostIdentity()
	bindingForeign := compareHostIdentity(binding.HostIdentity, current) != identityMatch
	requestForeign := r.HostIdentity != "" && compareHostIdentity(r.HostIdentity, current) != identityMatch
	if !d.Available || bindingForeign || d.InstanceIdentity != binding.InstanceIdentity ||
		d.Profile.Identity() != binding.Profile || requestForeign ||
		binding.Backend != LauncherGhostty || r.Launcher != "" && r.Launcher != LauncherAuto && r.Launcher != LauncherGhostty ||
		!reflect.DeepEqual(binding.CallerContext, r.CallerContext) {
		return d, errors.New("ghostty binding identity changed")
	}
	return d, nil
}

// Read and validate every terminal, including duplicates. A partial window
// must have at least one surviving bound terminal to supply a split parent.
func (b *GhosttyBackend) seatInventory(ctx context.Context, binding BindingRecord) (string, []string, error) {
	window, nonce, err := parseGhosttyWindowResource(binding)
	if err != nil || nonce != binding.LaunchNonce {
		return "", nil, errors.New("ghostty window generation differs from binding")
	}
	windows, err := b.listWindowIDs(ctx)
	if err != nil || !slices.Contains(windows, window) {
		return "", nil, errors.New("bound Ghostty window is unavailable")
	}
	ids, err := b.windowTerminals(ctx, window)
	if err != nil {
		return "", nil, err
	}
	if !sameStringSet(ids, ghosttyBoundTerminals(binding)) && len(ghosttyMissingSeats(binding, ids)) == 0 {
		return "", nil, errors.New("invalid or unbound Ghostty terminal inventory")
	}
	seen := make(map[string]bool)
	for _, id := range ids {
		if seen[id] {
			return "", nil, errors.New("duplicate Ghostty terminal")
		}
		seen[id] = true
	}
	if len(ids) == 0 {
		return "", nil, errors.New("no bound split parent")
	}
	return window, ids, nil
}

var errGhosttyHolderUnavailable = errors.New("missing Ghostty seat process identity")

// Inspect supplied the missing handles from this binding's validated inventory.
func ghosttyRosterMatches(declared []ProjectAgentConfig, binding BindingRecord, missing []GhosttySeatEvidence) bool {
	var bound, configured []string
	for _, resource := range binding.Resources.Resources {
		if resource.Agent != "" {
			bound = append(bound, resource.Agent)
		}
	}
	for _, seat := range declared {
		configured = append(configured, seat.Handle)
	}
	for _, seat := range missing {
		if !slices.Contains(configured, seat.Handle) {
			return false
		}
	}
	return sameStringSet(bound, configured)
}

func recordGhosttySeatRefusal(result *ReconcileResult, err error) {
	result.AggregateCode = 6
	refusal, _ := errors.AsType[*seatRecoveryError](err)
	markSeatRefusalRows(result, refusal)
	if refusal != nil && refusal.detail != nil {
		err = refusal.detail
	}
	if !errors.Is(err, errGhosttyHolderUnavailable) || result.Evidence == "" {
		result.Evidence = err.Error()
	}
	if busy, ok := errors.AsType[*ghosttyPaneBusyError](err); ok {
		result.Remedy = busy.remedy()
	}
}

func (b *GhosttyBackend) recoverSeats(r ReconcileRequest, outer *Lease, generation string, missing []GhosttySeatEvidence, result *ReconcileResult) error {
	if err := outer.Release(); err != nil {
		return err
	}
	base, err := LoadBinding(r.Root)
	if err != nil {
		return err
	}
	missing = ghosttyPresentSeatCandidates(r, base, missing)
	for _, declared := range r.Config.Agents {
		if !slices.ContainsFunc(missing, func(seat GhosttySeatEvidence) bool { return seat.Handle == declared.Handle }) {
			continue
		}
		if err := b.recoverOneSeat(r, declared.Handle, generation, result); err != nil {
			return seatRefusal(declared.Handle, result.Reason, err)
		}
	}
	return nil
}

func ghosttyRecoveredBoot(r ReconcileRequest, base BindingRecord, handle string) string {
	if r.RecoveryGeneration == "" {
		return ""
	}
	for _, resource := range base.Resources.Resources {
		if resource.Agent == "" || resource.Agent == handle {
			continue
		}
		ticket, err := LoadExecutionTicket(r.Root, resource.Agent)
		if err != nil || ticket.GhosttySeat == nil || ticket.GhosttySeat.Holder == nil {
			return ""
		}
		holder := *ticket.GhosttySeat.Holder
		state, _ := InspectHolder(holder)
		if state == LeaseUnverified {
			return ""
		}
		if state == LeaseStale && CompareBootID(holder.BootID, base.BootID) == BootIDMatch {
			return ""
		}
	}
	current, err := currentHolder()
	if err != nil {
		return ""
	}
	return current.BootID
}

func (b *GhosttyBackend) recoverOneSeat(r ReconcileRequest, handle, generation string, result *ReconcileResult) (returned error) {
	result.Remedy = fmt.Sprintf("inspect the launch state for seat %s in session %s and retry amq launch", handle, r.Session)
	ctx, stop := context.WithTimeout(r.Context, backendCreateTimeout)
	defer stop()
	r.Context = ctx
	nonce, err := generateNonce()
	if err != nil {
		return err
	}
	lease, err := acquireLeaseWithPreflight(r.Root, nonce, r.Preflight)
	if err != nil {
		return err
	}
	defer func() { returned = errors.Join(returned, lease.Release()) }()
	if err = lease.LockHandles(handle); err != nil {
		return err
	}
	currentIntent, exists, err := loadOptionalJournal(r.Root)
	if err != nil {
		return err
	}
	if exists {
		result.Remedy = fmt.Sprintf("inspect the %s launch journal for generation %s with amq cleanup --launch-journal --root %s --dry-run",
			currentIntent.Backend, currentIntent.LaunchNonce, shellQuote(r.Root.Base()))
		if currentIntent.GhosttySeat != nil {
			result.Remedy = currentIntent.ghosttyRecoveryRemedy()
		}
		return errors.New("another launch intent requires inspection")
	}
	base, err := LoadBinding(r.Root)
	if err != nil {
		return err
	}
	if base.LaunchNonce != generation {
		if r.RecoveryGeneration != "" {
			result.Reason = "binding_changed"
		}
		return errors.New("ghostty window generation changed")
	}
	detect, err := b.seatAuthority(r, base)
	if err != nil {
		return err
	}
	// Heal a legacy host-name binding to the machine identity under the lease
	// before the baseline is frozen, then use the persisted record throughout.
	if migrated, err := migrateLegacyBindingToMachine(r.Root, lease, base, detect); err != nil {
		return err
	} else {
		base = migrated
	}
	if r.RecoveryGeneration != "" {
		state := InspectReboot(r.Root, r.HostIdentity, r.Backends)
		if state.Status != "eligible" || state.Generation != r.RecoveryGeneration ||
			state.Reason != RebootReasonPresentLayoutSeatRecovery || !previousBootRecoverySeatEligible(r.Root, base, handle) {
			result.Reason, result.Remedy = state.Reason, state.Remedy
			if result.Reason == "" {
				result.Reason = "recovery_no_longer_eligible"
			}
			return fmt.Errorf("previous-boot recovery eligibility changed for seat %s", handle)
		}
	}
	window, live, err := b.seatInventory(r.Context, base)
	if err != nil {
		return err
	}
	result.Remedy = ghosttyMissingSeatRemedy(ghosttyMissingSeats(base, live), r.ProjectRoot, r.Session)
	idx, old, err := ghosttySeatIndex(base, handle)
	if err != nil {
		return err
	}
	target, j, err := ghosttyRecoveryPlan(r, base, detect, handle, nonce, result)
	if err != nil {
		return err
	}
	t, err := LoadExecutionTicket(r.Root, handle)
	if errors.Is(err, os.ErrNotExist) {
		return errGhosttyHolderUnavailable
	}
	if err != nil {
		return err
	}
	_, projectID, err := canonicalDirectory(r.ProjectRoot)
	if err != nil {
		return err
	}
	_, sessionID, err := canonicalDirectory(r.Root.Base())
	if err != nil {
		return err
	}
	if t.GhosttySeat == nil {
		return errGhosttyHolderUnavailable
	}
	inPane := slices.Contains(live, old)
	unsupported := !ResumeProven(t.Provider)
	if !inPane && unsupported {
		return fmt.Errorf("runtime conversation evidence unavailable for %s", t.Provider)
	}
	if t.GhosttySeat.Holder == nil {
		return errGhosttyHolderUnavailable
	}
	if t.Handle != handle || t.Backend != LauncherGhostty || t.Profile != base.Profile ||
		t.ProjectIdentity != projectID || t.SessionIdentity != sessionID ||
		t.GhosttySeat.Layout != base.LaunchNonce || t.GhosttySeat.Terminal == "" && t.LaunchNonce != base.LaunchNonce || t.GhosttySeat.Terminal != "" && t.GhosttySeat.Terminal != old ||
		target.record.Identity.Provider != t.Provider {
		return fmt.Errorf("seat %s lacks a matching Ghostty execution ticket", handle)
	}
	state, detail := InspectHolder(*t.GhosttySeat.Holder)
	presentSeat := inPane && state == LeaseStale
	if presentSeat && unsupported {
		result.Reason = "ghostty_seat_recovery_unsupported"
		result.Remedy = ghosttyRecreateWindowRemedy(r.ProjectRoot, r.Session)
		return fmt.Errorf("seat %s in Ghostty window %s, terminal %s: process %d exited. Automatic recovery is unavailable for %s", handle, window, old, t.GhosttySeat.Holder.PID, t.Provider)
	}
	if t.State != ExecutionAcknowledged || target.record.State != CaptureReady || !ticketNamesConversation(t, target.record) || target.plan.ConversationID != target.record.Identity.ID {
		return fmt.Errorf("seat %s lacks exact managed conversation and process evidence", handle)
	}
	if presentSeat {
		if err := r.ghosttyPaneIdle(target.plan.Handle, old); err != nil {
			return err
		}
	}
	if inPane && !presentSeat {
		if state != LeaseValid {
			return fmt.Errorf("seat %s retains terminal %s without its confirmed process: %s", handle, old, detail)
		}
		return nil
	}
	if state != LeaseStale {
		if state == LeaseValid {
			if inPane {
				return nil
			}
			result.Remedy = fmt.Sprintf("Seat %s is waiting for process %d to exit. After it exits, rerun amq launch to retry recovery.", handle, t.GhosttySeat.Holder.PID)
		}
		return fmt.Errorf("seat %s is missing but process %d is not proven gone: %s", handle, t.GhosttySeat.Holder.PID, detail)
	}
	if r.CheckSeatRuntime == nil {
		return errors.New("provider runtime evidence unavailable")
	}
	if _, err := r.CheckSeatRuntime(t, SeatExited); err != nil {
		return err
	}
	replacement, err := plannedExecutionTicket(r, target, r.AMQPath, LauncherGhostty, base.Profile)
	if err != nil {
		return err
	}
	if _, err = b.seatAuthority(r, base); err != nil {
		return err
	}
	_, before, err := b.seatInventory(r.Context, base)
	if err != nil {
		return err
	}
	if !sameStringSet(live, before) || !inPane && slices.Contains(before, old) || inPane && !slices.Contains(before, old) {
		return errors.New("bound window changed before Ghostty recovery")
	}
	if inPane {
		if err := r.ghosttyPaneIdle(target.plan.Handle, old); err != nil {
			return err
		}
	}
	if state, _ := InspectHolder(*t.GhosttySeat.Holder); state != LeaseStale {
		return errors.New("exited process identity changed before Ghostty recovery")
	}
	if _, err = r.CheckSeatRuntime(t, SeatExited); err != nil {
		return err
	}
	if err = r.Context.Err(); err != nil {
		return err
	}
	transitionBoot := ghosttyRecoveredBoot(r, base, handle)
	if err = WriteJournal(r.Root, lease, j); err != nil {
		return err
	}
	defer func() {
		if returned != nil {
			result.Remedy = j.ghosttyRecoveryRemedy()
		}
	}()
	var newID string
	candidate := base
	candidate.Resources.Resources = slices.Clone(base.Resources.Resources)
	if inPane {
		newID = old
	} else {
		parent, direction, targetErr := b.ghosttySeatSplitTarget(j.Plan, base, target.plan.Handle, before)
		if targetErr != nil {
			return targetErr
		}
		raw, splitErr := b.run(r.Context, "split", parent, target.plan.Cwd, direction)
		if splitErr != nil {
			return splitErr
		}
		var parseErr error
		newID, parseErr = parseGhosttyTerminalID(raw)
		if parseErr != nil || slices.Contains(ghosttyBoundTerminals(base), newID) {
			return errors.New("ghostty did not return a distinct replacement terminal")
		}
		candidate.Resources.Resources[idx].OpaqueID = ghosttyTerminalPrefix + newID
	}
	if transitionBoot != "" {
		candidate.BootID = transitionBoot
	}
	j.CandidateBinding = &candidate
	expected := slices.Clone(before)
	if !inPane {
		expected = append(before, newID)
	}
	verifyWindow := func() error {
		if _, err := b.seatAuthority(r, base); err != nil {
			return err
		}
		observed, ids, err := b.seatInventory(r.Context, candidate)
		if err != nil {
			return err
		}
		if observed != window || !sameStringSet(ids, expected) {
			return errors.New("ghostty window inventory changed during seat replacement")
		}
		return nil
	}
	if err = WriteJournal(r.Root, lease, j); err != nil {
		return err
	}
	if err = verifyWindow(); err != nil {
		return err
	}
	if !inPane {
		if err = b.waitHealthy(r.Context, []string{newID}); err != nil {
			return err
		}
	}
	replacement.GhosttySeat = &ghosttyExecution{Layout: base.LaunchNonce, Terminal: newID}
	if err = WriteExecutionTicket(r.Root, lease, replacement); err != nil {
		return err
	}
	replacement, err = LoadExecutionTicket(r.Root, handle)
	if err != nil {
		return err
	}
	if err = verifyWindow(); err != nil {
		return err
	}
	line := agentCommand(CreateRequest{Root: r.Root, AMQPath: r.AMQPath, ProjectRoot: r.ProjectRoot, Session: r.Session}, target.plan)
	if inPane {
		if _, err = b.run(r.Context, "send-control-c", old); err != nil {
			return err
		}
	}
	if _, err = b.run(r.Context, "input-text", newID, line); err != nil {
		return err
	}
	if _, err = b.run(r.Context, "send-key-enter", newID); err != nil {
		return err
	}
	if !inPane {
		b.nameReplacementTerminal(r.Session, target, newID)
	}
	if err = lease.Release(); err != nil {
		return err
	}
	prove := func(ctx context.Context) (string, error) {
		return b.proveReplacement(ctx, r, replacement)
	}
	timeout, poll := b.healthBudget()
	ctx, cancel := context.WithTimeout(r.Context, timeout)
	defer cancel()
	var observed string
	for {
		observed, err = prove(ctx)
		if err == nil {
			break
		}
		if b.doSleep(ctx, poll) != nil || ctx.Err() != nil {
			return err
		}
	}
	publish, err := acquireExecutionLease(r.Root, nonce)
	if err != nil {
		return err
	}
	defer func() { returned = errors.Join(returned, publish.Release()) }()
	if err = publish.LockHandles(handle); err != nil {
		return err
	}
	current, err := LoadJournal(r.Root)
	if err != nil || !reflect.DeepEqual(current, j) {
		return errors.New("ghostty seat intent changed before publication")
	}
	binding, err := LoadBinding(r.Root)
	if err != nil || !reflect.DeepEqual(binding, base) {
		return errors.New("ghostty binding changed before publication")
	}
	record, err := LoadConversation(r.Root, handle)
	if err != nil || !reflect.DeepEqual(record, target.record) {
		return errors.New("saved conversation changed before publication")
	}
	confirmed, err := prove(r.Context)
	if err != nil {
		return err
	}
	if observed != confirmed {
		return errors.New("replacement wake changed before publication")
	}
	if err = verifyWindow(); err != nil {
		return err
	}
	if !inPane || candidate.BootID != base.BootID {
		if err = WriteBinding(r.Root, publish, candidate); err != nil {
			return err
		}
	}
	for i := range result.Agents {
		if result.Agents[i].Handle == handle {
			result.Agents[i].Reason = "recovered"
			result.Agents[i].RecoveredPane = newID
			result.Agents[i].ResumedID = target.record.Identity.ID
		}
	}
	return ClearJournal(r.Root, publish, j)
}

func ghosttyRecoveryPlan(r ReconcileRequest, base BindingRecord, detect DetectResult, handle, nonce string, result *ReconcileResult) (plannedAgent, LaunchJournal, error) {
	var target plannedAgent
	staged := ReconcileResult{}
	agents, err := buildReconcilePlan(r, nonce, &staged)
	if err != nil {
		return target, LaunchJournal{}, err
	}
	plan := Plan{Version: PlanVersion, RecoverExitedSeats: true}
	if len(agents) != len(r.Config.Agents) || len(agents) != len(ghosttyBoundTerminals(base)) {
		// 5485: live6 rebuilt over a declared pending Codex conversation.
		// The row and reason stay as before; only the remedy must be useful.
		if handles := staleConversationHandles(staged.Agents); len(handles) > 0 {
			launcher := r.Launcher
			if launcher == "" || launcher == LauncherAuto {
				launcher = base.Backend
			}
			result.Remedy = noSavedConversationRemedy(handles, r.ProjectRoot, r.Session, launcher)
		}
		return target, LaunchJournal{}, errors.New("ghostty recovery requires the complete declared fleet")
	}
	for i, a := range agents {
		if _, _, err := ghosttySeatIndex(base, a.plan.Handle); err != nil {
			return target, LaunchJournal{}, err
		}
		if a.write || i >= len(result.Plan.Agents) || a.plan.ConversationID != result.Plan.Agents[i].ConversationID {
			return target, LaunchJournal{}, errors.New("ghostty recovery requires saved conversations")
		}
		plan.Agents = append(plan.Agents, a.plan)
		if a.plan.Handle == handle {
			target = a
		}
	}
	authorized, err := plan.SemanticDigest()
	if err != nil {
		return target, LaunchJournal{}, err
	}
	prior, err := result.Plan.SemanticDigest()
	if err != nil || authorized != prior {
		return target, LaunchJournal{}, errors.New("ghostty resume plan changed")
	}
	trust, err := r.planTrust(plan)
	if err != nil || trust.current != result.SemanticDigest {
		return target, LaunchJournal{}, errors.New("ghostty launch authority changed")
	}
	if _, trusted, err := r.TrustStore.loadForDigests(trust.current, trust.exact); err != nil || !trusted {
		return target, LaunchJournal{}, errors.New("ghostty launch plan is no longer trusted")
	}
	j, err := NewLaunchJournal(r, LauncherGhostty, detect, plan, authorized, nonce, plannedAgentResults(staged.Agents, agents), plannedConversations(agents), time.Now())
	if err != nil {
		return target, j, err
	}
	j.GhosttySeat = &ghosttySeatIntent{Handle: handle, Baseline: base}
	return target, j, nil
}

// The wrapper consumes a replacement ticket only while its exact split is pending.
func verifyGhosttyDispatch(root *fsq.DeliveryRoot, ticket ExecutionTicket) error {
	j, err := LoadJournal(root)
	if err != nil {
		return err
	}
	if j.Backend == LauncherGhostty && j.JoinBinding == nil && j.seatIntent() == nil && len(j.Plan.Agents) == 1 {
		if ticket.State != ExecutionPending || j.CandidateBinding == nil ||
			len(j.Agents) != 1 || len(j.Conversations) != 1 || j.Plan.Agents[0].Handle != ticket.Handle || j.LaunchNonce != ticket.LaunchNonce {
			return errors.New("ghostty ticket differs from pending coder add")
		}
		base, err := LoadBinding(root)
		if err != nil {
			return errors.New("original Ghostty binding changed before coder add dispatch")
		}
		candidate := *j.CandidateBinding
		if candidate.LaunchNonce != base.LaunchNonce || len(candidate.Resources.Resources) != len(base.Resources.Resources)+1 ||
			!reflect.DeepEqual(candidate.Resources.Resources[:len(base.Resources.Resources)], base.Resources.Resources) {
			return errors.New("ghostty coder add candidate changes sibling resources")
		}
		added := candidate.Resources.Resources[len(base.Resources.Resources)]
		if added.Agent != ticket.Handle || added.OpaqueID == "" {
			return errors.New("ghostty coder add candidate has the wrong terminal")
		}
		if candidate.Revision == "" || candidate.Revision == base.EffectiveGeneration() {
			return errors.New("ghostty coder add candidate has no new revision")
		}
		expected := base
		expected.Revision = candidate.Revision
		expected.BootID = j.BootID
		expected.CallerContext = cloneCallerContext(j.CallerContext)
		expected.Resources.Resources = append(slices.Clone(base.Resources.Resources), added)
		if !reflect.DeepEqual(candidate, expected) {
			return errors.New("ghostty coder add candidate differs from its journal")
		}
		return nil
	}
	g := ticket.GhosttySeat
	if ticket.State != ExecutionPending {
		return errors.New("ghostty ticket differs from pending seat recovery")
	}
	if j.SeatOp != nil {
		op := j.SeatOp
		if op.Operation != SeatOpReplace || op.Phase != SeatOpPhaseMutated || !op.Dispatched ||
			op.Handle != ticket.Handle || op.SeatNonce != ticket.LaunchNonce || j.LaunchNonce != ticket.LaunchNonce ||
			op.CandidateBinding == nil || op.Baseline.LaunchNonce != g.Layout {
			return errors.New("ghostty ticket differs from pending seat replacement")
		}
		_, terminal, err := ghosttySeatIndex(*op.CandidateBinding, ticket.Handle)
		if err != nil || terminal != g.Terminal {
			return errors.New("ghostty terminal differs from pending seat replacement")
		}
		base, err := LoadBinding(root)
		if err != nil || !reflect.DeepEqual(base, op.Baseline) {
			return errors.New("original Ghostty binding changed before dispatch")
		}
		return nil
	}
	if j.GhosttySeat == nil || j.CandidateBinding == nil || j.LaunchNonce != ticket.LaunchNonce ||
		j.GhosttySeat.Handle != ticket.Handle || j.GhosttySeat.Baseline.LaunchNonce != g.Layout {
		return errors.New("ghostty ticket differs from pending seat recovery")
	}
	_, terminal, err := ghosttySeatIndex(*j.CandidateBinding, ticket.Handle)
	if err != nil || terminal != g.Terminal {
		return errors.New("ghostty terminal differs from pending seat recovery")
	}
	base, err := LoadBinding(root)
	if err != nil || !reflect.DeepEqual(base, j.GhosttySeat.Baseline) {
		return errors.New("original Ghostty binding changed before dispatch")
	}
	return nil
}

func (b *GhosttyBackend) proveReplacement(ctx context.Context, r ReconcileRequest, sent ExecutionTicket) (string, error) {
	terminalTTY, err := b.run(ctx, "terminal-tty", sent.GhosttySeat.Terminal)
	if err != nil {
		return "", err
	}
	t, err := LoadExecutionTicket(r.Root, sent.Handle)
	if err != nil {
		return "", err
	}
	if t.State != ExecutionAcknowledged || t.GhosttySeat == nil || t.GhosttySeat.Holder == nil {
		return "", errors.New("replacement provider is not acknowledged")
	}
	// The wrapper advances the state, adds its holder, and timestamps Pi dispatch.
	// Everything else must still describe the command that went to this terminal.
	sent.GhosttySeat = &ghosttyExecution{Layout: sent.GhosttySeat.Layout, Terminal: sent.GhosttySeat.Terminal, Holder: t.GhosttySeat.Holder}
	sent.State, sent.Reason = t.State, t.Reason
	if t.PiAlias() != "" {
		sent.ProviderProcess, sent.PiDispatchedAt = t.ProviderProcess, t.PiDispatchedAt
	}
	if !reflect.DeepEqual(sent, t) {
		return "", errors.New("replacement execution ticket changed")
	}
	holder := *t.GhosttySeat.Holder
	// The split shell and its provider child share the terminal device even
	// when the shell is the process Ghostty identifies for the terminal.
	if state, detail := InspectHolder(holder); state != LeaseValid {
		return "", fmt.Errorf("replacement holder cannot be verified: %s", detail)
	}
	tty, err := b.run(ctx, "process-tty", strconv.Itoa(holder.PID))
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(tty, "tty") || strings.Contains(tty, "/") || terminalTTY != "/dev/"+tty {
		return "", errors.New("replacement holder has a different controlling terminal")
	}
	image, err := ProcessExecutable(holder.PID)
	if err != nil {
		return "", err
	}
	path, identity, err := canonicalFile(image)
	if err != nil || path == t.AMQExecutable || identity == t.AMQExecutableIdentity {
		return "", errors.New("replacement has not left the launch wrapper")
	}
	wake, err := r.CheckSeatRuntime(t, SeatReplacement)
	if err != nil {
		return "", err
	}
	if wake == "" {
		return "", errors.New("replacement provider conversation is not confirmed")
	}
	if state, detail := InspectHolder(holder); state != LeaseValid {
		return "", fmt.Errorf("replacement holder changed during confirmation: %s", detail)
	}
	return wake, nil
}

func (b *GhosttyBackend) recoverBoundSeats(in seatRecovery) bool {
	switch in.inspection.Status {
	case InspectUnknown:
		potential := ghosttyRecoveryCandidates(in.request.Config.Agents, in.inspection.MissingSeats, ghosttyPresentSeatCandidates(in.request, in.binding, nil))
		if in.attachSafe && in.request.Config.RecoverExitedSeats &&
			!in.request.Rebind && in.request.HeldLease == nil && in.selected == in.binding.Backend && in.binding.Profile == in.detect.Profile.Identity() && len(potential) > 0 &&
			ghosttyRosterMatches(in.request.Config.Agents, in.binding, potential) {
			err := b.recoverSeats(in.request, in.lease, in.binding.LaunchNonce, potential, in.result)
			if err == nil {
				in.result.Outcome, in.result.AggregateCode, in.result.Backend = OutcomeRecovered, 0, in.selected
				in.result.Reason, in.result.Evidence, in.result.Remedy = "", "", ""
			} else {
				recordGhosttySeatRefusal(in.result, err)
			}
			return true
		}
	case InspectPresent:
		if in.attachSafe && in.request.Config.RecoverExitedSeats && !in.request.Rebind && in.request.HeldLease == nil && in.binding.Backend == in.selected && in.binding.Profile == in.detect.Profile.Identity() && ghosttyRosterMatches(in.request.Config.Agents, in.binding, nil) {
			presentable := false
			present := ghosttyPresentSeatCandidates(in.request, in.binding, nil)
			if len(present) > 0 {
				in.result.Outcome, in.result.Reason = OutcomeActionRequired, "inspect_unknown"
				err := b.recoverSeats(in.request, in.lease, in.binding.LaunchNonce, present, in.result)
				if err == nil {
					for _, seat := range present {
						for _, row := range in.result.Agents {
							if row.Handle == seat.Handle && row.RecoveredPane != "" {
								presentable = true
							}
						}
					}
					if presentable {
						in.result.Outcome, in.result.AggregateCode, in.result.Backend = OutcomeRecovered, 0, in.selected
						in.result.Reason, in.result.Evidence, in.result.Remedy = "", "", ""
					}
				} else {
					recordGhosttySeatRefusal(in.result, err)
					if in.result.Remedy == "" {
						in.result.Remedy = fmt.Sprintf("inspect the launch state in session %s and retry amq launch", in.request.Session)
					}
				}
				if presentable || err != nil {
					return true
				}
			}
		}
	}
	return false
}

func (*ghosttySeatIntent) unfinished(record LaunchJournal, _ *fsq.DeliveryRoot) (string, string) {
	return "ghostty_seat_recovery_unfinished", record.ghosttyRecoveryRemedy()
}

func (*ghosttySeatIntent) settle(request ReconcileRequest, record LaunchJournal, result ReconcileResult) ReconcileResult {
	return settleGhosttyIntent(request, record, result)
}

func (g *ghosttyExecution) validate(ticket ExecutionTicket) error {
	if ticket.Backend != LauncherGhostty || !validUUID(g.Layout) ||
		(g.Terminal != "" && !validUUID(g.Terminal)) ||
		(g.Holder != nil && (g.Holder.PID <= 0 || g.Holder.BootID == "" || g.Holder.ProcessStart == "")) {
		return errors.New("invalid Ghostty seat execution identity")
	}
	return nil
}

func (g *ghosttyExecution) authorize(template *ExecutionTicket, _ ExecutionTicket) {
	template.GhosttySeat = &ghosttyExecution{Layout: g.Layout, Terminal: g.Terminal}
}

func (g *ghosttyExecution) setHolder(holder *HolderIdentity) { g.Holder = holder }
func (g *ghosttyExecution) execHolder() *HolderIdentity      { return g.Holder }

func (g *ghosttyExecution) prepare(root *fsq.DeliveryRoot, _ *Lease, ticket *ExecutionTicket) error {
	if g.Terminal == "" {
		return nil
	}
	return verifyGhosttyDispatch(root, *ticket)
}
