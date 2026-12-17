package launch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	rexProfileVersion      = 1
	rexProfileVersionRange = "api_revision >=24"
	rexMinAPIRevision      = 24
	rexInstancePrefix      = "rex-server:"
	rexWindowPrefix        = "rex:v1:window:"
	rexBlockPrefix         = "rex:v1:block:"
	rexHostPrefix          = "rex:v1:host:"
	rexRestartedPrefix     = "rex:v1:restarted:"
	rexTerminalCreator     = "com.superlogical.terminal"
	rexTerminalFlavor      = "com.superlogical.terminal.shell"
	rexResumeTokenEnv      = "OSC7577_TOKEN"
	rexEnvProgram          = "/usr/bin/env"
)

// rexInventoryScript reads the server generation, the server's stable host id,
// and, for every session, its view and its blocks over one control connection. The block list also names
// panes detached from their tab, which keep running. An answer without its
// sessions list is an error, never an empty server. It changes nothing:
// session.attach only makes the connection a reader of the session.
const rexInventoryScript = `local st, err = rex.call("server.status")
if not st then return {error = "server.status: " .. tostring(err)} end
local list, err = rex.call("session.list")
if not list then return {error = "session.list: " .. tostring(err)} end
if type(list.sessions) ~= "table" then return {error = "session.list: the answer has no sessions list"} end
local out = {instance_id = st.instance_id, host_id = st.host_id, api_revision = st.api_revision, sessions = {}}
for _, s in ipairs(list.sessions) do
  local a, err = rex.call("session.attach", {session_id = s.session_id})
  if not a then return {error = "session.attach: " .. tostring(err)} end
  local b, err = rex.call("session.list_blocks", {session_id = s.session_id})
  if not b then return {error = "session.list_blocks: " .. tostring(err)} end
  out.sessions[#out.sessions + 1] = {view = a.view, blocks = b.blocks}
end
return out
`

// rexGuardedScript is the only mutation path. A script holds one control
// connection, which does not survive a server restart, so the generation
// check and the mutation run against the same server process. A different
// generation returns "refused" before any other call.
const rexGuardedScript = `local a = rex.args
local st, err = rex.call("server.status")
if not st then return {error = "server.status: " .. tostring(err)} end
if st.instance_id ~= a.instance then return {instance_id = st.instance_id, refused = "generation"} end
local attached, err = rex.call("session.attach", {session_id = a.session})
if not attached then return {instance_id = st.instance_id, error = "session.attach: " .. tostring(err)} end
if a.method == "block.close" and a.params.window_id then
  local here = false
  for _, w in ipairs(attached.view.windows) do
    if w.window_id == a.params.window_id then
      for _, layer in ipairs(w.layers) do
        for _, block in ipairs(layer.blocks) do
          if block.block_id == a.params.block_id then here = true end
        end
      end
    end
  end
  if not here then return {instance_id = st.instance_id, refused = "window"} end
  if a.params.require_vacant then
    local p = rex.call("com.superlogical.terminal.process", {session_id = a.session, block_id = a.params.block_id})
    if type(p) ~= "table" or type(p.last_exit) ~= "table" or p.child ~= nil or p.foreground ~= nil then
      return {instance_id = st.instance_id, refused = "occupied"}
    end
  end
  a.params.require_vacant = nil
  a.params.window_id = nil
end
local result, err = rex.call(a.method, a.params)
if not result then return {instance_id = st.instance_id, error = a.method .. ": " .. tostring(err)} end
return {instance_id = st.instance_id, result = result}
`

// RexBackend manages one Rex layout per AMQ project/session generation: a tab
// of its own, or panes beside the launching pane.
type RexBackend struct {
	backendTiming
	binary   string
	run      func(ctx context.Context, stdin string, args ...string) (string, error)
	hostname func() (string, error)
	cli      RexLocator
}

func NewRexBackend(binary string) *RexBackend {
	b := &RexBackend{binary: strings.TrimSpace(binary), hostname: os.Hostname}
	b.run = b.runCommand
	return b
}

func RexProfile() Profile {
	return Profile{Backend: LauncherRex, Platform: "darwin", VersionRange: rexProfileVersionRange,
		Version: rexProfileVersion, Capabilities: []Capability{CapCreate, CapInspect, CapClose, CapFocus, CapReclaim}}
}

type rexProbe struct {
	InstanceID  string  `json:"instance_id"`
	APIRevision *int    `json:"api_revision"`
	SessionID   *string `json:"session_id"`
	WindowID    *string `json:"window_id"`
	BlockID     *string `json:"block_id"`
}

func (b *RexBackend) probe(ctx context.Context) (rexProbe, error) {
	raw, err := b.run(ctx, "", "whoami", "--json")
	if err != nil {
		return rexProbe{}, err
	}
	var p rexProbe
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return p, fmt.Errorf("parse rex whoami: %w", err)
	}
	if !validUUID(p.InstanceID) || p.APIRevision == nil {
		return p, fmt.Errorf("rex whoami requires instance_id UUID and integer api_revision")
	}
	p.InstanceID = strings.ToLower(p.InstanceID)
	for _, field := range []struct {
		kind string
		id   **string
	}{{"session", &p.SessionID}, {"window", &p.WindowID}, {"block", &p.BlockID}} {
		if *field.id == nil {
			continue
		}
		id, err := parseRexID(**field.id, field.kind)
		if err != nil {
			return p, err
		}
		*field.id = &id
	}
	return p, nil
}

