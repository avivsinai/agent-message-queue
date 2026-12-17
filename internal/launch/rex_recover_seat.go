package launch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// rexIdleShellLua defines idle_login_shell(p), the one rule for a pane that
// runs a login shell at its prompt, which is what every pane is after a server
// restart: no last_exit, a child, a foreground process whose argv0 starts
// with "-", and ancestors that are exactly the child. A program started at
// that prompt becomes the foreground and puts the shell into ancestors. A
// background job started from the shell and text typed at its prompt but not
// entered are not seen. restored_pane_free(p) is the rule for a restored pane:
// idle at its prompt, or its shell exited (last_exit and no process).
const rexIdleShellLua = `local function idle_login_shell(p)
  if p.last_exit ~= nil or type(p.child) ~= "table" or type(p.child.pid) ~= "number" then return false end
  local fg, anc = p.foreground, p.ancestors
  if type(fg) ~= "table" or type(fg.argv0) ~= "string" or fg.argv0:sub(1, 1) ~= "-" then return false end
  if type(anc) ~= "table" or #anc ~= 1 or type(anc[1]) ~= "table" or anc[1].pid ~= p.child.pid then return false end
  return true
end
local function restored_pane_free(p)
  if idle_login_shell(p) then return true end
  return type(p.last_exit) == "table" and p.child == nil and p.foreground == nil
end
`

// rexProcessScript reads, on one connection, the server generation and for
// each named pane whether its program exited, whether it is a login shell at
// its prompt, and the processes it reports. A pane whose program exited
// reports last_exit and no child or foreground; a running one reports its
// child process. An answer of any other shape is an error, never a reading.
const rexProcessScript = rexIdleShellLua + `local a = rex.args
local st, err = rex.call("server.status")
if not st then return {error = "server.status: " .. tostring(err)} end
local attached, err = rex.call("session.attach", {session_id = a.session})
if not attached then return {instance_id = st.instance_id, error = "session.attach: " .. tostring(err)} end
local panes = {}
for _, id in ipairs(a.blocks) do
  local p, err = rex.call("com.superlogical.terminal.process", {session_id = a.session, block_id = id})
  if not p then return {instance_id = st.instance_id, error = "com.superlogical.terminal.process: " .. tostring(err)} end
  if type(p) ~= "table" then return {instance_id = st.instance_id, error = "com.superlogical.terminal.process: the answer for " .. id .. " is not a table"} end
  local row = {block_id = id, exited = false, idle = false, pids = {}}
  if p.last_exit ~= nil then
    if type(p.last_exit) ~= "table" then return {instance_id = st.instance_id, error = "com.superlogical.terminal.process: last_exit of " .. id .. " is not a table"} end
    if p.child ~= nil or p.foreground ~= nil then return {instance_id = st.instance_id, error = "com.superlogical.terminal.process: " .. id .. " reports last_exit and a running process"} end
    row.exited = true
  else
    if type(p.child) ~= "table" or type(p.child.pid) ~= "number" then return {instance_id = st.instance_id, error = "com.superlogical.terminal.process: running pane " .. id .. " reports no child process"} end
    row.child_pid = p.child.pid
    row.idle = idle_login_shell(p)
    row.pids[#row.pids + 1] = p.child.pid
    if type(p.foreground) == "table" and type(p.foreground.pid) == "number" then row.pids[#row.pids + 1] = p.foreground.pid end
    if type(p.ancestors) == "table" then
      for _, anc in ipairs(p.ancestors) do
        if type(anc) == "table" and type(anc.pid) == "number" then row.pids[#row.pids + 1] = anc.pid end
      end
    end
  end
  panes[#panes + 1] = row
end
return {instance_id = st.instance_id, panes = panes}
`

// rexReplaceScript replaces one pane with a new pane that runs the seat's
// command, on one connection, so every check holds at the change: the server
// generation, a tab that holds exactly the bound panes (a.shared allows panes
// of the user beside them), and the old pane's state. A pane of the current generation must have an exited program, which
// reports last_exit and no child or foreground; between that check and the
// close nothing can start a program in it, because Rex has no call that starts
// a program in an existing pane and a server restart changes the generation
// this connection checked. A pane restored by a server restart (a.restored)
// must be a login shell at its prompt or have a shell that exited
// (restored_pane_free); the owner of an idle shell can still type a command
// between the check and the close, which then ends with the pane. A view member the tab check reads that is missing or not a table
// refuses. The new pane splits off the old one; only a split that names
// exactly one pane whose id has the shape parseRexID accepts and is not a
// bound pane closes the old pane, which gives the new one its place. A
// refusal comes before the first change.
const rexReplaceScript = rexIdleShellLua + `local a = rex.args
local st, err = rex.call("server.status")
if not st then return {error = "server.status: " .. tostring(err)} end
local function refuse(kind) return {instance_id = st.instance_id, refused = kind} end
if st.instance_id ~= a.instance then return refuse("generation") end
local attached, err = rex.call("session.attach", {session_id = a.session})
if not attached then return {instance_id = st.instance_id, error = "session.attach: " .. tostring(err)} end
local view = attached.view
if type(view) ~= "table" or type(view.windows) ~= "table" then return refuse("inventory") end
local want, bound, left, found = {}, {}, 0, false
for _, id in ipairs(a.blocks) do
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
local p, err = rex.call("com.superlogical.terminal.process", {session_id = a.session, block_id = a.old})
if not p then return {instance_id = st.instance_id, error = "com.superlogical.terminal.process: " .. tostring(err)} end
if type(p) ~= "table" then return refuse("process") end
if a.restored then
  if not restored_pane_free(p) then return refuse("running") end
else
  if p.last_exit == nil then return refuse("running") end
  if type(p.last_exit) ~= "table" or p.child ~= nil or p.foreground ~= nil then return refuse("process") end
end
local split, err = rex.call("session.new_split", a.split)
if not split then return {instance_id = st.instance_id, error = "session.new_split: " .. tostring(err)} end
if type(split) ~= "table" or type(split.block_ids) ~= "table" or #split.block_ids ~= 1 then
  return {instance_id = st.instance_id, split = split, error = "session.new_split: the answer does not name exactly one pane"}
end
-- The shape parseRexID accepts: "block:" and a UUID in either case.
local h4 = "%x%x%x%x"
local made = split.block_ids[1]
if type(made) ~= "string" or not made:match("^block:" .. h4 .. h4 .. "%-" .. h4 .. "%-" .. h4 .. "%-" .. h4 .. "%-" .. h4 .. h4 .. h4 .. "$") then
  return {instance_id = st.instance_id, split = split, error = "session.new_split: the answer does not name a pane id"}
end
if bound[string.lower(made)] then
  return {instance_id = st.instance_id, split = split, error = "session.new_split: the answer names bound pane " .. made}
end
local closed, err = rex.call("block.close", {session_id = a.session, block_id = a.old})
if not closed then return {instance_id = st.instance_id, split = split, error = "block.close: " .. tostring(err)} end
return {instance_id = st.instance_id, result = split}
`

