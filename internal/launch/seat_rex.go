package launch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// rexReplaceAbsentScript splits a new pane off a surviving sibling in the bound
// Rex tab: a replacement when the previous target pane is already globally
// absent, or an added seat, which has no previous pane. Everything runs over
// one control connection so server generation, global absence of the old pane,
// and exact surviving sibling inventory hold atomically at split time. Any
// refusal returns before session.new_split runs.
const rexReplaceAbsentScript = `local a = rex.args
local st, err = rex.call("server.status")
if not st then return {error = "server.status: " .. tostring(err)} end
local function refuse(kind) return {instance_id = st.instance_id, refused = kind} end
if st.instance_id ~= a.instance then return refuse("generation") end
if a.old then
  local list, err = rex.call("session.list")
  if not list then return {instance_id = st.instance_id, error = "session.list: " .. tostring(err)} end
  if type(list.sessions) ~= "table" then return refuse("inventory") end
  for _, s in ipairs(list.sessions) do
    local blocks, berr = rex.call("session.list_blocks", {session_id = s.session_id})
    if not blocks then return {instance_id = st.instance_id, error = "session.list_blocks: " .. tostring(berr)} end
    if type(blocks.blocks) ~= "table" then return refuse("inventory") end
    for _, b in ipairs(blocks.blocks) do
      if type(b) == "table" and type(b.block_id) == "string" and string.lower(b.block_id) == string.lower(a.old) then
        return refuse("old_present")
      end
    end
  end
end
local attached, err = rex.call("session.attach", {session_id = a.session})
if not attached then return {instance_id = st.instance_id, error = "session.attach: " .. tostring(err)} end
local view = attached.view
if type(view) ~= "table" or type(view.windows) ~= "table" then return refuse("inventory") end
local want, bound, left, found = {}, {}, 0, false
if a.old then bound[string.lower(a.old)] = true end
for _, id in ipairs(a.siblings) do
  want[id] = true
  bound[string.lower(id)] = true
  left = left + 1
end
for _, w in ipairs(view.windows) do
  if type(w) ~= "table" then return refuse("inventory") end
  if w.window_id == a.window then
    if found or type(w.layers) ~= "table" then return refuse("inventory") end
    found = true
    for _, layer in ipairs(w.layers) do
      if type(layer) ~= "table" or type(layer.blocks) ~= "table" then return refuse("inventory") end
      for _, b in ipairs(layer.blocks) do
        if type(b) ~= "table" or type(b.block_id) ~= "string" then return refuse("inventory") end
        if want[b.block_id] then
          if b.creator_name ~= a.creator then return refuse("inventory") end
          want[b.block_id] = nil
          left = left - 1
        elseif not a.shared then
          return refuse("inventory")
        end
      end
    end
  end
end
if not found or left ~= 0 then return refuse("inventory") end
local split, err = rex.call("session.new_split", a.split)
if not split then return {instance_id = st.instance_id, error = "session.new_split: " .. tostring(err)} end
if type(split) ~= "table" or type(split.block_ids) ~= "table" or #split.block_ids ~= 1 then
  return {instance_id = st.instance_id, split = split, error = "session.new_split: the answer does not name exactly one pane"}
end
local h4 = "%x%x%x%x"
local made = split.block_ids[1]
if type(made) ~= "string" or not made:match("^block:" .. h4 .. h4 .. "%-" .. h4 .. "%-" .. h4 .. "%-" .. h4 .. "%-" .. h4 .. h4 .. h4 .. "$") then
  return {instance_id = st.instance_id, split = split, error = "session.new_split: the answer does not name a pane id"}
end
if bound[string.lower(made)] then
  return {instance_id = st.instance_id, split = split, error = "session.new_split: the answer names bound pane " .. made}
end
return {instance_id = st.instance_id, result = split}
`

// rexRemoveScript atomically closes one vacant Rex pane on one control
// connection after rechecking the exact server generation, exact bound tab
// inventory, and target pane vacancy (exited, or idle/exited when restored).
const rexRemoveScript = rexIdleShellLua + `local a = rex.args
local st, err = rex.call("server.status")
if not st then return {error = "server.status: " .. tostring(err)} end
local function refuse(kind) return {instance_id = st.instance_id, refused = kind} end
if st.instance_id ~= a.instance then return refuse("generation") end
local attached, err = rex.call("session.attach", {session_id = a.session})
if not attached then return {instance_id = st.instance_id, error = "session.attach: " .. tostring(err)} end
local view = attached.view
if type(view) ~= "table" or type(view.windows) ~= "table" then return refuse("inventory") end
local want, left, found = {}, 0, false
for _, id in ipairs(a.blocks) do
  want[id] = true
  left = left + 1
end
for _, w in ipairs(view.windows) do
  if type(w) ~= "table" then return refuse("inventory") end
  if w.window_id == a.window then
    if found or type(w.layers) ~= "table" then return refuse("inventory") end
    found = true
    for _, layer in ipairs(w.layers) do
      if type(layer) ~= "table" or type(layer.blocks) ~= "table" then return refuse("inventory") end
      for _, b in ipairs(layer.blocks) do
        if type(b) ~= "table" or type(b.block_id) ~= "string" then return refuse("inventory") end
        if want[b.block_id] then
          if b.creator_name ~= a.creator then return refuse("inventory") end
          want[b.block_id] = nil
          left = left - 1
        elseif not a.shared then
          return refuse("inventory")
        end
      end
    end
  end
end
if not found or left ~= 0 then return refuse("inventory") end
local p, err = rex.call("com.superlogical.terminal.process", {session_id = a.session, block_id = a.old})
if not p then return {instance_id = st.instance_id, error = "com.superlogical.terminal.process: " .. tostring(err)} end
if type(p) ~= "table" then return refuse("process") end
if a.restored then
  if not restored_pane_free(p) then return refuse("running") end
else
  if p.last_exit == nil then return refuse("running") end
  if type(p.last_exit) ~= "table" or p.child ~= nil or p.foreground ~= nil then return refuse("process") end
end
local closed, err = rex.call("block.close", {session_id = a.session, block_id = a.old})
if not closed then return {instance_id = st.instance_id, error = "block.close: " .. tostring(err)} end
return {instance_id = st.instance_id, result = closed}
`

func resolveRexSeatBackend(backends map[string]Backend) (*RexBackend, error) {
	rexBackend, ok := backends[LauncherRex].(*RexBackend)
	if !ok || rexBackend == nil {
		return nil, errors.New("rex backend is unavailable")
	}
	return rexBackend, nil
}

func parseRexBlockResource(opaque string) (string, bool) {
	id, ok := strings.CutPrefix(opaque, rexBlockPrefix)
	if !ok || !validUUID(id) {
		return "", false
	}
	return strings.ToLower(id), true
}

func rexSiblingBlocks(binding BindingRecord, targetHandle string) ([]string, error) {
	var blocks []string
	for _, res := range binding.Resources.Resources {
		if res.Agent == "" || res.Agent == targetHandle {
			continue
		}
		id, ok := parseRexBlockResource(res.OpaqueID)
		if !ok {
			return nil, fmt.Errorf("invalid rex sibling pane identity %q for %s", res.OpaqueID, res.Agent)
		}
		blocks = append(blocks, id)
	}
	return blocks, nil
}

func buildRexSeatCandidateBinding(baseline BindingRecord, handle, targetRev, newBlockID string) BindingRecord {
	cand := baseline
	cand.Revision = targetRev
	updated := make([]ResourceIdentity, len(baseline.Resources.Resources))
	for i, res := range baseline.Resources.Resources {
		if res.Agent == handle {
			res.OpaqueID = rexBlockPrefix + strings.ToLower(newBlockID)
		}
		updated[i] = res
	}
	cand.Resources = ResourceIdentitySet{Version: baseline.Resources.Version, Resources: updated}
	return cand
}