func (b *RexBackend) Detect() DetectResult {
	ctx, cancel := b.commandCallContext()
	defer cancel()
	p, err := b.probe(ctx)
	if err != nil {
		result := DetectResult{Profile: RexProfile()}
		rexUnsupported(&result, strings.Join(strings.Fields(err.Error()), " "))
		return result
	}
	return b.detectProbe(p)
}

func (b *RexBackend) detectProbe(p rexProbe) DetectResult {
	result := DetectResult{Profile: RexProfile(), InstanceIdentity: rexInstancePrefix + p.InstanceID}
	// Instance identity is the server process generation: Rex restores pane IDs
	// after restart with new programs, so older bindings belong to another context.
	host, err := b.hostname()
	hostID := currentHostIdentity(host)
	result.HostIdentity = hostID.identity()
	result.machine, result.hostname = hostID.machine, hostID.hostname
	switch {
	case err != nil || strings.TrimSpace(host) == "":
		rexUnsupported(&result, "rex host identity is unavailable")
	case *p.APIRevision < rexMinAPIRevision:
		rexUnsupported(&result, fmt.Sprintf("rex api revision %d is unsupported (want >=24)", *p.APIRevision))
	case p.SessionID == nil || p.BlockID == nil:
		rexUnsupported(&result, "rex launcher must run inside a Rex pane (REX_BLOCK names no pane on this server)")
	default:
		result.Available = true
		result.Effective = append([]Capability(nil), result.Profile.Capabilities...)
	}
	return result
}

func rexUnsupported(result *DetectResult, reason string) {
	for _, cap := range result.Profile.Capabilities {
		result.Degradations = append(result.Degradations, Degradation{Capability: cap, Reason: reason})
	}
}

// Create opens the whole layout with one atomic session.new_window call: every
// pane starts its program from its argv, so nothing is typed into a shell.
func (b *RexBackend) Create(req CreateRequest) (CreateResult, error) {
	if req.JoinBinding != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: placementError(PlacementUnsupportedReason)}
	}
	preview, err := resolveCreatePlacement(LauncherRex, req)
	if err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: err}
	}
	if err := validateCreate(req); err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: err}
	}
	resolvedAMQ, err := rexAMQPath(req.AMQPath)
	if err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: err}
	}
	req.AMQPath = resolvedAMQ
	ctx, cancel := b.commandCallContext()
	p, err := b.probe(ctx)
	cancel()
	if err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: fmt.Errorf("rex api_revision >=24 inside a Rex pane is unavailable: %w", err)}
	}
	detect := b.detectProbe(p)
	if !detect.Available {
		return CreateResult{}, &DefinitePreCreateError{Err: errors.New(detect.Degradations[0].Reason)}
	}
	// The tab belongs to the generation the caller selected and journaled; the
	// guarded call below holds the server to that same generation.
	if req.InstanceIdentity != "" && detect.InstanceIdentity != req.InstanceIdentity {
		return CreateResult{}, &DefinitePreCreateError{Err: fmt.Errorf("rex server generation is %s, not %s as this launch selected; no tab was created",
			strings.TrimPrefix(detect.InstanceIdentity, rexInstancePrefix), strings.TrimPrefix(req.InstanceIdentity, rexInstancePrefix))}
	}
	session := *p.SessionID
	nonce := req.Plan.Agents[0].LaunchNonce
	name, err := rexWindowName(req.ProjectRoot, req.Session, nonce)
	if err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: err}
	}
	blocks := make([]rexLayoutBlock, 0, len(req.Plan.Agents))
	for _, agent := range req.Plan.Agents {
		block, err := rexAgentBlock(req, agent)
		if err != nil {
			return CreateResult{}, &DefinitePreCreateError{Err: err}
		}
		blocks = append(blocks, block)
	}
	inspectCtx, inspectCancel := b.inspectCallContext()
	before, err := b.inventory(inspectCtx)
	inspectCancel()
	if err != nil {
		return CreateResult{}, &DefinitePreCreateError{Err: err}
	}
	for _, window := range before.Windows {
		if window.Label == name {
			return CreateResult{}, fmt.Errorf("rex window %q already exists; journal recovery must classify it", name)
		}
	}
	layout := rexLayout(blocks, "horizontal")
	switch preview.Effective.Layout {
	case PlacementLayoutRows:
		layout = rexLayout(blocks, "vertical")
	case PlacementLayoutMain:
		layout = rexMainLayout(blocks)
	}
	if preview.Effective.Target == PlacementTargetCurrentWindow {
		return b.createBesideLauncher(req, p, before, detect, preview, layout)
	}
	params := map[string]any{"session_id": "session:" + session, "window_label": name, "focus": false,
		"layout": layout}
	createCtx, createCancel := b.createCallContext()
	instance, raw, err := b.guarded(createCtx, p.InstanceID, session, "session.new_window", params)
	createCancel()
	if err != nil {
		var refused *rexRefusedError
		var scriptErr *rexScriptError
		if errors.As(err, &refused) || (errors.As(err, &scriptErr) && scriptErr.beforeMethod()) {
			return CreateResult{}, &DefinitePreCreateError{Err: err}
		}
		return CreateResult{}, fmt.Errorf("create rex tab %q: %w (the tab may exist; journal recovery must classify it)", name, err)
	}
	windowID, panes, err := parseRexNewWindow(raw)
	if err != nil {
		return CreateResult{}, fmt.Errorf("create rex tab %q: %w (the tab may exist; journal recovery must classify it)", name, err)
	}
	if len(panes) != len(req.Plan.Agents) {
		return CreateResult{}, fmt.Errorf("rex tab %s (%q) has panes %v for %d agents; journal recovery must classify it", windowID, name, panes, len(req.Plan.Agents))
	}
	return b.bindCreated(req, before, detect, preview, instance, windowID, panes)
}