// rexSeatIntent journals one seat replacement. Baseline is the binding read
// before it and stays authoritative until the candidate is published. Block is
// the pane being replaced.
type rexSeatIntent struct {
	Handle   string        `json:"handle"`
	Block    string        `json:"block"`
	Baseline BindingRecord `json:"baseline"`
	// OldOpen records that Rex made the candidate pane but did not confirm
	// that it closed the old one.
	OldOpen bool `json:"old_open,omitempty"`
}

func (intent rexSeatIntent) validate(j LaunchJournal) error {
	base := intent.Baseline
	if j.Phase != JournalIntent || j.JoinBinding != nil || j.Binding != nil || j.Backend != LauncherRex ||
		base.Backend != j.Backend || base.HostIdentity != j.HostIdentity || base.InstanceIdentity != j.InstanceIdentity ||
		base.Profile != j.Profile || base.LaunchNonce == j.LaunchNonce || !reflect.DeepEqual(base.CallerContext, j.CallerContext) ||
		!j.Plan.RecoverExitedSeats || !slices.ContainsFunc(j.Plan.Agents, func(a AgentPlan) bool { return a.Handle == intent.Handle }) {
		return errors.New("invalid Rex seat recovery intent")
	}
	if err := base.Validate(); err != nil {
		return err
	}
	if _, nonce, err := parseRexWindowResource(base); err != nil || nonce != base.LaunchNonce {
		return errors.New("invalid Rex layout generation in seat intent")
	}
	index, old, err := rexSeatIndex(base, intent.Handle)
	if err != nil {
		return err
	}
	if old != intent.Block {
		return errors.New("rex seat intent names a pane its baseline does not bind")
	}
	if j.CandidateBinding == nil {
		if intent.OldOpen {
			return errors.New("rex seat intent without a candidate pane cannot leave the old pane open")
		}
		return nil
	}
	candidate := *j.CandidateBinding
	if err := candidate.Validate(); err != nil {
		return err
	}
	bound, err := rexBoundBlocks(base)
	if err != nil {
		return err
	}
	_, replacement, err := rexSeatIndex(candidate, intent.Handle)
	if err != nil || slices.Contains(bound, replacement) {
		return errors.New("invalid replacement Rex pane")
	}
	expected := base
	expected.Resources.Resources = slices.Clone(base.Resources.Resources)
	expected.Resources.Resources[index].OpaqueID = rexBlockPrefix + replacement
	if !reflect.DeepEqual(expected, candidate) {
		return errors.New("rex seat candidate changes other binding resources")
	}
	return nil
}

func rexSeatIndex(b BindingRecord, handle string) (int, string, error) {
	index := -1
	for i, r := range b.Resources.Resources {
		if r.Agent != handle {
			continue
		}
		if index != -1 {
			return -1, "", fmt.Errorf("multiple Rex panes for %s", handle)
		}
		index = i
	}
	if index < 0 {
		return -1, "", fmt.Errorf("no bound pane for %s", handle)
	}
	id, ok := strings.CutPrefix(b.Resources.Resources[index].OpaqueID, rexBlockPrefix)
	if !ok || !validUUID(id) {
		return -1, "", fmt.Errorf("invalid rex pane identity %q", b.Resources.Resources[index].OpaqueID)
	}
	return index, id, nil
}

// rexRecoveryRemedy names the panes of a binding only after it matches the
// journal's baseline, or its published candidate and the intent is all that
// remains. An unread or differing binding names no current panes.
func (j LaunchJournal) rexRecoveryRemedy(root *fsq.DeliveryRoot) string {
	intent := j.RexSeat
	window, _, _ := parseRexWindowResource(intent.Baseline)
	bound, _ := rexBoundBlocks(intent.Baseline)
	var current BindingRecord
	var loadErr error
	unconfirmed := "no root is available to read the binding"
	if root != nil {
		current, loadErr = LoadBinding(root)
		if loadErr != nil {
			unconfirmed = loadErr.Error()
		} else {
			unconfirmed = "it names other panes"
		}
	}
	if loadErr == nil && j.CandidateBinding != nil && reflect.DeepEqual(current, *j.CandidateBinding) {
		_, id, _ := rexSeatIndex(current, intent.Handle)
		named, _ := rexBoundBlocks(current)
		return fmt.Sprintf("pane %s took the place of pane %s in Rex tab %s for seat %s, and the binding already names panes %s; "+
			"only the saved intent is left. Run amq launch --session %s from %s again to clear it, or inspect it with "+
			"amq cleanup --launch-journal --root %s --dry-run",
			id, intent.Block, window, intent.Handle, strings.Join(named, ", "), shellQuote(j.Session), shellQuote(j.ProjectIdentity), shellQuote(j.RootIdentity))
	}
	target := fmt.Sprintf("Rex tab %s for seat %s: a new pane may have been split off pane %s, and pane %s may have been closed",
		window, intent.Handle, intent.Block, intent.Block)
	if j.CandidateBinding != nil {
		_, id, _ := rexSeatIndex(*j.CandidateBinding, intent.Handle)
		target = fmt.Sprintf("pane %s, which took the place of pane %s in Rex tab %s, for seat %s", id, intent.Block, window, intent.Handle)
		if intent.OldOpen {
			target = fmt.Sprintf("panes %s and %s in Rex tab %s for seat %s: pane %s was made to take the place of pane %s, and pane %s was not confirmed closed",
				id, intent.Block, window, intent.Handle, id, intent.Block, intent.Block)
		}
	}
	if loadErr == nil && reflect.DeepEqual(current, intent.Baseline) {
		return fmt.Sprintf("inspect %s; the binding still names panes %s. Let surviving turns finish before closing those panes. "+
			"Inspect the saved intent with amq cleanup --launch-journal --root %s --dry-run. After resolving the partial recovery, "+
			"repeat without --dry-run to abandon it and run amq launch --session %s from %s",
			target, strings.Join(bound, ", "), shellQuote(j.RootIdentity), shellQuote(j.Session), shellQuote(j.ProjectIdentity))
	}
	return fmt.Sprintf("inspect %s; the binding could not be confirmed (%s); the recovery began from panes %s. "+
		"Inspect the saved intent with amq cleanup --launch-journal --root %s --dry-run",
		target, unconfirmed, strings.Join(bound, ", "), shellQuote(j.RootIdentity))
}