func verifyRexSeatContext(ctx context.Context, b *RexBackend, binding BindingRecord) (rexInventory, string, error) {
	windowID, nonce, err := parseRexWindowResource(binding)
	if err != nil {
		return rexInventory{}, "", err
	}
	if nonce != binding.LaunchNonce {
		return rexInventory{}, "", errors.New("rex window nonce differs from binding")
	}
	inv, err := b.inventory(ctx)
	if err != nil {
		return rexInventory{}, "", err
	}
	if inv.APIRevision < rexMinAPIRevision {
		return rexInventory{}, "", fmt.Errorf("rex api revision %d is unsupported (want >=%d)", inv.APIRevision, rexMinAPIRevision)
	}
	if err := checkBindingContext(binding, LauncherRex, RexProfile(), b.hostname, func() string { return rexInstancePrefix + inv.Instance }, "rex server is unreachable"); err != nil {
		return inv, "", err
	}
	return inv, windowID, nil
}

// splitBoundTab adds one pane to the bound tab next to anchor. An empty old
// means that the new pane replaces none.
func (b *RexBackend) splitBoundTab(ctx context.Context, instance, session, window string, shared bool, siblings []string, old, anchor, direction string, block rexLayoutBlock) (string, error) {
	sibs := make([]string, 0, len(siblings))
	for _, id := range siblings {
		sibs = append(sibs, "block:"+id)
	}
	split := map[string]any{
		"session_id": "session:" + session,
		"anchor_id":  "block:" + anchor,
		"direction":  direction,
		"side":       "after",
		"ratio":      0.5,
		"focus":      false,
		"layout":     rexLayoutNode{Block: &block},
	}
	args := map[string]any{
		"instance": instance,
		"session":  "session:" + session,
		"window":   "window:" + window,
		"shared":   shared,
		"siblings": sibs,
		"creator":  rexTerminalCreator,
		"split":    split,
	}
	if old != "" {
		args["old"] = "block:" + old
	}
	raw, err := b.script(ctx, rexReplaceAbsentScript, args)
	if err != nil {
		return "", fmt.Errorf("rex seat split: %w", err)
	}
	var parsed struct {
		InstanceID *string         `json:"instance_id"`
		Refused    *string         `json:"refused"`
		Error      *string         `json:"error"`
		Split      json.RawMessage `json:"split"`
		Result     json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("parse rex seat split: %w", err)
	}
	if parsed.Error != nil {
		message := *parsed.Error
		for _, method := range []string{"server.status:", "session.list:", "session.list_blocks:", "session.attach:"} {
			if strings.HasPrefix(message, method) {
				return "", &rexNoChangeError{reason: "rex " + message}
			}
		}
		if len(parsed.Split) != 0 {
			return "", fmt.Errorf("rex %s: %s", message, parsed.Split)
		}
		return "", &rexScriptError{message: message}
	}
	if parsed.InstanceID == nil || !validUUID(*parsed.InstanceID) {
		return "", errors.New("rex seat split result has no server generation")
	}
	live := strings.ToLower(*parsed.InstanceID)
	if parsed.Refused != nil {
		switch *parsed.Refused {
		case "generation":
			return "", &rexNoChangeError{reason: "rex server generation changed to " + live}
		case "inventory":
			return "", &rexNoChangeError{reason: "the bound tab changed"}
		case "old_present":
			return "", &rexNoChangeError{reason: "previous pane " + old + " is still present on the server"}
		}
		return "", fmt.Errorf("rex seat split refused: %s", *parsed.Refused)
	}
	if live != instance {
		return "", fmt.Errorf("rex seat split ran on server generation %s, want %s", live, instance)
	}
	return parseRexSplit(parsed.Result)
}

func (b *RexBackend) closeVacantPane(ctx context.Context, instance, session, window string, shared bool, bound []string, old string, restored bool) error {
	blocks := make([]string, 0, len(bound))
	for _, id := range bound {
		blocks = append(blocks, "block:"+id)
	}
	raw, err := b.script(ctx, rexRemoveScript, map[string]any{
		"instance": instance,
		"session":  "session:" + session,
		"window":   "window:" + window,
		"shared":   shared,
		"blocks":   blocks,
		"creator":  rexTerminalCreator,
		"old":      "block:" + old,
		"restored": restored,
	})
	if err != nil {
		return fmt.Errorf("rex pane close: %w", err)
	}
	var parsed struct {
		InstanceID *string         `json:"instance_id"`
		Refused    *string         `json:"refused"`
		Error      *string         `json:"error"`
		Result     json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return fmt.Errorf("parse rex pane close: %w", err)
	}
	if parsed.Error != nil {
		message := *parsed.Error
		for _, method := range []string{"server.status:", "session.attach:", "com.superlogical.terminal.process:"} {
			if strings.HasPrefix(message, method) {
				return &rexNoChangeError{reason: "rex " + message}
			}
		}
		return &rexScriptError{message: message}
	}
	if parsed.InstanceID == nil || !validUUID(*parsed.InstanceID) {
		return errors.New("rex pane close result has no server generation")
	}
	live := strings.ToLower(*parsed.InstanceID)
	if parsed.Refused != nil {
		switch *parsed.Refused {
		case "generation":
			return &rexNoChangeError{reason: "rex server generation changed to " + live}
		case "inventory":
			return &rexNoChangeError{reason: "the bound tab changed"}
		case "running":
			return &rexNoChangeError{reason: "pane " + old + " runs a program"}
		case "process":
			return &rexNoChangeError{reason: "pane " + old + " reports its program in an unknown shape"}
		}
		return fmt.Errorf("rex pane close refused: %s", *parsed.Refused)
	}
	if live != instance {
		return fmt.Errorf("rex pane close ran on server generation %s, want %s", live, instance)
	}
	return nil
}

func verifyRexTargetPaneVacant(ctx context.Context, b *RexBackend, binding BindingRecord, instance, session, blockID, handle string, priorTicket *ExecutionTicket, stop bool, r *SeatReplaceResult) (bool, bool) {
	restored := priorTicket != nil && rexRestoredSeat(binding, *priorTicket)
	panes, err := b.paneProcesses(ctx, instance, session, []string{blockID})
	if err != nil {
		r.refuse("seat_ownership_unverified", fmt.Sprintf("cannot inspect rex pane %s: %v", blockID, err))
		return restored, false
	}
	pane := panes[blockID]
	vacant := (!restored && pane.exited) || (restored && (pane.idle || pane.exited))
	if !vacant {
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
		r.refuse(reason, fmt.Sprintf("rex pane %s for %s is still live; exit it gracefully before retrying", blockID, handle))
		return restored, false
	}
	if priorTicket != nil {
		for _, holder := range priorTicket.seatProcesses() {
			if slices.Contains(pane.pids, holder.PID) {
				reason := "seat_live_or_unverified"
				if stop {
					reason = StopLiveSeatReason(priorTicket.Provider)
				}
				r.Target.StopSeam = "none"
				r.Target.StopState = "still_running"
				r.refuse(reason, fmt.Sprintf("seat %s recorded process %d is still listed in rex pane %s", handle, holder.PID, blockID))
				return restored, false
			}
		}
	}
	return restored, true
}