// bindCreated builds and persists the binding of the panes Rex opened.
func (b *RexBackend) bindCreated(req CreateRequest, before rexInventory, detect DetectResult, preview PlacementPreview, instance, windowID string, panes []string) (CreateResult, error) {
	nonce := req.Plan.Agents[0].LaunchNonce
	// The host id belongs to the server whose generation the guarded call
	// checked only when the inventory read that same generation.
	host := ""
	if before.Instance == instance {
		host = before.Host
	}
	resources := rexBindingResources(windowID, nonce, req.Plan, panes, host)
	if issues := agentInventoryIssues(resources, req.Plan); len(issues) != 0 {
		return CreateResult{}, fmt.Errorf("created rex inventory differs from plan: %s", strings.Join(issues, ","))
	}
	binding := BindingRecord{Version: BindingVersion, Backend: LauncherRex, HostIdentity: detect.HostIdentity,
		InstanceIdentity: rexInstancePrefix + instance, Profile: detect.Profile.Identity(), LaunchNonce: nonce,
		Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: resources}, Placement: preview}
	if err := binding.Validate(); err != nil {
		return CreateResult{}, err
	}
	if req.PersistCandidate != nil {
		if err := req.PersistCandidate(binding); err != nil {
			return CreateResult{}, fmt.Errorf("persist rex candidate binding: %w", err)
		}
	}
	return CreateResult{Outcome: OutcomeCreated, Profile: binding.Profile, Binding: binding}, nil
}

// rexAMQPath is the amq executable a pane runs: absolute, because a pane
// starts in its seat's directory, and free of '=', because env(1) reads an
// operand containing '=' as an assignment, not as the program.
func rexAMQPath(amqPath string) (string, error) {
	if strings.TrimSpace(amqPath) == "" {
		amqPath = "amq"
	}
	resolved, err := exec.LookPath(amqPath)
	if err != nil {
		return "", fmt.Errorf("resolve amq executable: %w", err)
	}
	if resolved, err = filepath.EvalSymlinks(resolved); err != nil {
		return "", fmt.Errorf("resolve amq executable identity: %w", err)
	}
	if resolved, err = filepath.Abs(resolved); err != nil {
		return "", fmt.Errorf("resolve amq executable identity: %w", err)
	}
	if strings.Contains(resolved, "=") {
		return "", fmt.Errorf("amq executable path %q contains '='", resolved)
	}
	return resolved, nil
}

// rexBlockExit keeps a pane after its program exits. An exited agent then
// leaves the tab's panes, and its last output, as they were.
type rexBlockExit struct {
	OnCompletion bool `json:"on_completion"`
}

type rexBlockOptions struct {
	Command     []string     `json:"command"`
	Cwd         string       `json:"cwd"`
	Interactive bool         `json:"interactive"`
	Exit        rexBlockExit `json:"exit"`
}

type rexLayoutBlock struct {
	Flavor  string          `json:"flavor"`
	Label   string          `json:"label"`
	Options rexBlockOptions `json:"options"`
}

type rexLayoutSplit struct {
	Direction string        `json:"direction"`
	Ratio     float64       `json:"ratio"`
	Before    rexLayoutNode `json:"before"`
	After     rexLayoutNode `json:"after"`
}

type rexLayoutNode struct {
	Block *rexLayoutBlock `json:"block,omitempty"`
	Split *rexLayoutSplit `json:"split,omitempty"`
}

// rexAgentBlock is the pane of one agent. Rex passes command to the program
// unchanged after the user's interactive startup files, and has no environment
// option, so env(1) applies the overlay. An empty Program Resume token prevents
// authenticated program reports from the seat, so Rex does not resume it
// outside AMQ.
func rexAgentBlock(req CreateRequest, agent AgentPlan) (rexLayoutBlock, error) {
	cwd := agent.Cwd
	if strings.TrimSpace(cwd) == "" {
		cwd = req.ProjectRoot
	}
	if !filepath.IsAbs(cwd) {
		cwd = filepath.Join(req.ProjectRoot, cwd)
	}
	cwd, err := filepath.Abs(cwd)
	if err != nil {
		return rexLayoutBlock{}, fmt.Errorf("resolve working directory for %s: %w", agent.Handle, err)
	}
	// Rex starts a pane in the home directory when its cwd does not exist.
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		return rexLayoutBlock{}, fmt.Errorf("working directory %q for %s is not a directory", cwd, agent.Handle)
	}
	env, argv := agentExec(req, agent)
	env[rexResumeTokenEnv] = ""
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	command := make([]string, 0, 1+len(keys)+len(argv))
	command = append(command, rexEnvProgram)
	for _, key := range keys {
		command = append(command, key+"="+env[key])
	}
	command = append(command, argv...)
	return rexLayoutBlock{Flavor: rexTerminalFlavor, Label: agent.Handle,
		Options: rexBlockOptions{Command: command, Cwd: cwd, Interactive: true}}, nil
}

// rexLayout chains splits so every pane gets an equal share: the first pane
// takes 1/N and the rest split the remainder.
func rexLayout(blocks []rexLayoutBlock, direction string) rexLayoutNode {
	if len(blocks) == 1 {
		return rexLayoutNode{Block: &blocks[0]}
	}
	return rexLayoutNode{Split: &rexLayoutSplit{Direction: direction, Ratio: 1 / float64(len(blocks)),
		Before: rexLayoutNode{Block: &blocks[0]}, After: rexLayout(blocks[1:], direction)}}
}