// settleRexIntent answers a launch that finds a Rex seat intent. Only an
// intent whose candidate is already the published binding is complete; it is
// cleared and the seat reads as recovered.
func settleRexIntent(r ReconcileRequest, j LaunchJournal, result ReconcileResult) ReconcileResult {
	result.AggregateCode, result.Outcome, result.Reason, result.Remedy = 6, OutcomeActionRequired, "rex_seat_recovery_unfinished", j.rexRecoveryRemedy(r.Root)
	if err := j.ValidateRequest(r); err != nil {
		result.Evidence = err.Error()
		return result
	}
	if j.CandidateBinding == nil || r.HeldLease != nil {
		return result
	}
	if err := clearPublishedRexIntent(r, j); err != nil {
		result.Evidence = err.Error()
		return result
	}
	result.Backend, result.AggregateCode, result.Outcome, result.Reason, result.Remedy = LauncherRex, 0, OutcomeRecovered, "", ""
	return result
}

func clearPublishedRexIntent(r ReconcileRequest, j LaunchJournal) (returned error) {
	lease, err := acquireLeaseWithPreflight(r.Root, j.LaunchNonce, r.Preflight)
	if err != nil {
		return err
	}
	defer func() { returned = errors.Join(returned, lease.Release()) }()
	if err := lease.LockHandles(j.RexSeat.Handle); err != nil {
		return err
	}
	current, err := LoadJournal(r.Root)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(current, j) {
		return errors.New("saved Rex seat intent changed")
	}
	binding, err := LoadBinding(r.Root)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(binding, *j.CandidateBinding) {
		return errors.New("candidate Rex binding is unpublished")
	}
	backend, ok := r.Backends[LauncherRex].(*RexBackend)
	if !ok {
		return errors.New("bound Rex backend is unavailable")
	}
	if _, err := backend.seatAuthority(r, binding); err != nil {
		return err
	}
	return ClearJournal(r.Root, lease, j)
}

func (b *RexBackend) seatAuthority(r ReconcileRequest, binding BindingRecord) (DetectResult, error) {
	d := b.Detect()
	current := d.hostIdentity()
	// The binding and an explicit request identity are checked independently;
	// a mismatched explicit request is refused even when the binding is local.
	bindingForeign := compareHostIdentity(binding.HostIdentity, current) != identityMatch
	requestForeign := r.HostIdentity != "" && compareHostIdentity(r.HostIdentity, current) != identityMatch
	if !d.Available || bindingForeign || d.InstanceIdentity != binding.InstanceIdentity ||
		d.Profile.Identity() != binding.Profile || requestForeign ||
		binding.Backend != LauncherRex || r.Launcher != "" && r.Launcher != LauncherAuto && r.Launcher != LauncherRex ||
		!reflect.DeepEqual(binding.CallerContext, r.CallerContext) {
		return d, errors.New("rex binding identity changed")
	}
	return d, nil
}

// rexPaneProcess is one pane's program state. A running pane is idle when it
// is a login shell at its prompt; pids are every process it reports.
type rexPaneProcess struct {
	exited, idle bool
	child        int
	pids         []int
}