// replaceRexSeat executes `amq launch seat replace` on a Rex managed layout.
func replaceRexSeat(req SeatReplaceRequest, binding BindingRecord, r SeatReplaceResult) SeatReplaceResult {
	if req.AbandonFailed {
		r.refuse("no_failed_replace_to_abandon", fmt.Sprintf("no unresolved failed seat replacement exists for %s", req.Handle))
		return r
	}
	rexBackend, err := resolveRexSeatBackend(req.Backends)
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
	r.Target.Resource = targetRes.OpaqueID
	oldBlockID, ok := parseRexBlockResource(targetRes.OpaqueID)
	if !ok {
		r.refuse("invalid_bound_resource", fmt.Sprintf("bound resource %q for %s is not a rex pane", targetRes.OpaqueID, req.Handle))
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

	// Inspect Rex server generation, bound tab, surviving siblings, and target pane.
	inv, windowID, ctxErr := verifyRexSeatContext(req.Context, rexBackend, binding)
	if ctxErr != nil {
		r.refuse("backend_unverified", ctxErr.Error())
		return r
	}
	boundBlocks, err := rexBoundBlocks(binding)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	siblingBlocks, err := rexSiblingBlocks(binding, req.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}

	win, hasWin := inv.layoutWindow(windowID, binding)
	panePresent := false
	restored := false
	switch {
	case hasWin && win.holdsExactly(boundBlocks):
		panePresent = true
		restored, ok = verifyRexTargetPaneVacant(req.Context, rexBackend, binding, inv.Instance, win.Session, oldBlockID, req.Handle, priorTicketPtr, req.Stop, &r)
		if !ok {
			return r
		}
	case inv.live([]string{oldBlockID}) > 0:
		r.refuse("seat_leaf_moved", fmt.Sprintf("rex pane %s for %s moved outside its bound tab %s", oldBlockID, req.Handle, windowID))
		return r
	case hasWin && len(siblingBlocks) > 0 && win.holdsExactly(siblingBlocks):
		panePresent = false
	case !hasWin && len(siblingBlocks) == 0:
		r.refuse("seat_terminal_absent", fmt.Sprintf("rex tab %s for sole seat %s is absent; run amq launch or amq launch close", windowID, req.Handle))
		return r
	default:
		r.refuse("layout_unverified", fmt.Sprintf("bound rex tab %s pane inventory differs from binding", windowID))
		return r
	}

	// Build fresh plan + verify session-scoped declaration trust before locking.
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
	allFreshPlan, plannedTarget, freshDigest, authSnapshot, planReason, planErr := buildSeatReplaceFreshPlan(req, req.Config, amqExecutable, seatNonce)
	if planErr != nil {
		if planReason == "" {
			planReason = "seat_plan_failed"
		}
		r.refuse(planReason, planErr.Error())
		return r
	}
	r.TrustDigest = freshDigest
	r.Warning = plannedTarget.plan.SeatStatusWarning
	r.Target.ConversationDisposition = string(DispositionFresh)
	if req.KeepConversation {
		r.Target.ConversationDisposition = string(DispositionResumed)
		if priorTicketPtr == nil {
			r.refuse("ticket_unverified", "a previous execution ticket is required to compare a resumed seat")
			return r
		}
		req.KeepConversationPrevious = priorTicketPtr
		if err := validateKeepConversationPreflight(&req, *priorTicketPtr, plannedTarget); err != nil {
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
		r.Target.Resource = ""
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

	// Re-verify Rex server generation, tab inventory, and target pane vacancy under lease.
	inv, windowID, ctxErr = verifyRexSeatContext(req.Context, rexBackend, binding)
	if ctxErr != nil {
		r.refuse("layout_changed", ctxErr.Error())
		return r
	}
	win, hasWin = inv.layoutWindow(windowID, binding)
	if panePresent {
		if !hasWin || !win.holdsExactly(boundBlocks) {
			r.refuse("layout_changed", fmt.Sprintf("bound rex tab %s changed before seat replacement", windowID))
			return r
		}
		restored, ok = verifyRexTargetPaneVacant(req.Context, rexBackend, binding, inv.Instance, win.Session, oldBlockID, req.Handle, priorTicketPtr, req.Stop, &r)
		if !ok {
			return r
		}
	} else {
		if inv.live([]string{oldBlockID}) > 0 || !hasWin || !win.holdsExactly(siblingBlocks) {
			r.refuse("layout_changed", fmt.Sprintf("bound rex tab %s changed before absent-pane replacement", windowID))
			return r
		}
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
	} else {
		if _, _, ok := preflightTargetVacancyOrStop(req, binding, req.Handle, targetRes.OpaqueID, priorTicketPtr, &r); !ok {
			return r
		}
	}

	// Build replacement block command and ticket template before journaling intent.
	rexAMQ, err := rexAMQPath(reloadedAMQ)
	if err != nil {
		r.refuse("amq_executable_unverified", err.Error())
		return r
	}
	block, err := rexAgentBlock(CreateRequest{Root: req.Root, AMQPath: rexAMQ, ProjectRoot: req.ProjectRoot, Session: req.Session}, targetPlanned.plan)
	if err != nil {
		r.refuse("seat_plan_failed", err.Error())
		return r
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
	replacementTicket, err := plannedExecutionTicket(reconcileReq, targetPlanned, reloadedAMQ, LauncherRex, binding.Profile)
	if err != nil {
		r.refuse("ticket_build_failed", err.Error())
		return r
	}

	// Snapshot prior conversation & prior ticket, then persist Phase: "intent" journal.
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
	journal.SeatOp.TabNeighbors = rexTabNeighbors(inv, windowID, binding)
	if err := WriteJournal(req.Root, lease, journal); err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_rex_intent_written"); err != nil {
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
	if err := callCrashHook(req.CrashHook, "seat_rex_dispatched"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Execute single-connection Rex replacement.
	var newBlockID string
	var replaceErr error
	if panePresent {
		newBlockID, replaceErr = rexBackend.replacePane(req.Context, inv.Instance, win.Session, windowID, rexSharesTab(binding), boundBlocks, oldBlockID, restored, block)
	} else {
		newBlockID, replaceErr = rexBackend.splitBoundTab(req.Context, inv.Instance, win.Session, windowID, rexSharesTab(binding), siblingBlocks, oldBlockID, siblingBlocks[0], "horizontal", block)
	}
	if replaceErr != nil && newBlockID == "" {
		if unchanged, ok := errors.AsType[*rexNoChangeError](replaceErr); ok {
			if clearErr := ClearJournal(req.Root, lease, journal); clearErr != nil {
				r.refuse("journal_clear_failed", clearErr.Error())
				return r
			}
			r.refuse("seat_state_changed", unchanged.Error())
			return r
		}
		r.refuse("seat_replace_indeterminate", fmt.Sprintf("rex did not confirm replacing pane %s: %v; rerun amq launch seat replace --session %s --handle %s --dry-run", oldBlockID, replaceErr, req.Session, req.Handle))
		return r
	}

	// Persist Phase: "mutated" immediately when Rex names newBlockID (even if
	// block.close of oldBlockID failed with OldStillOpen).
	cand := buildRexSeatCandidateBinding(binding, req.Handle, targetRev, newBlockID)
	journal.Phase = JournalCreated
	journal.SeatOp.Phase = SeatOpPhaseMutated
	journal.SeatOp.NewResource = rexBlockPrefix + newBlockID
	journal.SeatOp.CandidateBinding = &cand
	journal.SeatOp.OldStillOpen = replaceErr != nil
	if err := WriteJournal(req.Root, lease, journal); err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_rex_mutated"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}
	if replaceErr != nil {
		r.Target.Resource = journal.SeatOp.NewResource
		r.refuse("seat_replace_partial",
			fmt.Sprintf("rex created replacement pane %s but did not confirm closing old pane %s (%v); close both panes and rerun amq launch seat replace --session %s --handle %s",
				newBlockID, oldBlockID, replaceErr, req.Session, req.Handle))
		return r
	}

	// Stage nonce-matched CapturePending conversation and Rex replacement ticket
	// while the launch lease is still held (amq __launch-exec waits for lease).
	pendingConv := targetPlanned.record
	if err := writeReplacementConversation(req, lease, pendingConv); err != nil {
		r.refuse("conversation_write_failed", err.Error())
		return r
	}
	replacementTicket.RexSeat = &rexExecution{Layout: binding.LaunchNonce, Window: windowID, Block: newBlockID, Instance: inv.Instance}
	if err := WriteExecutionTicket(req.Root, lease, replacementTicket); err != nil {
		r.refuse("ticket_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_rex_ticket_staged"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}

	// Release lease so amq __launch-exec inside newBlockID can acquire its
	// execution lease, pass verifyRexDispatch, promote capture, and acknowledge.
	leaseReleased = true
	if err := lease.Release(); err != nil {
		r.refuse("lease_release_failed", err.Error())
		return r
	}

	return finishRexSeatReplacement(req, rexBackend, journal, windowID, win.Session, inv.Instance, newBlockID, pendingConv, r)
}

func finishRexSeatReplacement(req SeatReplaceRequest, rexBackend *RexBackend, journal LaunchJournal, windowID, session, instance, newBlockID string, pendingConv ConversationRecord, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	r.SeatGeneration = op.SeatNonce
	r.Target.Resource = op.NewResource

	timeout, poll := rexBackend.healthBudget()
	ctx, cancel := context.WithTimeout(req.Context, timeout)
	defer cancel()
	exitedAfterAck := false
	for {
		ticket, tErr := LoadExecutionTicket(req.Root, op.Handle)
		panes, pErr := rexBackend.paneProcesses(ctx, instance, session, []string{newBlockID})
		if tErr == nil && ticket.LaunchNonce == op.SeatNonce {
			dead := pErr == nil && panes[newBlockID].exited
			if pErr != nil {
				if inv, invErr := rexBackend.inventory(ctx); invErr == nil && inv.Instance == instance && inv.live([]string{newBlockID}) == 0 {
					dead = true
				}
			}
			if executionProviderReadyForState(ticket, dead) {
				if ticket.RexSeat == nil || ticket.RexSeat.Layout != op.Baseline.LaunchNonce ||
					ticket.RexSeat.Window != windowID || ticket.RexSeat.Block != newBlockID || ticket.RexSeat.Instance != instance {
					r.refuse("seat_replace_unconfirmed", "replacement execution ticket rex anchor does not match replacement pane")
					return r
				}
				if pErr == nil {
					pane := panes[newBlockID]
					if !pane.exited {
						holder := ticket.SeatExecHolder()
						if holder == nil {
							holder = ticket.ProviderProcess
						}
						holderOK := holder != nil
						if holder != nil {
							hs, _ := InspectHolder(*holder)
							holderOK = hs == LeaseValid
							if holderOK && pane.child > 0 {
								child, cErr := HolderOf(pane.child)
								holderOK = cErr == nil && ProcessRunsUnder(holder.PID, child)
							}
						}
						if holderOK {
							if req.CheckSeatRuntime == nil {
								break
							}
							if _, rtErr := req.CheckSeatRuntime(ticket, SeatReplacement); rtErr == nil {
								break
							}
						}
					} else {
						exitedAfterAck = true
						break
					}
				} else {
					if inv, invErr := rexBackend.inventory(ctx); invErr == nil && inv.Instance == instance && inv.live([]string{newBlockID}) == 0 {
						exitedAfterAck = true
						break
					}
				}
			} else if pErr == nil && panes[newBlockID].exited {
				r.refuse("seat_replace_exited_unconfirmed",
					fmt.Sprintf("replacement rex pane %s exited before acknowledgement (ticket=%s); inspect pane %s and run amq launch seat replace --session %s --handle %s --abandon-failed if unprogressed",
						newBlockID, ticket.State, newBlockID, req.Session, op.Handle))
				return r
			} else if pErr != nil {
				if inv, invErr := rexBackend.inventory(ctx); invErr == nil && inv.Instance == instance && inv.live([]string{newBlockID}) == 0 {
					r.refuse("seat_replace_exited_unconfirmed",
						fmt.Sprintf("replacement rex pane %s vanished before acknowledgement (ticket=%s); rerun amq launch seat replace --session %s --handle %s to settle absent",
							newBlockID, ticket.State, req.Session, op.Handle))
					return r
				}
			}
		}
		if rexBackend.doSleep(ctx, poll) != nil || ctx.Err() != nil {
			r.refuse("seat_replace_unconfirmed",
				fmt.Sprintf("replacement in rex pane %s did not acknowledge within %s; rerun amq launch seat replace --session %s --handle %s",
					newBlockID, timeout, req.Session, op.Handle))
			return r
		}
	}

	return publishRexSeatReplacement(req, rexBackend, journal, windowID, instance, newBlockID, pendingConv, exitedAfterAck, r)
}

func publishRexSeatReplacement(req SeatReplaceRequest, rexBackend *RexBackend, journal LaunchJournal, windowID, instance, newBlockID string, pendingConv ConversationRecord, exitedAfterAck bool, r SeatReplaceResult) SeatReplaceResult {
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
	if ticket.RexSeat == nil || ticket.RexSeat.Layout != op.Baseline.LaunchNonce ||
		ticket.RexSeat.Window != windowID || ticket.RexSeat.Block != newBlockID || ticket.RexSeat.Instance != instance {
		r.refuse("seat_replace_unconfirmed", "replacement execution ticket rex anchor does not match replacement pane")
		return r
	}

	inv, _, ctxErr := verifyRexSeatContext(req.Context, rexBackend, op.Baseline)
	if ctxErr != nil {
		r.refuse("layout_changed", ctxErr.Error())
		return r
	}
	candBlocks, err := rexBoundBlocks(cand)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	siblingBlocks, err := rexSiblingBlocks(op.Baseline, op.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	win, hasWin := journal.SeatOp.rexWindow(inv, windowID)
	switch {
	case hasWin && win.holdsExactly(candBlocks):
		panes, pErr := rexBackend.paneProcesses(req.Context, inv.Instance, win.Session, []string{newBlockID})
		if pErr != nil {
			r.refuse("seat_replace_unconfirmed", fmt.Sprintf("cannot inspect replacement rex pane %s: %v", newBlockID, pErr))
			return r
		}
		if panes[newBlockID].exited {
			exitedAfterAck = true
		}
	case inv.live([]string{newBlockID}) > 0:
		r.refuse("seat_leaf_moved", fmt.Sprintf("replacement rex pane %s moved outside bound tab %s", newBlockID, windowID))
		return r
	case (len(siblingBlocks) > 0 && hasWin && win.holdsExactly(siblingBlocks)) || (len(siblingBlocks) == 0 && !hasWin):
		exitedAfterAck = true
	default:
		r.refuse("layout_changed", fmt.Sprintf("bound rex tab %s changed before publication", windowID))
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

	// Publish CandidateBinding (with NewResource and rotated Revision).
	if !reflect.DeepEqual(current, cand) {
		if err := WriteBinding(req.Root, publish, cand); err != nil {
			r.refuse("binding_write_failed", err.Error())
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_rex_binding_published"); err != nil {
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

func resumeRexSeatReplace(req SeatReplaceRequest, journal LaunchJournal, r SeatReplaceResult) SeatReplaceResult {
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

	// Independent caller guard across all baseline bound handles.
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

	rexBackend, err := resolveRexSeatBackend(req.Backends)
	if err != nil {
		r.refuse("backend_unsupported", err.Error())
		return r
	}
	inv, windowID, ctxErr := verifyRexSeatContext(req.Context, rexBackend, op.Baseline)
	if ctxErr != nil {
		r.refuse("backend_unverified", ctxErr.Error())
		return r
	}
	oldBlockID, ok := parseRexBlockResource(op.OldResource)
	if !ok {
		r.refuse("invalid_bound_resource", fmt.Sprintf("invalid old resource %q in rex seat journal", op.OldResource))
		return r
	}
	boundBlocks, err := rexBoundBlocks(op.Baseline)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	siblingBlocks, err := rexSiblingBlocks(op.Baseline, op.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	win, hasWin := journal.SeatOp.rexWindow(inv, windowID)

	// Row 1: Crash after WriteBinding published CandidateBinding and before ClearJournal.
	if isPublished {
		if req.AbandonFailed {
			r.refuse("seat_replace_progressed_evidence", "replacement binding is already published; rerun without --abandon-failed to finalize")
			return r
		}
		newBlockID, ok := parseRexBlockResource(op.NewResource)
		if !ok {
			r.refuse("invalid_bound_resource", fmt.Sprintf("invalid new resource %q in rex seat journal", op.NewResource))
			return r
		}
		ticket, hasTicket, tErr := loadOptionalExecutionTicket(req.Root, op.Handle)
		if tErr != nil || !hasTicket || ticket.LaunchNonce != op.SeatNonce {
			r.refuse("seat_replace_unfinished", "published seat replacement ticket has no execution evidence; inspect execution state")
			return r
		}
		candBlocks, err := rexBoundBlocks(*op.CandidateBinding)
		if err != nil {
			r.refuse("invalid_bound_resource", err.Error())
			return r
		}
		exitedAfterAck := false
		switch {
		case hasWin && win.holdsExactly(candBlocks):
			panes, pErr := rexBackend.paneProcesses(req.Context, inv.Instance, win.Session, []string{newBlockID})
			if pErr != nil {
				r.refuse("seat_replace_unfinished", fmt.Sprintf("cannot inspect published replacement rex pane %s: %v", newBlockID, pErr))
				return r
			}
			exitedAfterAck = panes[newBlockID].exited
		case inv.live([]string{newBlockID}) > 0:
			r.refuse("seat_leaf_moved", fmt.Sprintf("published replacement rex pane %s moved outside bound tab %s", newBlockID, windowID))
			return r
		case (len(siblingBlocks) > 0 && hasWin && win.holdsExactly(siblingBlocks)) || (len(siblingBlocks) == 0 && !hasWin):
			exitedAfterAck = true
		default:
			r.refuse("layout_unverified", fmt.Sprintf("bound rex tab %s does not match published candidate binding", windowID))
			return r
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
		return publishRexSeatReplacement(req, rexBackend, journal, windowID, inv.Instance, newBlockID, pendingConv, exitedAfterAck, r)
	}

	// Row 2: Crash after Phase: "intent".
	if op.Phase == SeatOpPhaseIntent {
		if req.AbandonFailed {
			r.refuse("no_failed_replace_to_abandon", "intent journal has no confirmed replacement pane; rerun without --abandon-failed to inspect or roll back")
			return r
		}
		// Zero backend effect is proven ONLY when:
		//   (a) !op.Dispatched and tab holds exact baseline or exact siblings (with old globally absent), OR
		//   (b) op.Dispatched and tab STILL holds exact baseline boundBlocks (since replacePane never
		//       reuses oldBlockID, exact boundBlocks proves neither split nor close mutated the tab),
		//       and a tab that the layout shares holds no pane that was not there before.
		if !op.rexReplaceHadNoEffect(inv, windowID, boundBlocks, siblingBlocks, oldBlockID) {
			r.refuse("seat_replace_unfinished",
				fmt.Sprintf("rex seat replace for %s may have mutated tab %s (old pane %s); inspect tab %s and close any unrecorded replacement pane before retrying",
					op.Handle, windowID, oldBlockID, windowID))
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
		return rollbackRexIntentUnderLease(req, rexBackend, journal, windowID, boundBlocks, siblingBlocks, oldBlockID, r)
	}

	// Row 4 / 5 / 6: Phase: "mutated" (NewResource recorded in journal, binding still Baseline).
	newBlockID, ok := parseRexBlockResource(op.NewResource)
	if !ok {
		r.refuse("invalid_bound_resource", fmt.Sprintf("invalid new resource %q in rex seat journal", op.NewResource))
		return r
	}
	if op.OldStillOpen && inv.live([]string{oldBlockID}) > 0 {
		r.refuse("seat_replace_partial",
			fmt.Sprintf("rex created replacement pane %s and old pane %s is still open; close both panes and rerun amq launch seat replace --session %s --handle %s to settle absent",
				newBlockID, oldBlockID, req.Session, op.Handle))
		return r
	}
	if inv.live([]string{oldBlockID}) > 0 {
		r.refuse("seat_replace_partial",
			fmt.Sprintf("old rex pane %s is still live alongside replacement pane %s; close both panes and rerun amq launch seat replace --session %s --handle %s",
				oldBlockID, newBlockID, req.Session, op.Handle))
		return r
	}

	candBlocks, err := rexBoundBlocks(*op.CandidateBinding)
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

	// Case A: Both OldResource and NewResource are globally absent.
	if inv.live([]string{newBlockID}) == 0 {
		if len(siblingBlocks) > 0 && (!hasWin || !win.holdsExactly(siblingBlocks)) {
			r.refuse("layout_unverified", fmt.Sprintf("surviving siblings in rex tab %s do not match baseline", windowID))
			return r
		}
		if err := verifySettlingAbsentArtifactsAdmissible(req.Root, op, req.AbandonFailed); err != nil {
			if req.AbandonFailed {
				r.refuse("seat_replace_progressed_evidence", fmt.Sprintf("cannot abandon progressed seat replace for %s: %v", op.Handle, err))
			} else {
				r.refuse("seat_replace_unfinished", fmt.Sprintf("both old pane %s and replacement pane %s are absent while artifacts progressed (%v); inspect before reconciling", oldBlockID, newBlockID, err))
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
		return enterRexSettlingAbsentFromMutated(req, rexBackend, journal, disposition, stopPlan, stopTargets, r)
	}

	// NewResource is still present somewhere on the server.
	if !hasWin || !win.holdsExactly(candBlocks) {
		r.refuse("seat_leaf_moved", fmt.Sprintf("replacement rex pane %s moved outside bound tab %s or sibling inventory drifted", newBlockID, windowID))
		return r
	}

	// Crash after Phase: "mutated" BEFORE SeatNonce ticket was written (Contract Section 6):
	// NEVER write a late ticket after OS lease release!
	if !ticketForSeatNonce {
		panes, pErr := rexBackend.paneProcesses(req.Context, inv.Instance, win.Session, []string{newBlockID})
		if pErr != nil {
			r.refuse("seat_replace_partial", fmt.Sprintf("cannot inspect replacement rex pane %s (no seat ticket written): %v", newBlockID, pErr))
			return r
		}
		if req.AbandonFailed && panes[newBlockID].exited {
			if err := verifySettlingAbsentArtifactsAdmissible(req.Root, op, req.AbandonFailed); err != nil {
				r.refuse("seat_replace_progressed_evidence", err.Error())
				return r
			}
			if !verifyRemoveTicketHoldersStale(op.PriorTicket, op.Handle, req.Stop, &r) {
				return r
			}
			stopPlan, stopTargets, ok := preflightTargetVacancyOrStop(req, op.Baseline, op.Handle, op.NewResource, op.PriorTicket, &r)
			if !ok {
				return r
			}
			if req.DryRun {
				state, lErr := inspectLeaseLocked(req.Root)
				if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
					r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
					return r
				}
				r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_abandon_failed", "would_abandon_failed", 0, false
				return r
			}
			return enterRexSettlingAbsentFromMutated(req, rexBackend, journal, SeatSettlementAbandon, stopPlan, stopTargets, r)
		}
		r.refuse("seat_replace_partial",
			fmt.Sprintf("rex created replacement pane %s before the replacement ticket was written; close pane %s and rerun amq launch seat replace --session %s --handle %s to settle absent",
				newBlockID, newBlockID, req.Session, op.Handle))
		return r
	}

	// Ticket for SeatNonce IS on disk and newBlockID is in the bound tab.
	panes, pErr := rexBackend.paneProcesses(req.Context, inv.Instance, win.Session, []string{newBlockID})
	if pErr != nil {
		r.refuse("seat_replace_unfinished", fmt.Sprintf("cannot inspect replacement rex pane %s: %v", newBlockID, pErr))
		return r
	}
	pane := panes[newBlockID]
	if !pane.exited {
		if req.AbandonFailed {
			r.refuse("seat_live_or_unverified", fmt.Sprintf("replacement rex pane %s is still live; exit it before running --abandon-failed", newBlockID))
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
		return finishRexSeatReplacement(req, rexBackend, journal, windowID, win.Session, inv.Instance, newBlockID, pendingConv, r)
	}

	// newBlockID exited inside bound tab.
	if executionProviderExitedProven(curTicket) {
		if req.AbandonFailed {
			r.refuse("seat_replace_progressed_evidence", "replacement already acknowledged its new conversation; rerun without --abandon-failed to finalize")
			return r
		}
		if req.DryRun {
			r.refuse("seat_replace_exited_after_ack", "replacement acknowledged its new conversation and then exited; rerun apply to publish updated binding and clear journal")
			return r
		}
		pendingConv, convErr := replacementConversation(req, "", op.SeatNonce)
		if convErr != nil {
			r.refuse("conversation_unreadable", convErr.Error())
			return r
		}
		return publishRexSeatReplacement(req, rexBackend, journal, windowID, inv.Instance, newBlockID, pendingConv, true, r)
	}

	// newBlockID exited before acknowledgement.
	if !req.AbandonFailed {
		r.refuse("seat_replace_exited_unconfirmed",
			fmt.Sprintf("replacement rex pane %s exited before acknowledgement (ticket=%s); inspect pane %s and run amq launch seat replace --session %s --handle %s --abandon-failed if unprogressed",
				newBlockID, curTicket.State, newBlockID, req.Session, op.Handle))
		return r
	}
	if err := verifySettlingAbsentArtifactsAdmissible(req.Root, op, req.AbandonFailed); err != nil {
		r.refuse("seat_replace_progressed_evidence", fmt.Sprintf("cannot abandon progressed replacement for %s: %v", op.Handle, err))
		return r
	}
	if !verifyRemoveTicketHoldersStale(&curTicket, op.Handle, req.Stop, &r) {
		return r
	}
	stopPlan, stopTargets, ok := preflightTargetVacancyOrStop(req, op.Baseline, op.Handle, op.NewResource, op.PriorTicket, &r)
	if !ok {
		return r
	}
	if req.DryRun {
		state, lErr := inspectLeaseLocked(req.Root)
		if lErr != nil || (state.State != LeaseStale && state.State != LeaseMissing) {
			r.refuse("lease_unavailable", "inspect the current launch lease before retrying")
			return r
		}
		r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_abandon_failed", "would_abandon_failed", 0, false
		return r
	}
	return enterRexSettlingAbsentFromMutated(req, rexBackend, journal, SeatSettlementAbandon, stopPlan, stopTargets, r)
}

func rollbackRexIntentUnderLease(req SeatReplaceRequest, rexBackend *RexBackend, journal LaunchJournal, windowID string, boundBlocks, siblingBlocks []string, oldBlockID string, r SeatReplaceResult) SeatReplaceResult {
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
	inv, _, ctxErr := verifyRexSeatContext(req.Context, rexBackend, op.Baseline)
	if ctxErr != nil {
		r.refuse("layout_changed", ctxErr.Error())
		return r
	}
	if !op.rexReplaceHadNoEffect(inv, windowID, boundBlocks, siblingBlocks, oldBlockID) {
		r.refuse("seat_replace_unfinished", "rex tab state changed before clean rollback; rerun to inspect")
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
	r.refuse("seat_op_aborted_clean", "previous rex seat replace attempt made no backend mutation and snapshots were restored cleanly; rerun amq launch seat replace")
	return r
}

func enterRexSettlingAbsentFromMutated(req SeatReplaceRequest, rexBackend *RexBackend, journal LaunchJournal, disposition string, stopPlan StopSeatPlan, stopTargets []LayoutCloseTarget, r SeatReplaceResult) SeatReplaceResult {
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
	settlingOp.OldStillOpen = false
	settlingOp.Settlement = settlement
	settling.SeatOp = &settlingOp
	if err := WriteJournal(req.Root, lease, settling); err != nil {
		r.refuse("journal_write_failed", err.Error())
		return r
	}
	if err := callCrashHook(req.CrashHook, "seat_rex_settling_written"); err != nil {
		r.refuse("crash_injected", err.Error())
		return r
	}
	return applyRexSettlingAbsentSteps(req, rexBackend, lease, settling, r)
}

func resumeRexSettlingAbsentSeatOp(req SeatReplaceRequest, journal LaunchJournal, r SeatReplaceResult) SeatReplaceResult {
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

	rexBackend, err := resolveRexSeatBackend(req.Backends)
	if err != nil {
		r.refuse("backend_unsupported", err.Error())
		return r
	}
	inv, windowID, ctxErr := verifyRexSeatContext(req.Context, rexBackend, op.Baseline)
	if ctxErr != nil {
		r.refuse("backend_unverified", ctxErr.Error())
		return r
	}
	targetBlockID, ok := parseRexBlockResource(targetRes)
	if !ok {
		r.refuse("invalid_bound_resource", fmt.Sprintf("invalid rex resource %q in settlement journal", targetRes))
		return r
	}
	siblingBlocks, err := rexSiblingBlocks(op.Baseline, op.Handle)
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

	win, hasWin := journal.SeatOp.rexWindow(inv, windowID)
	var stopPlan StopSeatPlan
	var stopTargets []LayoutCloseTarget
	expectedWithTarget := append(slices.Clone(siblingBlocks), targetBlockID)
	if inv.live([]string{targetBlockID}) > 0 {
		if !hasWin || !win.holdsExactly(expectedWithTarget) {
			r.refuse("seat_leaf_moved", fmt.Sprintf("rex pane %s is outside bound tab %s or sibling inventory drifted", targetBlockID, windowID))
			return r
		}
		if _, ok := verifyRexTargetPaneVacant(req.Context, rexBackend, op.Baseline, inv.Instance, win.Session, targetBlockID, op.Handle, op.PriorTicket, req.Stop, &r); !ok {
			return r
		}
	} else if !settlement.BindingAbsent {
		if !hasWin || !win.holdsExactly(siblingBlocks) {
			r.refuse("layout_unverified", fmt.Sprintf("surviving siblings in rex tab %s do not match baseline", windowID))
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
	stopPlan, stopTargets, ok = preflightTargetVacancyOrStop(req, op.Baseline, op.Handle, targetRes, op.PriorTicket, &r)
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
	return applyRexSettlingAbsentSteps(req, rexBackend, lease, liveJournal, r)
}

func applyRexSettlingAbsentSteps(req SeatReplaceRequest, rexBackend *RexBackend, lease *Lease, journal LaunchJournal, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	settlement := op.Settlement
	targetRes := settlingTargetResource(op)
	targetBlockID, _ := parseRexBlockResource(targetRes)

	inv, windowID, ctxErr := verifyRexSeatContext(req.Context, rexBackend, op.Baseline)
	if ctxErr != nil {
		r.refuse("layout_changed", ctxErr.Error())
		return r
	}
	siblingBlocks, err := rexSiblingBlocks(op.Baseline, op.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	expectedWithTarget := append(slices.Clone(siblingBlocks), targetBlockID)
	if inv.live([]string{targetBlockID}) > 0 {
		win, hasWin := journal.SeatOp.rexWindow(inv, windowID)
		if !hasWin || !win.holdsExactly(expectedWithTarget) {
			r.refuse("seat_leaf_moved", fmt.Sprintf("rex pane %s is outside bound tab %s", targetBlockID, windowID))
			return r
		}
		if closeErr := rexBackend.closeVacantPane(req.Context, inv.Instance, win.Session, windowID, rexSharesTab(journal.SeatOp.Baseline), expectedWithTarget, targetBlockID, false); closeErr != nil {
			if unchanged, ok := errors.AsType[*rexNoChangeError](closeErr); ok {
				r.refuse("seat_state_changed", unchanged.Error())
				return r
			}
			r.refuse("seat_close_failed", closeErr.Error())
			return r
		}
	}
	// Confirm global absence of targetBlockID (and OldResource if distinct).
	inv2, _, ctxErr2 := verifyRexSeatContext(req.Context, rexBackend, op.Baseline)
	if ctxErr2 != nil {
		r.refuse("seat_close_unconfirmed", ctxErr2.Error())
		return r
	}
	if inv2.live([]string{targetBlockID}) > 0 {
		r.refuse("seat_close_unconfirmed", fmt.Sprintf("rex pane %s is not confirmed globally absent", targetBlockID))
		return r
	}
	if op.NewResource != "" && op.OldResource != "" && op.OldResource != op.NewResource {
		if oldBlockID, ok := parseRexBlockResource(op.OldResource); ok && inv2.live([]string{oldBlockID}) > 0 {
			r.refuse("seat_close_unconfirmed", fmt.Sprintf("old rex pane %s is not confirmed globally absent", oldBlockID))
			return r
		}
	}
	// Revalidate the bound tab and exact surviving sibling set before mutating
	// any durable artifact (conversation, ticket, or binding).
	if !settlement.BindingAbsent {
		if win2, hasWin2 := journal.SeatOp.rexWindow(inv2, windowID); !hasWin2 || !win2.holdsExactly(siblingBlocks) {
			r.refuse("layout_changed", fmt.Sprintf("surviving siblings in rex tab %s changed before settlement commit", windowID))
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
		fmt.Sprintf("absent rex seat %s was settled cleanly and binding was updated; run amq launch to recreate or remove it from .amq/launch.json", op.Handle))
	return r
}

// removeRexSeat executes declaration-first `amq launch seat remove` on Rex.
func removeRexSeat(req SeatRemoveRequest, binding BindingRecord, r SeatReplaceResult) SeatReplaceResult {
	rexBackend, err := resolveRexSeatBackend(req.Backends)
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

	oldBlockID, ok := parseRexBlockResource(targetRes.OpaqueID)
	if !ok {
		r.refuse("invalid_bound_resource", fmt.Sprintf("bound resource %q for %s is not a rex pane", targetRes.OpaqueID, req.Handle))
		return r
	}
	inv, windowID, ctxErr := verifyRexSeatContext(req.Context, rexBackend, binding)
	if ctxErr != nil {
		r.refuse("layout_unverified", ctxErr.Error())
		return r
	}
	boundBlocks, err := rexBoundBlocks(binding)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	siblingBlocks, err := rexSiblingBlocks(binding, req.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}

	win, hasWin := inv.layoutWindow(windowID, binding)
	panePresent := false
	restored := false
	switch {
	case hasWin && win.holdsExactly(boundBlocks):
		panePresent = true
		restored, ok = verifyRexTargetPaneVacant(req.Context, rexBackend, binding, inv.Instance, win.Session, oldBlockID, req.Handle, priorTicketPtr, req.Stop, &r)
		if !ok {
			return r
		}
	case inv.live([]string{oldBlockID}) > 0:
		r.refuse("seat_leaf_moved", fmt.Sprintf("rex pane %s for %s moved outside bound tab %s", oldBlockID, req.Handle, windowID))
		return r
	case hasWin && win.holdsExactly(siblingBlocks):
		panePresent = false
	default:
		r.refuse("layout_unverified", fmt.Sprintf("bound rex tab %s pane inventory differs from binding", windowID))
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
	inv, windowID, ctxErr = verifyRexSeatContext(req.Context, rexBackend, binding)
	if ctxErr != nil {
		r.refuse("layout_changed", ctxErr.Error())
		return r
	}
	win, hasWin = inv.layoutWindow(windowID, binding)
	if panePresent {
		if !hasWin || !win.holdsExactly(boundBlocks) {
			r.refuse("layout_changed", fmt.Sprintf("bound rex tab %s changed before seat removal", windowID))
			return r
		}
		restored, ok = verifyRexTargetPaneVacant(req.Context, rexBackend, binding, inv.Instance, win.Session, oldBlockID, req.Handle, priorTicketPtr, req.Stop, &r)
		if !ok {
			return r
		}
	} else {
		if inv.live([]string{oldBlockID}) > 0 || !hasWin || !win.holdsExactly(siblingBlocks) {
			r.refuse("layout_changed", fmt.Sprintf("bound rex tab %s changed before seat removal", windowID))
			return r
		}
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

	if panePresent {
		if err := WriteJournal(req.Root, lease, journal); err != nil {
			r.refuse("journal_write_failed", err.Error())
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_remove_intent_written"); err != nil {
			r.refuse("crash_injected", err.Error())
			return r
		}
		journal.SeatOp.Dispatched = true
		if err := WriteJournal(req.Root, lease, journal); err != nil {
			r.refuse("journal_write_failed", err.Error())
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_remove_dispatched"); err != nil {
			r.refuse("crash_injected", err.Error())
			return r
		}
		if closeErr := rexBackend.closeVacantPane(req.Context, inv.Instance, win.Session, windowID, rexSharesTab(binding), boundBlocks, oldBlockID, restored); closeErr != nil {
			if unchanged, ok := errors.AsType[*rexNoChangeError](closeErr); ok {
				if clearErr := ClearJournal(req.Root, lease, journal); clearErr != nil {
					r.refuse("journal_clear_failed", clearErr.Error())
					return r
				}
				r.refuse("seat_state_changed", unchanged.Error())
				return r
			}
			r.refuse("seat_remove_unfinished", fmt.Sprintf("rex did not confirm closing pane %s: %v; rerun amq launch seat remove --session %s --handle %s --dry-run", oldBlockID, closeErr, req.Session, req.Handle))
			return r
		}
		inv2, _, ctxErr2 := verifyRexSeatContext(req.Context, rexBackend, binding)
		if ctxErr2 != nil {
			r.refuse("seat_remove_unfinished", fmt.Sprintf("could not verify rex tab after closing pane %s: %v", oldBlockID, ctxErr2))
			return r
		}
		if inv2.live([]string{oldBlockID}) > 0 {
			r.refuse("seat_leaf_moved", fmt.Sprintf("rex pane %s still exists outside bound tab after close", oldBlockID))
			return r
		}
		if win2, ok2 := inv2.layoutWindow(windowID, binding); !ok2 || !win2.holdsExactly(siblingBlocks) {
			r.refuse("seat_remove_unfinished", fmt.Sprintf("rex tab %s surviving sibling inventory could not be confirmed after close", windowID))
			return r
		}
		if err := callCrashHook(req.CrashHook, "seat_remove_pane_closed"); err != nil {
			r.refuse("crash_injected", err.Error())
			return r
		}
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

	// Revalidate declaration-first and target vacancy right before publishing
	// (including when --stop retired an earlier wake before pane close) so any
	// newly arrived wake or redeclaration preserves the mutated journal for retry.
	if reason, dErr := verifyHandleUndeclared(req.LoadConfig, req.Handle); dErr != nil {
		r.refuse(reason, dErr.Error())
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

func verifyRemovePostCloseVacant(req SeatRemoveRequest, baseline BindingRecord, resource string, priorTicket *ExecutionTicket, r *SeatReplaceResult) bool {
	if req.CheckTargetVacant != nil {
		if reason, rtErr := req.CheckTargetVacant(req.Root, req.Handle); rtErr != nil {
			if reason == "" {
				reason = "wake_active_or_unverified"
			}
			switch reason {
			case "wake_active_or_unverified", "wake_changed":
				r.Target.WakeState = "still_active"
			case "seat_live_or_unverified":
				r.Target.StopState = "still_running"
			}
			r.refuse(reason, rtErr.Error())
			return false
		}
	}
	if req.CheckSeatRuntime != nil && priorTicket != nil {
		if _, rtErr := req.CheckSeatRuntime(*priorTicket, SeatExited); rtErr != nil {
			r.Target.WakeState = "still_active"
			r.refuse("wake_active_or_unverified", rtErr.Error())
			return false
		}
	}
	if req.Stop && req.PlanStopSeats != nil {
		stopTargets := []LayoutCloseTarget{{Handle: req.Handle, Resource: resource, Outcome: "not_attempted"}}
		stopWait := req.Wait
		if stopWait == 0 {
			stopWait = DefaultCloseStopWait
		}
		_, _, stopReason, err := req.PlanStopSeats(StopSeatsRequest{
			Root: req.Root, Binding: baseline, Targets: stopTargets, DryRun: true, Wait: stopWait,
		})
		if err != nil {
			if stopReason == "" {
				stopReason = "wake_changed"
			}
			r.Target.WakeState = "still_active"
			r.refuse(stopReason, err.Error())
			return false
		}
		if ws := stopTargets[0].WakeState; ws != "" && ws != "none" {
			r.Target.WakeState = ws
			r.refuse("wake_changed", fmt.Sprintf("a new wake (%s) appeared for %s after pane close; rerun amq launch seat remove", ws, req.Handle))
			return false
		}
	}
	return true
}

func recoverRemoveRexSeatOp(req SeatRemoveRequest, journal LaunchJournal, curBinding, cand BindingRecord, isPublished bool, r SeatReplaceResult) SeatReplaceResult {
	op := journal.SeatOp
	rexBackend, err := resolveRexSeatBackend(req.Backends)
	if err != nil {
		r.refuse("backend_unverified", err.Error())
		return r
	}
	oldBlockID, ok := parseRexBlockResource(op.OldResource)
	if !ok {
		r.refuse("invalid_bound_resource", fmt.Sprintf("invalid old resource %q in rex seat remove journal", op.OldResource))
		return r
	}
	inv, windowID, ctxErr := verifyRexSeatContext(req.Context, rexBackend, op.Baseline)
	if ctxErr != nil {
		r.refuse("layout_unverified", ctxErr.Error())
		return r
	}
	boundBlocks, err := rexBoundBlocks(op.Baseline)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	siblingBlocks, err := rexSiblingBlocks(op.Baseline, op.Handle)
	if err != nil {
		r.refuse("invalid_bound_resource", err.Error())
		return r
	}
	win, hasWin := journal.SeatOp.rexWindow(inv, windowID)

	// Row 1: Crash after WriteBinding published CandidateBinding and before ClearJournal.
	if isPublished {
		if inv.live([]string{oldBlockID}) > 0 {
			r.refuse("seat_leaf_moved", fmt.Sprintf("removed rex pane %s still exists on server", oldBlockID))
			return r
		}
		if !hasWin || !win.holdsExactly(siblingBlocks) {
			r.refuse("layout_unverified", fmt.Sprintf("surviving siblings in rex tab %s do not match published binding", windowID))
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
		return finalizeRemoveRexSeatUnderLease(req, rexBackend, journal, *op.CandidateBinding, windowID, siblingBlocks, oldBlockID, true, nil, nil, r)
	}

	// Row 3: Crash after Phase: "intent".
	if op.Phase == SeatOpPhaseIntent {
		if hasWin && win.holdsExactly(boundBlocks) {
			if _, ok := verifyRexTargetPaneVacant(req.Context, rexBackend, op.Baseline, inv.Instance, win.Session, oldBlockID, op.Handle, op.PriorTicket, req.Stop, &r); !ok {
				return r
			}
			if err := verifyTicketMatchesPreflight(req.Root, op.Handle, op.PriorTicket); err != nil {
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
			return rollbackRemoveRexIntentUnderLease(req, rexBackend, journal, windowID, boundBlocks, oldBlockID, r)
		}
		if inv.live([]string{oldBlockID}) > 0 {
			r.refuse("seat_leaf_moved", fmt.Sprintf("rex pane %s moved outside bound tab %s", oldBlockID, windowID))
			return r
		}
		if !hasWin || !win.holdsExactly(siblingBlocks) {
			r.refuse("layout_unverified", fmt.Sprintf("surviving siblings in rex tab %s do not match baseline", windowID))
			return r
		}
		if !op.Dispatched {
			r.refuse("seat_remove_unfinished", fmt.Sprintf("rex pane %s vanished before seat remove dispatched; inspect state before retrying", oldBlockID))
			return r
		}
		// block.close was dispatched and succeeded before Phase: "mutated" was written.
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
				r.Target.Ticket = "would_remove"
			}
			r.Outcome, r.Reason, r.ExitCode, r.ActionRequired = "would_finish_remove", "would_finish_remove", 0, false
			return r
		}
		return finalizeRemoveRexSeatUnderLease(req, rexBackend, journal, cand, windowID, siblingBlocks, oldBlockID, false, stopPlan, stopTargets, r)
	}

	// Row 7: Crash after Phase: "mutated" (OldResource globally absent, binding still Baseline).
	if inv.live([]string{oldBlockID}) > 0 {
		r.refuse("seat_leaf_moved", fmt.Sprintf("rex pane %s still exists on server", oldBlockID))
		return r
	}
	if !hasWin || !win.holdsExactly(siblingBlocks) {
		r.refuse("layout_unverified", fmt.Sprintf("surviving siblings in rex tab %s do not match baseline", windowID))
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
	return finalizeRemoveRexSeatUnderLease(req, rexBackend, journal, *op.CandidateBinding, windowID, siblingBlocks, oldBlockID, false, stopPlan, stopTargets, r)
}

func rollbackRemoveRexIntentUnderLease(req SeatRemoveRequest, rexBackend *RexBackend, journal LaunchJournal, windowID string, boundBlocks []string, oldBlockID string, r SeatReplaceResult) SeatReplaceResult {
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
	liveBinding, bErr := LoadBinding(req.Root)
	if bErr != nil || !reflect.DeepEqual(liveBinding, op.Baseline) {
		r.refuse("binding_changed", "binding changed before seat remove rollback")
		return r
	}
	if req.Generation != "" && req.Generation != liveBinding.EffectiveGeneration() {
		r.refuse("generation_mismatch", "preview the current generation before rolling back")
		return r
	}
	inv, _, ctxErr := verifyRexSeatContext(req.Context, rexBackend, op.Baseline)
	if ctxErr != nil {
		r.refuse("layout_changed", ctxErr.Error())
		return r
	}
	win, hasWin := journal.SeatOp.rexWindow(inv, windowID)
	if !hasWin || !win.holdsExactly(boundBlocks) {
		r.refuse("seat_remove_unfinished", "rex tab state changed before clean rollback; rerun to inspect")
		return r
	}
	if _, ok := verifyRexTargetPaneVacant(req.Context, rexBackend, op.Baseline, inv.Instance, win.Session, oldBlockID, op.Handle, op.PriorTicket, req.Stop, &r); !ok {
		return r
	}
	if err := verifyTicketMatchesPreflight(req.Root, op.Handle, op.PriorTicket); err != nil {
		r.refuse("seat_rollback_conflict", err.Error())
		return r
	}
	if err := ClearJournal(req.Root, lease, liveJournal); err != nil {
		r.refuse("journal_clear_failed", err.Error())
		return r
	}
	r.refuse("seat_op_aborted_clean", "previous rex seat remove attempt made no backend mutation and the journal was cleared cleanly; rerun amq launch seat remove")
	return r
}

func finalizeRemoveRexSeatUnderLease(req SeatRemoveRequest, rexBackend *RexBackend, journal LaunchJournal, cand BindingRecord, windowID string, siblingBlocks []string, oldBlockID string, expectPublished bool, stopPlan StopSeatPlan, stopTargets []LayoutCloseTarget, r SeatReplaceResult) SeatReplaceResult {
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
	inv, _, ctxErr := verifyRexSeatContext(req.Context, rexBackend, op.Baseline)
	if ctxErr != nil {
		r.refuse("layout_changed", ctxErr.Error())
		return r
	}
	if inv.live([]string{oldBlockID}) > 0 {
		r.refuse("seat_leaf_moved", fmt.Sprintf("rex pane %s still exists on server", oldBlockID))
		return r
	}
	win, hasWin := journal.SeatOp.rexWindow(inv, windowID)
	if !hasWin || !win.holdsExactly(siblingBlocks) {
		r.refuse("layout_changed", fmt.Sprintf("surviving siblings in rex tab %s changed before finalization", windowID))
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
	if op.Phase == SeatOpPhaseIntent {
		journal.Phase = JournalCreated
		journal.SeatOp.Phase = SeatOpPhaseMutated
		journal.SeatOp.CandidateBinding = &cand
		if err := WriteJournal(req.Root, lease, journal); err != nil {
			r.refuse("journal_write_failed", err.Error())
			return r
		}
	}
	return commitRemoveSeatUnderLease(req, lease, journal, cand, op.PriorTicket, r)
}