// rexMainLayout gives the first pane the top half of the tab and puts the
// rest in one row below it.
func rexMainLayout(blocks []rexLayoutBlock) rexLayoutNode {
	if len(blocks) == 1 {
		return rexLayoutNode{Block: &blocks[0]}
	}
	return rexLayoutNode{Split: &rexLayoutSplit{Direction: "vertical", Ratio: 0.5,
		Before: rexLayoutNode{Block: &blocks[0]}, After: rexLayout(blocks[1:], "horizontal")}}
}

func parseRexNewWindow(raw json.RawMessage) (string, []string, error) {
	var parsed struct {
		WindowID *string         `json:"window_id"`
		BlockIDs rexList[string] `json:"block_ids"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", nil, fmt.Errorf("parse rex session.new_window: %w", err)
	}
	if parsed.WindowID == nil || parsed.BlockIDs == nil {
		return "", nil, fmt.Errorf("rex session.new_window result is missing window_id or block_ids")
	}
	windowID, err := parseRexID(*parsed.WindowID, "window")
	if err != nil {
		return "", nil, err
	}
	panes := make([]string, 0, len(parsed.BlockIDs))
	for _, raw := range parsed.BlockIDs {
		id, err := parseRexID(raw, "block")
		if err != nil {
			return windowID, nil, err
		}
		panes = append(panes, id)
	}
	return windowID, panes, nil
}

func (b *RexBackend) Inspect(req InspectRequest) (InspectResult, error) {
	return inspectBinding(req.Binding, b.inspect)
}

func (b *RexBackend) inspect(ctx context.Context, binding BindingRecord) (InspectResult, error) {
	result, _, err := b.inspectInventory(ctx, binding)
	return result, err
}

// inspectInventory classifies a binding against one inventory and returns that
// inventory. The generation compared is the one the same inventory read.
func (b *RexBackend) inspectInventory(ctx context.Context, binding BindingRecord) (InspectResult, rexInventory, error) {
	return b.inspectInventoryForClose(ctx, binding, nil)
}
func (b *RexBackend) inspectInventoryForClose(ctx context.Context, binding BindingRecord, vacant *vacantClose) (InspectResult, rexInventory, error) {
	if err := binding.Validate(); err != nil {
		return InspectResult{}, rexInventory{}, err
	}
	windowID, nonce, err := parseRexWindowResource(binding)
	if err != nil {
		return InspectResult{}, rexInventory{}, err
	}
	want, err := rexBoundBlocks(binding)
	if err != nil {
		return InspectResult{}, rexInventory{}, err
	}
	if len(want) == 0 {
		return InspectResult{}, rexInventory{}, fmt.Errorf("rex binding has no pane identities")
	}
	inv, err := b.inventory(ctx)
	if err != nil {
		return InspectResult{}, rexInventory{}, err
	}
	if err := checkBindingContext(binding, LauncherRex, RexProfile(), b.hostname, func() string { return rexInstancePrefix + inv.Instance }, "rex server is unreachable"); err != nil {
		return InspectResult{}, inv, err
	}
	if nonce != binding.LaunchNonce {
		return InspectResult{Status: InspectUnknown, ActionRequired: true, Evidence: "rex window nonce differs from binding"}, inv, nil
	}
	if vacant != nil {
		want = slices.DeleteFunc(want, func(id string) bool {
			if _, live := inv.sessionOf(id); live {
				return false
			}
			vacant.absent = append(vacant.absent, id)
			return true
		})
		if len(want) == 0 {
			return InspectResult{Status: InspectAbsent}, inv, nil
		}
	}
	if window, ok := inv.layoutWindow(windowID, binding); ok {
		if window.holdsExactly(want) {
			return InspectResult{Status: InspectPresent, Evidence: "rex window and pane inventory match"}, inv, nil
		}
		return InspectResult{Status: InspectUnknown, ActionRequired: true, Evidence: "rex window exists but pane inventory differs from binding"}, inv, nil
	}
	if inv.live(want) > 0 {
		return InspectResult{Status: InspectUnknown, ActionRequired: true, Evidence: "rex window is absent while bound panes remain"}, inv, nil
	}
	return InspectResult{Status: InspectAbsent, Evidence: "rex window is absent"}, inv, nil
}

// Close closes only the bound panes, each at a call that rechecks the bound
// server generation. It never closes a tab: one that gained a user's pane
// keeps that pane. A close that stops part way names the panes it closed.
func (b *RexBackend) Close(req CloseRequest) (CloseResult, error) {
	owned, _ := rexBoundBlocks(req.Binding)
	instance := strings.TrimPrefix(req.Binding.InstanceIdentity, rexInstancePrefix)
	windowID, _, _ := parseRexWindowResource(req.Binding)
	var window rexListedWindow
	result := ownedTerminalClose{
		vacant: req.vacant, backend: "rex", terminal: "pane", owned: owned,
		checkVacant: func(ctx context.Context, id string) error {
			rows, err := b.paneProcesses(ctx, instance, window.Session, []string{id})
			if err != nil {
				return err
			}
			if !rows[id].exited {
				return fmt.Errorf("rex pane %s still has a process", id)
			}
			return nil
		},
		inspect: func(ctx context.Context) (InspectResult, error) {
			inspected, inv, err := b.inspectInventoryForClose(ctx, req.Binding, req.vacant)
			window, _ = inv.window(windowID)
			return inspected, err
		},
		closeTerminal: func(ctx context.Context, id string) error {
			_, _, err := b.guarded(ctx, instance, window.Session, "block.close", map[string]any{"session_id": "session:" + window.Session, "window_id": "window:" + window.ID, "block_id": "block:" + id, "require_vacant": req.vacant != nil})
			return err
		},
		targetMissing: rexPaneMissing,
		verifyAbsent: func(ctx context.Context, owned []string) error {
			listed, err := b.inventory(ctx)
			if err != nil {
				return err
			}
			if listed.Instance != instance {
				return fmt.Errorf("rex server generation changed to %s after the close", listed.Instance)
			}
			if listed.live(owned) > 0 {
				return errors.New("bound rex panes are still live")
			}
			return nil
		},
	}.run()
	if result.Outcome == OutcomeActionRequired && len(result.Closed) == 0 {
		result.Reason += "; no pane was closed before it"
	}
	return result, nil
}

func (b *RexBackend) Focus(req FocusRequest) (FocusResult, error) {
	ctx, cancel := b.commandCallContext()
	defer cancel()
	inspection, inv, err := b.inspectInventory(ctx, req.Binding)
	if err != nil {
		return FocusResult{}, err
	}
	if inspection.Status != InspectPresent {
		return FocusResult{Outcome: OutcomeActionRequired, Reason: inspection.Evidence}, nil
	}
	blocks, err := rexBoundBlocks(req.Binding)
	if err != nil {
		return FocusResult{}, err
	}
	session, ok := inv.sessionOf(blocks[0])
	if !ok {
		return FocusResult{Outcome: OutcomeActionRequired, Reason: "bound rex pane is absent"}, nil
	}
	instance := strings.TrimPrefix(req.Binding.InstanceIdentity, rexInstancePrefix)
	if _, _, err := b.guarded(ctx, instance, session, "session.focus_block", map[string]any{"session_id": "session:" + session, "block_id": "block:" + blocks[0]}); err != nil {
		var refused *rexRefusedError
		if errors.As(err, &refused) {
			return FocusResult{Outcome: OutcomeActionRequired, Reason: err.Error()}, nil
		}
		return FocusResult{}, err
	}
	return FocusResult{Outcome: OutcomeAttached}, nil
}

// Reclaim recovers a journaled create by its recorded window, pane, nonce,
// profile, host, and server generation, never by tab label alone. A layout
// beside the launching pane has no label, so its recorded panes decide. Absence
// requires recorded identities, and the recorded window, every recorded pane,
// and any tab with the deterministic label to be gone. A journal without
// recorded identities proves nothing.
func (b *RexBackend) Reclaim(req ReclaimRequest) (ReclaimResult, error) {
	parent := req.Context
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, backendCommandTimeout)
	defer cancel()
	if req.Root == nil {
		return ReclaimResult{}, fmt.Errorf("missing pinned session root")
	}
	rootIdentity, err := canonicalIdentity(req.Root.Base())
	if err != nil || rootIdentity != req.Journal.RootIdentity {
		return ReclaimResult{Status: ReclaimForeign, Evidence: "journal session root does not match the pinned root"}, nil
	}
	if req.Journal.RootPhysical != "" {
		physical, err := fsq.StableTreeIdentityInfo(req.Root.FileInfo())
		if err != nil || !fsq.SamePersistedTreeIdentity(req.Journal.RootPhysical, physical) {
			return ReclaimResult{Status: ReclaimForeign, Evidence: "journal session root identity changed"}, nil
		}
	}
	name, err := rexWindowName(req.Journal.ProjectIdentity, req.Journal.Session, req.Journal.LaunchNonce)
	if err != nil {
		return ReclaimResult{}, err
	}
	inv, err := b.inventory(ctx)
	if err != nil {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: err.Error()}, nil
	}
	labeled := 0
	for _, window := range inv.Windows {
		if window.Label == name {
			labeled++
		}
	}
	recorded := req.Journal.Binding
	if recorded == nil {
		recorded = req.Journal.CandidateBinding
	}
	if recorded == nil {
		if labeled > 0 {
			return ReclaimResult{Status: ReclaimForeign, Evidence: "journal intent must not adopt a same-name rex window"}, nil
		}
		// The label is the only trace of a tab whose create result was lost, and
		// a user can change it. No inventory field carries the launch nonce.
		return ReclaimResult{Status: ReclaimUnknown, Evidence: "journal has no rex tab or pane identities, so a tab the interrupted launch created cannot be ruled out"}, nil
	}
	resources := slices.Clone(recorded.Resources.Resources)
	host, hostErr := b.hostname()
	if hostErr != nil || strings.TrimSpace(host) == "" || compareHostIdentity(recorded.HostIdentity, currentHostIdentity(host)) != identityMatch || recorded.Backend != LauncherRex ||
		recorded.Profile != RexProfile().Identity() || recorded.InstanceIdentity != rexInstancePrefix+inv.Instance || inv.APIRevision < rexMinAPIRevision {
		return ReclaimResult{Status: ReclaimForeign, Evidence: "rex runtime identity changed", Resources: resources}, nil
	}
	windowID, nonce, err := parseRexWindowResource(*recorded)
	if err != nil {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: err.Error(), Resources: resources}, nil
	}
	panes, err := rexBoundBlocks(*recorded)
	if err != nil {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: err.Error(), Resources: resources}, nil
	}
	if nonce != req.Journal.LaunchNonce || recorded.LaunchNonce != req.Journal.LaunchNonce || len(panes) == 0 {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: "recorded rex window does not carry the journal launch nonce", Resources: resources}, nil
	}
	if window, ok := inv.layoutWindow(windowID, *recorded); ok {
		if window.Label != name && !rexSharesTab(*recorded) {
			return ReclaimResult{Status: ReclaimUnknown, Evidence: "recorded rex tab label no longer carries the launch nonce", Resources: resources}, nil
		}
		if !window.holdsExactly(panes) {
			return ReclaimResult{Status: ReclaimIncomplete, Evidence: "recorded rex tab pane inventory differs from the recorded panes", Resources: resources}, nil
		}
		return ReclaimResult{Status: ReclaimAdoptable, Evidence: "recorded rex tab, panes, nonce, and server generation match", Resources: resources, Binding: *recorded}, nil
	}
	if inv.live(panes) > 0 {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: "recorded rex tab is absent while recorded panes remain", Resources: resources}, nil
	}
	if labeled > 0 {
		return ReclaimResult{Status: ReclaimUnknown, Evidence: fmt.Sprintf("recorded rex tab is absent but another tab is named %q", name), Resources: resources}, nil
	}
	return ReclaimResult{Status: ReclaimAbsent, Evidence: "recorded rex tab, panes, and deterministic tab name are absent", Resources: resources}, nil
}

// rexInventory is one read of the server: its generation, every tab, and the
// panes that are in no tab.
type rexInventory struct {
	Instance string
	// Host is the server's stable host id, which a restart keeps. It is empty
	// when the server does not report a usable one.
	Host        string
	APIRevision int
	Windows     []rexListedWindow
	// Detached maps a pane that is in no tab to its session. Its program still
	// runs.
	Detached map[string]string
}

// rexListedWindow is one tab. Blocks is every pane of every layer; Terminals
// are the terminal panes among them.
type rexListedWindow struct {
	Session   string
	ID        string
	Label     string
	Terminals []string
	Blocks    []string
}

func (inv rexInventory) window(id string) (rexListedWindow, bool) {
	for _, window := range inv.Windows {
		if window.ID == id {
			return window, true
		}
	}
	return rexListedWindow{}, false
}

// holdsExactly reports whether the tab's panes are exactly panes, all of them
// terminals. A pane of any other kind in the tab is a difference.
func (w rexListedWindow) holdsExactly(panes []string) bool {
	return sameStringSet(w.Blocks, panes) && sameStringSet(w.Terminals, panes)
}

func (inv rexInventory) sessionOf(block string) (string, bool) {
	for _, window := range inv.Windows {
		if slices.Contains(window.Blocks, block) {
			return window.Session, true
		}
	}
	session, ok := inv.Detached[block]
	return session, ok
}

// live counts the panes of owned that still exist, in a tab or detached.
func (inv rexInventory) live(owned []string) int {
	count := 0
	for _, id := range owned {
		if _, ok := inv.sessionOf(id); ok {
			count++
		}
	}
	return count
}

// rexList decodes a JSON array. Rex encodes an empty Lua table as {}, which
// reads as an empty list; a missing or null field stays nil.
type rexList[T any] []T

func (l *rexList[T]) UnmarshalJSON(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if bytes.Equal(trimmed, []byte("{}")) {
		*l = rexList[T]{}
		return nil
	}
	var items []T
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return err
	}
	if items == nil {
		items = []T{}
	}
	*l = items
	return nil
}

type rexViewBlock struct {
	ID      *string `json:"block_id"`
	Creator *string `json:"creator_name"`
}

type rexViewLayer struct {
	Blocks rexList[rexViewBlock] `json:"blocks"`
}

type rexViewWindow struct {
	ID     *string               `json:"window_id"`
	Label  *string               `json:"label"`
	Layers rexList[rexViewLayer] `json:"layers"`
}

type rexView struct {
	SessionID *string                `json:"session_id"`
	Windows   rexList[rexViewWindow] `json:"windows"`
}

// rexSessionRead is one session of the inventory: its view and its block list.
type rexSessionRead struct {
	View   *rexView              `json:"view"`
	Blocks rexList[rexViewBlock] `json:"blocks"`
}

// inventory reads the generation, all views, and all block lists over one
// connection. Every field an ownership decision uses must be present and every
// identity must be unique; anything else is an error, which callers treat as
// unknown state, never as absence.
func (b *RexBackend) inventory(ctx context.Context) (rexInventory, error) {
	raw, err := b.script(ctx, rexInventoryScript, struct{}{})
	if err != nil {
		return rexInventory{}, fmt.Errorf("list rex sessions: %w", err)
	}
	var parsed struct {
		Error       *string                 `json:"error"`
		InstanceID  *string                 `json:"instance_id"`
		HostID      *string                 `json:"host_id"`
		APIRevision *int                    `json:"api_revision"`
		Sessions    rexList[rexSessionRead] `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return rexInventory{}, fmt.Errorf("parse rex inventory: %w", err)
	}
	if parsed.Error != nil {
		return rexInventory{}, fmt.Errorf("list rex sessions: %s", *parsed.Error)
	}
	if parsed.InstanceID == nil || !validUUID(*parsed.InstanceID) || parsed.APIRevision == nil || parsed.Sessions == nil {
		return rexInventory{}, fmt.Errorf("rex inventory requires instance_id, api_revision, and sessions")
	}
	inv := rexInventory{Instance: strings.ToLower(*parsed.InstanceID), APIRevision: *parsed.APIRevision, Detached: map[string]string{}}
	if parsed.HostID != nil && validRexHostID(*parsed.HostID) {
		inv.Host = *parsed.HostID
	}
	windows, placed := map[string]bool{}, map[string]string{}
	for _, read := range parsed.Sessions {
		if read.View == nil || read.View.SessionID == nil || read.View.Windows == nil || read.Blocks == nil {
			return rexInventory{}, fmt.Errorf("rex session read requires a view with session_id and windows, and blocks")
		}
		session, err := parseRexID(*read.View.SessionID, "session")
		if err != nil {
			return rexInventory{}, err
		}
		for _, window := range read.View.Windows {
			if window.ID == nil || window.Label == nil || window.Layers == nil {
				return rexInventory{}, fmt.Errorf("rex window view requires window_id, label, and layers")
			}
			id, err := parseRexID(*window.ID, "window")
			if err != nil {
				return rexInventory{}, err
			}
			if windows[id] {
				return rexInventory{}, fmt.Errorf("rex inventory lists window %s twice", id)
			}
			windows[id] = true
			record := rexListedWindow{Session: session, ID: id, Label: *window.Label}
			for _, layer := range window.Layers {
				if layer.Blocks == nil {
					return rexInventory{}, fmt.Errorf("rex layer view requires blocks")
				}
				for _, block := range layer.Blocks {
					id, terminal, err := parseRexBlock(block)
					if err != nil {
						return rexInventory{}, err
					}
					if _, dup := placed[id]; dup {
						return rexInventory{}, fmt.Errorf("rex inventory lists block %s twice", id)
					}
					placed[id] = session
					record.Blocks = append(record.Blocks, id)
					if terminal {
						record.Terminals = append(record.Terminals, id)
					}
				}
			}
			inv.Windows = append(inv.Windows, record)
		}
		listed := map[string]bool{}
		for _, block := range read.Blocks {
			id, _, err := parseRexBlock(block)
			if err != nil {
				return rexInventory{}, err
			}
			owner, inTab := placed[id]
			_, detached := inv.Detached[id]
			if listed[id] || detached || (inTab && owner != session) {
				return rexInventory{}, fmt.Errorf("rex inventory lists block %s twice", id)
			}
			listed[id] = true
			if !inTab {
				inv.Detached[id] = session
			}
		}
	}
	return inv, nil
}