// paneProcesses reads the program state of blocks of one session on server
// generation instance.
func (b *RexBackend) paneProcesses(ctx context.Context, instance, session string, blocks []string) (map[string]rexPaneProcess, error) {
	ids := make([]string, 0, len(blocks))
	for _, id := range blocks {
		ids = append(ids, "block:"+id)
	}
	raw, err := b.script(ctx, rexProcessScript, map[string]any{"session": "session:" + session, "blocks": ids})
	if err != nil {
		return nil, fmt.Errorf("read rex pane processes: %w", err)
	}
	var parsed struct {
		Error      *string `json:"error"`
		InstanceID *string `json:"instance_id"`
		Panes      rexList[struct {
			BlockID  *string      `json:"block_id"`
			Exited   *bool        `json:"exited"`
			Idle     *bool        `json:"idle"`
			ChildPID *int         `json:"child_pid"`
			PIDs     rexList[int] `json:"pids"`
		}] `json:"panes"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("parse rex pane processes: %w", err)
	}
	if parsed.Error != nil {
		return nil, &rexScriptError{message: *parsed.Error}
	}
	if parsed.InstanceID == nil || strings.ToLower(*parsed.InstanceID) != instance {
		return nil, errors.New("rex server generation changed before the pane read")
	}
	out := make(map[string]rexPaneProcess, len(blocks))
	for _, pane := range parsed.Panes {
		if pane.BlockID == nil || pane.Exited == nil || pane.Idle == nil || pane.PIDs == nil {
			return nil, errors.New("rex pane process read requires block_id, exited, idle and pids")
		}
		id, err := parseRexID(*pane.BlockID, "block")
		if err != nil {
			return nil, err
		}
		if _, dup := out[id]; dup || !slices.Contains(blocks, id) {
			return nil, fmt.Errorf("rex pane process read names pane %s unexpectedly", id)
		}
		process := rexPaneProcess{exited: *pane.Exited, idle: *pane.Idle && !*pane.Exited, pids: pane.PIDs}
		if !process.exited {
			if pane.ChildPID == nil || *pane.ChildPID <= 0 {
				return nil, fmt.Errorf("running rex pane %s reports no child process", id)
			}
			process.child = *pane.ChildPID
		}
		out[id] = process
	}
	if len(out) != len(blocks) {
		return nil, errors.New("rex pane process read is incomplete")
	}
	return out, nil
}

// rexNoChangeError reports a replacement that stopped before its first change.
type rexNoChangeError struct{ reason string }

func (e *rexNoChangeError) Error() string { return e.reason + "; nothing changed" }

// replacePane replaces pane old of the tab window, which holds exactly bound,
// with a new pane that runs block, and returns the new pane. A
// *rexNoChangeError proves the tab unchanged. Any other error leaves the
// outcome unknown; with it, a returned pane is one Rex made in the tab while
// the close of the old pane is unconfirmed.
func (b *RexBackend) replacePane(ctx context.Context, instance, session, window string, shared bool, bound []string, old string, restored bool, block rexLayoutBlock) (string, error) {
	blocks := make([]string, 0, len(bound))
	for _, id := range bound {
		blocks = append(blocks, "block:"+id)
	}
	split := map[string]any{"session_id": "session:" + session, "anchor_id": "block:" + old, "direction": "horizontal",
		"side": "before", "ratio": 0.5, "focus": false, "layout": rexLayoutNode{Block: &block}}
	raw, err := b.script(ctx, rexReplaceScript, map[string]any{"instance": instance, "session": "session:" + session,
		"window": "window:" + window, "shared": shared, "blocks": blocks, "creator": rexTerminalCreator, "old": "block:" + old, "restored": restored, "split": split})
	if err != nil {
		return "", fmt.Errorf("rex pane replacement: %w", err)
	}
	var parsed struct {
		InstanceID *string         `json:"instance_id"`
		Refused    *string         `json:"refused"`
		Error      *string         `json:"error"`
		Split      json.RawMessage `json:"split"`
		Result     json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("parse rex pane replacement: %w", err)
	}
	if parsed.Error != nil {
		message := *parsed.Error
		for _, method := range []string{"server.status:", "session.attach:", "com.superlogical.terminal.process:"} {
			if strings.HasPrefix(message, method) {
				return "", &rexNoChangeError{reason: "rex " + message}
			}
		}
		if strings.HasPrefix(message, "block.close:") && len(parsed.Split) != 0 {
			if id, splitErr := parseRexSplit(parsed.Split); splitErr == nil {
				return id, fmt.Errorf("rex made pane %s; %s", id, message)
			}
		}
		if len(parsed.Split) != 0 {
			return "", fmt.Errorf("rex %s: %s", message, parsed.Split)
		}
		return "", &rexScriptError{message: message}
	}
	if parsed.InstanceID == nil || !validUUID(*parsed.InstanceID) {
		return "", errors.New("rex pane replacement result has no server generation")
	}
	live := strings.ToLower(*parsed.InstanceID)
	if parsed.Refused != nil {
		switch *parsed.Refused {
		case "generation":
			return "", &rexNoChangeError{reason: "rex server generation changed to " + live}
		case "inventory":
			return "", &rexNoChangeError{reason: "the bound tab changed"}
		case "running":
			return "", &rexNoChangeError{reason: "pane " + old + " runs a program"}
		case "process":
			return "", &rexNoChangeError{reason: "pane " + old + " reports its program in an unknown shape"}
		}
		return "", fmt.Errorf("rex pane replacement refused: %s", *parsed.Refused)
	}
	if live != instance {
		return "", fmt.Errorf("rex pane replacement ran on server generation %s, want %s", live, instance)
	}
	return parseRexSplit(parsed.Result)
}

func parseRexSplit(raw json.RawMessage) (string, error) {
	panes, err := parseRexSplitPanes(raw)
	if err != nil {
		return "", err
	}
	if len(panes) != 1 {
		return "", fmt.Errorf("rex session.new_split returned panes %v, want one", panes)
	}
	return panes[0], nil
}

// presentSeatCandidates names the bound seats whose pane reports that its
// program exited. A ticket that exists but does not read is a refusal. When a
// seat's ticket records its Rex exec, a layout that is not exactly its binding
// or a pane read that fails is a refusal, never "nothing to recover". Without
// that evidence (no ticket, or a ticket without a Rex seat) the launch goes on
// as before.
func (b *RexBackend) presentSeatCandidates(r ReconcileRequest, binding BindingRecord) ([]string, error) {
	if !r.Config.RecoverExitedSeats || binding.Backend != LauncherRex {
		return nil, nil
	}
	evidence := ""
	restored := map[string]bool{}
	for _, resource := range binding.Resources.Resources {
		if resource.Agent == "" {
			continue
		}
		t, err := LoadExecutionTicket(r.Root, resource.Agent)
		if errors.Is(err, os.ErrNotExist) {
			if rexRestartedFrom(binding) != "" {
				return nil, seatRefusal(resource.Agent, "no execution ticket for a seat of an adopted layout", nil)
			}
			continue
		}
		if err != nil {
			return nil, seatRefusal(resource.Agent, "cannot read the execution ticket", err)
		}
		if evidence == "" && t.RexSeat != nil && t.RexSeat.Block != "" {
			evidence = resource.Agent
		}
		restored[resource.Agent] = rexRestoredSeat(binding, t)
	}
	unknown := func(reason string, err error) ([]string, error) {
		if evidence == "" {
			return nil, nil
		}
		return nil, seatRefusal(evidence, reason, err)
	}
	ctx, cancel := context.WithTimeout(r.Context, backendCommandTimeout)
	defer cancel()
	inspection, inv, err := b.inspectInventory(ctx, binding)
	if err == nil && inspection.Status != InspectPresent {
		err = errors.New(inspection.Evidence)
	}
	if err != nil {
		return unknown("bound tab differs from the binding", err)
	}
	bound, err := rexBoundBlocks(binding)
	if err != nil {
		return unknown("bound tab differs from the binding", err)
	}
	session, ok := inv.sessionOf(bound[0])
	if !ok {
		return unknown("bound tab differs from the binding", nil)
	}
	panes, err := b.paneProcesses(ctx, inv.Instance, session, bound)
	if err != nil {
		return unknown("cannot inspect the bound panes", err)
	}
	// A seat whose exec ran before the server restart is a candidate whatever
	// its pane runs; its recovery refuses a pane that is not idle.
	var exited []string
	for _, resource := range binding.Resources.Resources {
		if id, ok := strings.CutPrefix(resource.OpaqueID, rexBlockPrefix); ok && resource.Agent != "" &&
			(panes[strings.ToLower(id)].exited || restored[resource.Agent]) {
			exited = append(exited, resource.Agent)
		}
	}
	return exited, nil
}

// rexRestoredSeat reports, from records, that the seat's recorded exec ran on
// the server generation the binding was adopted from, so its pane is the
// login shell Rex restored for it.
func rexRestoredSeat(binding BindingRecord, t ExecutionTicket) bool {
	from := rexRestartedFrom(binding)
	return from != "" && t.RexSeat != nil && t.RexSeat.Block != "" && t.RexSeat.Instance == from &&
		rexInstancePrefix+t.RexSeat.Instance != binding.InstanceIdentity
}

// recoverBoundSeats recovers the exited seats of a present layout bound to
// the selected Rex profile. It answers for the launch whenever a seat exited
// or the panes of a layout with recorded execs cannot be read.
func (b *RexBackend) recoverBoundSeats(in seatRecovery) bool {
	if in.inspection.Status != InspectPresent || !in.request.Config.RecoverExitedSeats ||
		in.binding.Backend != in.selected || in.binding.Profile != in.detect.Profile.Identity() {
		return false
	}
	exited, err := b.presentSeatCandidates(in.request, in.binding)
	if err == nil && len(exited) == 0 {
		return false
	}
	if err == nil {
		err = b.recoverSeats(in.request, in.lease, in.binding.LaunchNonce, exited, in.result)
	}
	if err != nil {
		recordRexSeatRefusal(in.result, err)
		return true
	}
	in.result.Outcome, in.result.AggregateCode, in.result.Backend = OutcomeRecovered, 0, in.selected
	in.result.Reason, in.result.Evidence, in.result.Remedy = "", "", ""
	return true
}

// recordRexSeatRefusal reports the first refusal of a Rex seat recovery.
func recordRexSeatRefusal(result *ReconcileResult, err error) {
	result.Backend, result.Outcome, result.AggregateCode, result.Reason = LauncherRex, OutcomeActionRequired, 6, err.Error()
	refusal, _ := errors.AsType[*seatRecoveryError](err)
	markSeatRefusalRows(result, refusal)
	if refusal != nil && refusal.detail != nil {
		result.Evidence = refusal.detail.Error()
	}
}

// recoverSeats recovers the exited seats one at a time, in declaration order,
// each under its own lease, and stops at the first refusal.
func (b *RexBackend) recoverSeats(r ReconcileRequest, outer *Lease, generation string, exited []string, result *ReconcileResult) error {
	if len(exited) == 0 {
		return nil
	}
	first := exited[0]
	if r.HeldLease != nil {
		return seatRefusal(first, "explicit launch with its own lease required", nil)
	}
	base, err := LoadBinding(r.Root)
	if err != nil {
		return seatRefusal(first, "layout binding changed between recoveries", err)
	}
	var bound, declared, order []string
	for _, resource := range base.Resources.Resources {
		if resource.Agent != "" {
			bound = append(bound, resource.Agent)
		}
	}
	for _, cfg := range r.Config.Agents {
		declared = append(declared, cfg.Handle)
		if slices.Contains(exited, cfg.Handle) {
			order = append(order, cfg.Handle)
		}
	}
	if !sameStringSet(bound, declared) || len(order) != len(exited) {
		return seatRefusal(first, "bound seats differ from the complete resume plan", nil)
	}
	for i := range result.Agents {
		row := &result.Agents[i]
		row.ConversationDisposition, row.Reason = DispositionUnchanged, ""
		if slices.Contains(order, row.Handle) {
			row.ConversationDisposition = DispositionNotAttempted
		}
	}
	if err := outer.Release(); err != nil {
		return seatRefusal(first, "cannot release the launch lease", err)
	}
	for i, handle := range order {
		if err := b.recoverOneSeat(r, handle, generation, result); err != nil {
			for j := range result.Agents {
				if slices.Contains(order[i+1:], result.Agents[j].Handle) {
					result.Agents[j].Reason = fmt.Sprintf("exited; waits for %s to be recovered first", handle)
				}
			}
			if _, ok := errors.AsType[*seatRecoveryError](err); !ok {
				err = seatRefusal(handle, err.Error(), nil)
			}
			return err
		}
	}
	return nil
}

// recoverOneSeat replaces the pane of one exited seat with a new pane in its
// place that resumes the seat's conversation. The journal records the intent
// before the replacement and the candidate binding as soon as Rex names the
// new pane; the binding changes only after the replacement proves itself, and
// the journal is cleared last.
func (b *RexBackend) recoverOneSeat(r ReconcileRequest, handle, generation string, result *ReconcileResult) (returned error) {
	refuse := func(reason string, detail error) error { return seatRefusal(handle, reason, detail) }
	ctx, stop := context.WithTimeout(r.Context, backendCreateTimeout)
	defer stop()
	r.Context = ctx
	nonce, err := generateNonce()
	if err != nil {
		return refuse("cannot allocate recovery generation", err)
	}
	lease, err := acquireLeaseWithPreflight(r.Root, nonce, r.Preflight)
	if err != nil {
		return refuse("launch lease unavailable", err)
	}
	defer func() { returned = errors.Join(returned, lease.Release()) }()
	if err := lease.LockHandles(handle); err != nil {
		return refuse("cannot lock the seat", err)
	}
	if current, exists, err := loadOptionalJournal(r.Root); err != nil || exists {
		if exists {
			result.Remedy = fmt.Sprintf("inspect the %s launch journal for generation %s with amq cleanup --launch-journal --root %s --dry-run",
				current.Backend, current.LaunchNonce, shellQuote(r.Root.Base()))
			if current.RexSeat != nil {
				result.Remedy = current.rexRecoveryRemedy(r.Root)
			}
		}
		return refuse("another launch intent requires inspection", err)
	}
	base, err := LoadBinding(r.Root)
	if err != nil || base.LaunchNonce != generation {
		return refuse("layout binding changed between recoveries", err)
	}
	detect, err := b.seatAuthority(r, base)
	if err != nil {
		return refuse(err.Error(), nil)
	}
	// seatAuthority proved the binding and any explicit request identity match
	// this machine, no journal exists, and the disk binding is unchanged. Heal
	// a legacy host-name binding to the machine identity under the lease before
	// the baseline is frozen, and use the persisted record everywhere below.
	if migrated, err := migrateLegacyBindingToMachine(r.Root, lease, base, detect); err != nil {
		return refuse("cannot migrate the layout binding to the machine identity", err)
	} else {
		base = migrated
	}
	inspection, inv, err := b.inspectInventory(ctx, base)
	if err == nil && inspection.Status != InspectPresent {
		err = errors.New(inspection.Evidence)
	}
	if err != nil {
		return refuse("bound tab differs from the binding", err)
	}
	window, _, err := parseRexWindowResource(base)
	if err != nil {
		return refuse("bound tab differs from the binding", err)
	}
	bound, err := rexBoundBlocks(base)
	if err != nil {
		return refuse("bound tab differs from the binding", err)
	}
	index, old, err := rexSeatIndex(base, handle)
	if err != nil {
		return refuse("no bound pane in the layout", err)
	}
	session, ok := inv.sessionOf(old)
	if !ok {
		return refuse("bound tab differs from the binding", nil)
	}
	target, j, err := rexRecoveryPlan(r, base, detect, handle, old, nonce, result)
	if err != nil {
		return err
	}
	t, err := rexSeatTicket(r, base, target, window, old)
	if err != nil {
		return err
	}
	restored := rexRestoredSeat(base, t)
	var paneIDs []int
	exitedProof := func() error {
		panes, err := b.paneProcesses(ctx, inv.Instance, session, []string{old})
		if err != nil {
			return refuse("cannot inspect bound pane "+old, err)
		}
		// A restored pane is free when its shell is idle at its prompt or has
		// exited; a pane of the current generation only when its program exited.
		if restored && !panes[old].idle && !panes[old].exited || !restored && !panes[old].exited {
			return refuse("pane "+old+" runs a program; launch again", nil)
		}
		paneIDs = panes[old].pids
		if t.State != ExecutionAcknowledged {
			return refuse("previous exec did not acknowledge the saved session", nil)
		}
		if t.RexSeat.Holder == nil {
			return refuse("recorded exec is not proven stale", nil)
		}
		if state, _ := InspectHolder(*t.RexSeat.Holder); state != LeaseStale || slices.Contains(paneIDs, t.RexSeat.Holder.PID) {
			return refuse("recorded exec is not proven stale", nil)
		}
		if !ResumeProven(t.Provider) {
			if t.Provider == CodexProvider {
				result.Remedy = commandLine("", nil, []string{"amq", "launch", "seat", "replace", "--root", r.Root.Base(), "--handle", handle})
			}
			return refuse("runtime conversation evidence unavailable for "+t.Provider, nil)
		}
		if r.CheckSeatRuntime == nil {
			return refuse("wake and runtime identity inspection unavailable", nil)
		}
		if _, err := r.CheckSeatRuntime(t, SeatExited); err != nil {
			return refuse(err.Error(), nil)
		}
		return nil
	}
	if err := exitedProof(); err != nil {
		return err
	}
	amq, err := rexAMQPath(r.AMQPath)
	if err != nil {
		return refuse("cannot resolve the amq executable", err)
	}
	block, err := rexAgentBlock(CreateRequest{Root: r.Root, AMQPath: amq, ProjectRoot: r.ProjectRoot, Session: r.Session}, target.plan)
	if err != nil {
		return refuse("cannot build the replacement command", err)
	}
	replacement, err := plannedExecutionTicket(r, target, r.AMQPath, LauncherRex, base.Profile)
	if err != nil {
		return refuse("cannot build the replacement ticket", err)
	}
	if _, err := b.seatAuthority(r, base); err != nil {
		return refuse(err.Error(), nil)
	}
	if err := exitedProof(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return refuse("recovery ran out of time", err)
	}

	if err := WriteJournal(r.Root, lease, j); err != nil {
		return refuse("cannot record the seat intent", err)
	}
	pending := j
	defer func() {
		if returned != nil && pending.RexSeat != nil {
			result.Remedy = pending.rexRecoveryRemedy(r.Root)
		}
	}()
	newID, replaceErr := b.replacePane(ctx, inv.Instance, session, window, rexSharesTab(base), bound, old, restored, block)
	if replaceErr != nil && newID == "" {
		if unchanged, ok := errors.AsType[*rexNoChangeError](replaceErr); ok {
			if clearErr := ClearJournal(r.Root, lease, j); clearErr != nil {
				return refuse(unchanged.Error(), clearErr)
			}
			pending = LaunchJournal{}
			return refuse(unchanged.Error(), nil)
		}
		return refuse("Rex did not confirm the replacement of pane "+old, replaceErr)
	}
	// A reply that names the new pane is recorded before anything else, also
	// when the old pane's close is unconfirmed.
	candidate := base
	candidate.Resources.Resources = slices.Clone(base.Resources.Resources)
	candidate.Resources.Resources[index].OpaqueID = rexBlockPrefix + newID
	j.CandidateBinding = &candidate
	j.RexSeat.OldOpen = replaceErr != nil
	if err := WriteJournal(r.Root, lease, j); err != nil {
		return refuse("cannot record replacement pane "+newID, errors.Join(replaceErr, err))
	}
	pending = j
	if replaceErr != nil {
		return refuse("Rex made pane "+newID+" but did not confirm closing pane "+old, replaceErr)
	}
	replacement.RexSeat = &rexExecution{Layout: base.LaunchNonce, Window: window, Block: newID, Instance: inv.Instance}
	if err := WriteExecutionTicket(r.Root, lease, replacement); err != nil {
		return refuse("cannot record the replacement ticket", err)
	}
	if replacement, err = LoadExecutionTicket(r.Root, handle); err != nil {
		return refuse("cannot record the replacement ticket", err)
	}
	// The replacement's wrapper waits for this lease before it reads its ticket.
	if err := lease.Release(); err != nil {
		return refuse("cannot release the launch lease", err)
	}

	prove := func(ctx context.Context) (string, error) {
		return b.proveReplacement(ctx, r, replacement, inv.Instance, session)
	}
	timeout, poll := b.healthBudget()
	proveCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var observed string
	for {
		observed, err = prove(proveCtx)
		if err == nil {
			break
		}
		if b.doSleep(proveCtx, poll) != nil || proveCtx.Err() != nil {
			return refuse("replacement in pane "+newID+" is unconfirmed", err)
		}
	}
	publish, err := acquireExecutionLease(r.Root, nonce)
	if err != nil {
		return refuse("launch lease unavailable", err)
	}
	defer func() { returned = errors.Join(returned, publish.Release()) }()
	if err := publish.LockHandles(handle); err != nil {
		return refuse("cannot lock the seat", err)
	}
	if current, err := LoadJournal(r.Root); err != nil || !reflect.DeepEqual(current, j) {
		return refuse("rex seat intent changed before publication", err)
	}
	if current, err := LoadBinding(r.Root); err != nil || !reflect.DeepEqual(current, base) {
		return refuse("rex binding changed before publication", err)
	}
	if record, err := LoadConversation(r.Root, handle); err != nil || !reflect.DeepEqual(record, target.record) {
		return refuse("saved conversation changed before publication", err)
	}
	confirmed, err := prove(ctx)
	if err != nil {
		return refuse("replacement in pane "+newID+" is unconfirmed", err)
	}
	if confirmed != observed {
		return refuse("replacement wake changed before publication", nil)
	}
	if _, err := b.seatAuthority(r, candidate); err != nil {
		return refuse(err.Error(), nil)
	}
	inspection, _, err = b.inspectInventory(ctx, candidate)
	if err == nil && inspection.Status != InspectPresent {
		err = errors.New(inspection.Evidence)
	}
	if err != nil {
		return refuse("bound tab changed during the replacement", err)
	}
	if err := WriteBinding(r.Root, publish, candidate); err != nil {
		return refuse("cannot publish replacement pane "+newID, err)
	}
	setAgentTerminals(result, candidate)
	for i := range result.Agents {
		if row := &result.Agents[i]; row.Handle == handle {
			row.RecoveredPane, row.ResumedID, row.ConversationDisposition, row.Reason = newID, target.record.Identity.ID, DispositionResumed, "recovered"
		}
	}
	if err := ClearJournal(r.Root, publish, j); err != nil {
		return refuse("cannot clear the seat intent", err)
	}
	pending = LaunchJournal{}
	return nil
}

// rexRecoveryPlan rebuilds the authorized resume plan under the recovery
// nonce and returns the seat's part of it with the seat intent.
func rexRecoveryPlan(r ReconcileRequest, base BindingRecord, detect DetectResult, handle, old, nonce string, result *ReconcileResult) (plannedAgent, LaunchJournal, error) {
	var target plannedAgent
	staged := ReconcileResult{}
	agents, err := buildReconcilePlan(r, nonce, &staged)
	if err != nil {
		return target, LaunchJournal{}, seatRefusal(handle, "cannot plan the resume", err)
	}
	plan := Plan{Version: PlanVersion, RecoverExitedSeats: r.Config.RecoverExitedSeats}
	for _, cfg := range r.Config.Agents {
		i := slices.IndexFunc(agents, func(a plannedAgent) bool { return a.plan.Handle == cfg.Handle })
		if i < 0 || agents[i].write {
			if handles := staleConversationHandles(staged.Agents); len(handles) > 0 {
				result.Remedy = noSavedConversationRemedy(handles, r.ProjectRoot, r.Session, LauncherRex)
			}
			return target, LaunchJournal{}, seatRefusal(cfg.Handle, "missing bound pane or saved conversation", nil)
		}
	}
	bound, _ := rexBoundBlocks(base)
	if len(agents) != len(r.Config.Agents) || len(agents) != len(bound) {
		return target, LaunchJournal{}, seatRefusal(handle, "bound seats differ from the complete resume plan", nil)
	}
	for i, a := range agents {
		if _, _, err := rexSeatIndex(base, a.plan.Handle); err != nil {
			return target, LaunchJournal{}, seatRefusal(a.plan.Handle, "no bound pane in the layout", err)
		}
		if i >= len(result.Plan.Agents) || a.plan.ConversationID != result.Plan.Agents[i].ConversationID {
			return target, LaunchJournal{}, seatRefusal(a.plan.Handle, "saved conversation differs from the authorized resume", nil)
		}
		plan.Agents = append(plan.Agents, a.plan)
		if a.plan.Handle == handle {
			target = a
		}
	}
	authorized, err := plan.SemanticDigest()
	if err != nil {
		return target, LaunchJournal{}, seatRefusal(handle, "cannot plan the resume", err)
	}
	if prior, err := result.Plan.SemanticDigest(); err != nil || authorized != prior {
		return target, LaunchJournal{}, seatRefusal(handle, "authorized resume plan changed", err)
	}
	trust, err := r.planTrust(plan)
	if err != nil || trust.current != result.SemanticDigest {
		return target, LaunchJournal{}, seatRefusal(handle, "launch authority changed", err)
	}
	if _, trusted, err := r.TrustStore.loadForDigests(trust.current, trust.exact); err != nil || !trusted {
		return target, LaunchJournal{}, seatRefusal(handle, "launch plan is no longer trusted", err)
	}
	j, err := NewLaunchJournal(r, LauncherRex, detect, plan, authorized, nonce, plannedAgentResults(staged.Agents, agents), plannedConversations(agents), time.Now())
	if err != nil {
		return target, j, seatRefusal(handle, "cannot record the seat intent", err)
	}
	j.RexSeat = &rexSeatIntent{Handle: handle, Block: old, Baseline: base}
	return target, j, nil
}

// rexSeatTicket returns the seat's execution ticket when it records the exec
// of this seat in pane old of the bound layout, with the saved conversation.
func rexSeatTicket(r ReconcileRequest, base BindingRecord, target plannedAgent, window, old string) (ExecutionTicket, error) {
	handle := target.plan.Handle
	missing := seatRefusal(handle, "managed exec evidence for this project and session is missing", nil)
	t, err := LoadExecutionTicket(r.Root, handle)
	if errors.Is(err, os.ErrNotExist) {
		return t, missing
	}
	if err != nil {
		return t, seatRefusal(handle, "cannot read the execution ticket", err)
	}
	if reason, detail := rexStoredSeatRefusal(r, handle, base.Profile, t); reason != "" {
		return t, seatRefusal(handle, reason, detail)
	}
	record, err := LoadConversation(r.Root, handle)
	if err != nil || record.State != CaptureReady || !ticketConversationMatches(t, record) || record.Identity.ID != target.plan.ConversationID || !reflect.DeepEqual(record, target.record) {
		return t, seatRefusal(handle, "saved conversation differs from the authorized resume", nil)
	}
	// The exec ran on the binding's generation, or on the generation an
	// adoption moved the binding from.
	a := t.RexSeat
	if a.Layout != base.LaunchNonce || a.Window != window || a.Block != old ||
		rexInstancePrefix+a.Instance != base.InstanceIdentity && !rexRestoredSeat(base, t) {
		return t, seatRefusal(handle, "pane, generation or server differs from the recorded exec", nil)
	}
	return t, nil
}

// rexStoredSeatRefusal is the shared adoption and recovery boundary: the
// ticket must name this backend, profile, handle, project and session.
// Adoption and recovery both refuse on the same condition.
func rexStoredSeatRefusal(r ReconcileRequest, handle, profile string, t ExecutionTicket) (string, error) {
	project, projectID, err := canonicalDirectory(r.ProjectRoot)
	if err != nil {
		return "cannot resolve the project", err
	}
	session, sessionID, err := canonicalDirectory(r.Root.Base())
	if err != nil {
		return "cannot resolve the session", err
	}
	if t.RexSeat == nil || t.Backend != LauncherRex || t.Profile != profile || t.Handle != handle || project != t.ProjectRoot || projectID != t.ProjectIdentity || session != t.SessionRoot || sessionID != t.SessionIdentity {
		return "managed exec evidence for this project and session is missing", nil
	}
	return "", nil
}

// ticketConversationMatches requires the ticket to name this conversation
// and its provider.
func ticketConversationMatches(ticket ExecutionTicket, record ConversationRecord) bool {
	return ticketNamesConversation(ticket, record) && record.Identity.Provider == ticket.Provider
}

// proveReplacement returns the replacement's wake once the replacement ticket
// is acknowledged by a live holder that runs in the new pane, has left the
// wrapper, and whose provider reports the saved conversation.
func (b *RexBackend) proveReplacement(ctx context.Context, r ReconcileRequest, sent ExecutionTicket, instance, session string) (string, error) {
	block := sent.RexSeat.Block
	panes, err := b.paneProcesses(ctx, instance, session, []string{block})
	if err != nil {
		return "", err
	}
	pane := panes[block]
	if pane.exited {
		return "", fmt.Errorf("replacement pane %s exited", block)
	}
	t, err := LoadExecutionTicket(r.Root, sent.Handle)
	if err != nil {
		return "", err
	}
	if t.State != ExecutionAcknowledged || t.RexSeat == nil || t.RexSeat.Holder == nil {
		return "", errors.New("replacement provider is not acknowledged")
	}
	// The wrapper advances the state, adds its holder, and timestamps Pi dispatch.
	// Everything else must still describe the command that went to this pane.
	seat := *sent.RexSeat
	seat.Holder = t.RexSeat.Holder
	sent.RexSeat = &seat
	sent.State, sent.Reason = t.State, t.Reason
	if t.PiAlias() != "" {
		sent.ProviderProcess, sent.PiDispatchedAt = t.ProviderProcess, t.PiDispatchedAt
	}
	if !reflect.DeepEqual(sent, t) {
		return "", errors.New("replacement execution ticket changed")
	}
	holder := *t.RexSeat.Holder
	if state, detail := InspectHolder(holder); state != LeaseValid {
		return "", fmt.Errorf("replacement holder cannot be verified: %s", detail)
	}
	if pane.child <= 0 {
		return "", fmt.Errorf("replacement pane %s reports no process", block)
	}
	child, err := HolderOf(pane.child)
	if err != nil || !ProcessRunsUnder(holder.PID, child) {
		return "", fmt.Errorf("replacement holder %d runs outside pane %s", holder.PID, block)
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

// bindRexSeat records, in the wrapper, the pane it runs in. A seat of the
// bound layout, launched with it or joined to it, records the pane, tab and
// server generation its binding names for the handle. A replacement runs only in the pane its ticket names, while
// the seat intent that made that pane is pending.
func bindRexSeat(root *fsq.DeliveryRoot, lease *Lease, ticket *ExecutionTicket) error {
	seat := ticket.RexSeat
	block, err := parseRexID(strings.TrimSpace(os.Getenv("REX_BLOCK")), "block")
	if err != nil {
		return fmt.Errorf("seat %s: REX_BLOCK names no Rex pane", ticket.Handle)
	}
	if ticket.LaunchNonce != seat.Layout && seat.Block != "" {
		if block != seat.Block {
			return fmt.Errorf("seat %s runs in Rex pane %s, not in replacement pane %s", ticket.Handle, block, seat.Block)
		}
		// Without a pending journal only the published binding can admit it.
		if _, pending, err := loadOptionalJournal(root); err != nil || pending {
			return verifyRexDispatch(root, *ticket)
		}
	}
	binding, err := LoadBinding(root)
	if err != nil {
		return err
	}
	window, nonce, err := parseRexWindowResource(binding)
	if err != nil || binding.Backend != LauncherRex || binding.LaunchNonce != seat.Layout || nonce != binding.LaunchNonce {
		return fmt.Errorf("seat %s has no Rex binding for layout %s", ticket.Handle, seat.Layout)
	}
	if _, bound, err := rexSeatIndex(binding, ticket.Handle); err != nil || bound != block {
		return fmt.Errorf("seat %s has no binding for Rex pane %s", ticket.Handle, block)
	}
	instance := strings.TrimPrefix(binding.InstanceIdentity, rexInstancePrefix)
	if seat.Block != "" {
		if seat.Block != block || seat.Window != window || seat.Instance != instance {
			return fmt.Errorf("seat %s already has a different managed exec", ticket.Handle)
		}
		return nil
	}
	seat.Window, seat.Block, seat.Instance = window, block, instance
	return writeExecutionTicket(root, lease, *ticket, false)
}

// verifyRexDispatch admits a replacement ticket only while its exact pane is
// the candidate of the pending seat intent over an unchanged binding.
func verifyRexDispatch(root *fsq.DeliveryRoot, ticket ExecutionTicket) error {
	j, err := LoadJournal(root)
	if err != nil {
		return err
	}
	seat := ticket.RexSeat
	if ticket.State != ExecutionPending || j.LaunchNonce != ticket.LaunchNonce {
		return errors.New("rex ticket differs from pending seat recovery")
	}
	if j.SeatOp != nil && j.SeatOp.Operation == SeatOpReplace && j.SeatOp.Phase == SeatOpPhaseMutated &&
		j.SeatOp.Handle == ticket.Handle && j.SeatOp.SeatNonce == ticket.LaunchNonce &&
		j.SeatOp.CandidateBinding != nil && !j.SeatOp.OldStillOpen &&
		j.SeatOp.Baseline.LaunchNonce == seat.Layout {
		if _, pane, err := rexSeatIndex(*j.SeatOp.CandidateBinding, ticket.Handle); err != nil || pane != seat.Block {
			return errors.New("rex pane differs from pending seat replace")
		}
		base, err := LoadBinding(root)
		if err != nil || !reflect.DeepEqual(base, j.SeatOp.Baseline) {
			return errors.New("original Rex binding changed before dispatch")
		}
		return nil
	}
	if j.RexSeat == nil || j.CandidateBinding == nil ||
		j.RexSeat.Handle != ticket.Handle || j.RexSeat.Baseline.LaunchNonce != seat.Layout {
		return errors.New("rex ticket differs from pending seat recovery")
	}
	if _, pane, err := rexSeatIndex(*j.CandidateBinding, ticket.Handle); err != nil || pane != seat.Block {
		return errors.New("rex pane differs from pending seat recovery")
	}
	base, err := LoadBinding(root)
	if err != nil || !reflect.DeepEqual(base, j.RexSeat.Baseline) {
		return errors.New("original Rex binding changed before dispatch")
	}
	return nil
}

func (*rexSeatIntent) unfinished(record LaunchJournal, root *fsq.DeliveryRoot) (string, string) {
	return "rex_seat_recovery_unfinished", record.rexRecoveryRemedy(root)
}

func (*rexSeatIntent) settle(request ReconcileRequest, record LaunchJournal, result ReconcileResult) ReconcileResult {
	return settleRexIntent(request, record, result)
}

func (r *rexExecution) validate(ticket ExecutionTicket) error {
	named := r.Block != ""
	if ticket.Backend != LauncherRex || ticket.GhosttySeat != nil || ticket.TmuxPane != nil || !validUUID(r.Layout) ||
		named != (r.Window != "") || named != (r.Instance != "") ||
		named && (!validUUID(r.Block) || !validUUID(r.Window) || !validUUID(r.Instance)) ||
		(r.Holder != nil && (r.Holder.PID <= 0 || r.Holder.BootID == "" || r.Holder.ProcessStart == "")) {
		return errors.New("invalid Rex seat execution identity")
	}
	return nil
}

func (r *rexExecution) authorize(template *ExecutionTicket, incoming ExecutionTicket) {
	// Only a replacement ticket names the pane before its wrapper runs.
	kept := rexExecution{Layout: r.Layout}
	if incoming.RexSeat != nil && incoming.RexSeat.Block != "" {
		kept.Window, kept.Block, kept.Instance = r.Window, r.Block, r.Instance
	}
	template.RexSeat = &kept
}

func (r *rexExecution) setHolder(holder *HolderIdentity) { r.Holder = holder }
func (r *rexExecution) execHolder() *HolderIdentity      { return r.Holder }

func (*rexExecution) prepare(root *fsq.DeliveryRoot, lease *Lease, ticket *ExecutionTicket) error {
	return bindRexSeat(root, lease, ticket)
}