func parseRexBlock(block rexViewBlock) (id string, terminal bool, err error) {
	if block.ID == nil || block.Creator == nil {
		return "", false, fmt.Errorf("rex block requires block_id and creator_name")
	}
	id, err = parseRexID(*block.ID, "block")
	return id, *block.Creator == rexTerminalCreator, err
}

// rexRefusedError means the server generation differed from the expected one,
// so the one guarded call that returned it changed nothing.
type rexRefusedError struct{ instance string }

func (e *rexRefusedError) Unwrap() error { return errCloseRefused }

func (e *rexRefusedError) Error() string {
	return fmt.Sprintf("rex server generation changed to %s, so this call changed nothing", e.instance)
}

// rexScriptError is a failed call inside a script, as "<method>: <text>".
type rexScriptError struct{ message string }

func (e *rexScriptError) Error() string { return "rex " + e.message }

// beforeMethod reports a failure in the generation check or attach, which the
// guarded script runs before its one mutation.
func (e *rexScriptError) beforeMethod() bool {
	return strings.HasPrefix(e.message, "server.status:") || strings.HasPrefix(e.message, "session.attach:")
}

func rexPaneMissing(err error) bool {
	var scriptErr *rexScriptError
	return errors.As(err, &scriptErr) && !scriptErr.beforeMethod() && strings.Contains(scriptErr.message, "code=not_found")
}

// guarded runs one mutation on session if the server is still generation
// instance, and returns the generation that ran it with the method result.
func (b *RexBackend) guarded(ctx context.Context, instance, session, method string, params any) (string, json.RawMessage, error) {
	raw, err := b.script(ctx, rexGuardedScript, map[string]any{"instance": instance, "session": "session:" + session, "method": method, "params": params})
	if err != nil {
		return "", nil, fmt.Errorf("rex %s: %w", method, err)
	}
	var parsed struct {
		InstanceID *string         `json:"instance_id"`
		Refused    *string         `json:"refused"`
		Error      *string         `json:"error"`
		Result     json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", nil, fmt.Errorf("parse rex %s: %w", method, err)
	}
	if parsed.Error != nil {
		return "", nil, &rexScriptError{message: *parsed.Error}
	}
	if parsed.InstanceID == nil || !validUUID(*parsed.InstanceID) {
		return "", nil, fmt.Errorf("rex %s result has no server generation", method)
	}
	live := strings.ToLower(*parsed.InstanceID)
	if parsed.Refused != nil {
		if *parsed.Refused == "occupied" {
			return live, nil, fmt.Errorf("%w: rex pane is occupied", errCloseRefused)
		}
		if *parsed.Refused == "window" {
			return live, nil, fmt.Errorf("%w: rex pane left the bound tab", errCloseRefused)
		}
		return live, nil, &rexRefusedError{instance: live}
	}
	if live != instance {
		return live, nil, fmt.Errorf("rex %s ran on server generation %s, want %s", method, live, instance)
	}
	if len(parsed.Result) == 0 || bytes.Equal(bytes.TrimSpace(parsed.Result), []byte("null")) {
		return live, nil, fmt.Errorf("rex %s returned no result", method)
	}
	return live, parsed.Result, nil
}

// script runs one Lua script with args as its JSON arguments on stdin.
func (b *RexBackend) script(ctx context.Context, script string, args any) (json.RawMessage, error) {
	payload, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	raw, err := b.run(ctx, string(payload), "do", "-e", script, "--args", "-", "--json")
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

// parseRexID accepts "<kind>:" and a UUID in either case. rexReplaceScript
// checks the id of a new pane against the same shape; the two must agree.
func parseRexID(raw, kind string) (string, error) {
	id, ok := strings.CutPrefix(raw, kind+":")
	if !ok || !validUUID(id) {
		return "", fmt.Errorf("invalid rex %s identity %q", kind, raw)
	}
	return strings.ToLower(id), nil
}

func rexWindowName(projectRoot, session, nonce string) (string, error) {
	return launchWindowName(projectRoot, session, nonce)
}

// rexBindingResources lists the tab, then each pane with its handle, then the
// server's host id when there is one.
func rexBindingResources(windowID, nonce string, plan Plan, blocks []string, host string) []ResourceIdentity {
	resources := []ResourceIdentity{{OpaqueID: rexWindowPrefix + windowID + ":" + nonce}}
	for i, block := range blocks {
		resource := ResourceIdentity{OpaqueID: rexBlockPrefix + block}
		if i < len(plan.Agents) {
			resource.Agent = plan.Agents[i].Handle
		}
		resources = append(resources, resource)
	}
	if host != "" {
		resources = append(resources, ResourceIdentity{OpaqueID: rexHostPrefix + host})
	}
	return resources
}

// validRexHostID accepts a host id that is printable ASCII without spaces and
// short enough to stay a resource identity.
func validRexHostID(host string) bool {
	if host == "" || len(host) > 256 {
		return false
	}
	for i := 0; i < len(host); i++ {
		if host[i] <= ' ' || host[i] > '~' {
			return false
		}
	}
	return true
}

func parseRexWindowResource(binding BindingRecord) (string, string, error) {
	for _, resource := range binding.Resources.Resources {
		rest, ok := strings.CutPrefix(resource.OpaqueID, rexWindowPrefix)
		if !ok || resource.Agent != "" {
			continue
		}
		id, nonce, found := strings.Cut(rest, ":")
		if !found || !validUUID(id) || !validUUID(nonce) {
			return "", "", fmt.Errorf("binding has no valid rex window identity")
		}
		return strings.ToLower(id), nonce, nil
	}
	return "", "", fmt.Errorf("binding has no valid rex window identity")
}

func rexBoundBlocks(binding BindingRecord) ([]string, error) {
	var blocks []string
	for _, resource := range binding.Resources.Resources {
		if resource.Agent == "" {
			continue
		}
		id, ok := strings.CutPrefix(resource.OpaqueID, rexBlockPrefix)
		if !ok || !validUUID(id) {
			return nil, fmt.Errorf("invalid rex pane identity %q", resource.OpaqueID)
		}
		blocks = append(blocks, strings.ToLower(id))
	}
	return blocks, nil
}

// runCommand is the one process seam: every call refuses to start a server and
// bounds Rex's own per-request limit by the context deadline.
func (b *RexBackend) runCommand(ctx context.Context, stdin string, args ...string) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", fmt.Errorf("rex backend requires macOS")
	}
	if len(args) == 0 {
		return "", fmt.Errorf("rex command is required")
	}
	path, err := b.resolveExecutable()
	if err != nil {
		return "", err
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, backendCommandTimeout)
		defer cancel()
	}
	deadline, _ := ctx.Deadline()
	timeout := max(time.Until(deadline).Milliseconds(), 1)
	cmd := exec.CommandContext(ctx, path, append([]string{"--autostart=false", "--timeout", fmt.Sprintf("%dms", timeout)}, args...)...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("rex %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func (b *RexBackend) resolveExecutable() (string, error) {
	if b.binary != "" {
		return filepath.Clean(b.binary), nil
	}
	return b.cli.Resolve()
}

// RexLocator finds the CLI of the running Rex installation. Nil fields use the OS.
type RexLocator struct {
	Getenv       func(string) string
	LookPath     func(string) (string, error)
	UserHomeDir  func() (string, error)
	IsExecutable func(string) bool
}

func (l RexLocator) Resolve() (string, error) {
	getenv := l.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	lookPath := l.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	userHomeDir := l.UserHomeDir
	if userHomeDir == nil {
		userHomeDir = os.UserHomeDir
	}
	if dir := strings.TrimSpace(getenv("REX_BIN_DIR")); dir != "" {
		path := filepath.Join(dir, "rex")
		if l.Executable(path) {
			return filepath.Clean(path), nil
		}
	}
	if path, err := lookPath("rex"); err == nil {
		return filepath.Clean(path), nil
	}
	if home, err := userHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		path := filepath.Join(home, "Library", "Application Support", "com.superlogical.rex", "RexServer", "Versions", "Current", "Rex Server.app", "Contents", "MacOS", "rex")
		if l.Executable(path) {
			return filepath.Clean(path), nil
		}
	}
	return "", errors.New("rex CLI not found")
}

func (l RexLocator) Executable(path string) bool {
	if l.IsExecutable != nil {
		return l.IsExecutable(path)
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode().Perm()&0o111 != 0
}

// rexBoundHost is the server host id a binding records, or "".
func rexBoundHost(binding BindingRecord) string {
	return rexUnownedResource(binding, rexHostPrefix)
}

// rexRestartedFrom is the server generation an adoption moved the binding
// from, or "" for a binding no adoption wrote.
func rexRestartedFrom(binding BindingRecord) string {
	from := rexUnownedResource(binding, rexRestartedPrefix)
	if !validUUID(from) {
		return ""
	}
	return strings.ToLower(from)
}

func rexUnownedResource(binding BindingRecord, prefix string) string {
	for _, resource := range binding.Resources.Resources {
		if value, ok := strings.CutPrefix(resource.OpaqueID, prefix); ok && resource.Agent == "" {
			return value
		}
	}
	return ""
}
