package launch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const rexLiveStubMarker = "AMQ_REX_LIVE_STUB"

// rexLiveStub prints one marker line naming the handle after --me, the
// Program Resume token it received and its own pid, then its arguments, and stays alive so the
// pane can be inspected. It exits once the file <stub>.stop-<handle> exists.
const rexLiveStub = `#!/bin/sh
me=
prev=
for arg do
  if [ "$prev" = "--me" ]; then me=$arg; fi
  prev=$arg
done
printf '` + rexLiveStubMarker + ` me=%s token=[%s] pid=%s\n' "$me" "${OSC7577_TOKEN-unset}" "$$"
printf 'args: %s\n' "$*"
n=0
while [ $n -lt 1500 ] && [ ! -e "$0.stop-$me" ]; do
  sleep 0.2
  n=$((n+1))
done
`

// rexLiveExitedScript reports whether the program of one pane has exited.
const rexLiveExitedScript = `local a = rex.args
local attached, err = rex.call("session.attach", {session_id = a.session})
if not attached then return {error = "session.attach: " .. tostring(err)} end
local process, err = rex.call("com.superlogical.terminal.process", {session_id = a.session, block_id = a.block})
if not process then return {error = "process: " .. tostring(err)} end
return {exited = process.last_exit ~= nil}
`

// rexLiveDetachScript takes one pane out of its tab without closing it.
const rexLiveDetachScript = `local a = rex.args
local attached, err = rex.call("session.attach", {session_id = a.session})
if not attached then return {error = "session.attach: " .. tostring(err)} end
local result, err = rex.call("session.detach_block", {session_id = a.session, block_id = a.block})
if not result then return {error = "session.detach_block: " .. tostring(err)} end
return {detached = true}
`

// rexLiveNoSessionList makes the script that follows it see a session.list
// answer without its sessions member.
const rexLiveNoSessionList = `local call = rex.call
rex.call = function(method, params)
  if method == "session.list" then return {} end
  return call(method, params)
end
`

// TestRexLiveLifecycle drives a real Rex server through Create, Inspect,
// Reclaim, an incomplete session list, the replacement of an exited pane, a
// renamed tab, a user's pane, a detached pane, and Close. It must run inside a pane
// of a scratch Rex session; it opens one tab there and closes everything it
// opened, also on failure.
func TestRexLiveLifecycle(t *testing.T) {
	if os.Getenv("AMQ_REX_LIVE") != "1" {
		t.Skip("set AMQ_REX_LIVE=1 to run the real Rex lifecycle proof from a pane of a scratch Rex session")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("the Rex launcher requires macOS")
	}
	if strings.TrimSpace(os.Getenv("REX_BLOCK")) == "" {
		t.Skip("REX_BLOCK is unset; run this proof from a pane of a scratch Rex session")
	}
	rexPath, err := RexLocator{}.Resolve()
	if err != nil {
		t.Skipf("rex CLI is unavailable: %v", err)
	}
	req := rexCreateRequest(t)
	req.AMQPath = filepath.Join(t.TempDir(), "amq")
	if err := os.WriteFile(req.AMQPath, []byte(rexLiveStub), 0o700); err != nil {
		t.Fatal(err)
	}
	backend := NewRexBackend("")

	detect := backend.Detect()
	if !detect.Available {
		t.Fatalf("Detect = %#v", detect)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	probe, err := backend.probe(ctx)
	cancel()
	if err != nil || probe.SessionID == nil {
		t.Fatalf("probe = %#v, %v", probe, err)
	}
	session := *probe.SessionID
	name, err := rexWindowName(req.ProjectRoot, req.Session, req.Plan.Agents[0].LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	renamed := name + "-renamed"
	var tabID string
	var blocks []string
	t.Cleanup(func() { rexLiveCloseTabs(t, rexPath, backend, tabID, blocks, name, renamed) })

	activeBefore := rexLiveActiveWindow(t, backend, session)
	created, err := backend.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	if created.Outcome != OutcomeCreated || len(created.Binding.Resources.Resources) != 4 ||
		!strings.HasPrefix(created.Binding.Resources.Resources[3].OpaqueID, rexHostPrefix) {
		t.Fatalf("Create = %#v; want the tab, two panes and the server host id", created)
	}
	t.Logf("binding records %s", created.Binding.Resources.Resources[3].OpaqueID)
	tabID, _, err = parseRexWindowResource(created.Binding)
	if err != nil {
		t.Fatalf("tab resource: %v", err)
	}
	blocks, err = rexBoundBlocks(created.Binding)
	if err != nil || len(blocks) != len(req.Plan.Agents) {
		t.Fatalf("pane resources = %v, %v", blocks, err)
	}
	if active := rexLiveActiveWindow(t, backend, session); active != activeBefore {
		t.Fatalf("Create focused the new tab: active window %s, was %s", active, activeBefore)
	}

	for i, agent := range req.Plan.Agents {
		want := rexLiveStubMarker + " me=" + agent.Handle + " token=[]"
		screen := rexLiveWaitScreen(t, rexPath, session, blocks[i], want)
		for _, other := range req.Plan.Agents {
			if other.Handle != agent.Handle && strings.Contains(screen, rexLiveStubMarker+" me="+other.Handle+" ") {
				t.Fatalf("pane %s for %s ran the command of %s:\n%s", blocks[i], agent.Handle, other.Handle, screen)
			}
		}
	}

	inspected, err := backend.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectPresent {
		t.Fatalf("Inspect = %#v, %v", inspected, err)
	}
	journal := rexJournal(t, req, &created.Binding, JournalIntent)
	reclaimed, err := backend.Reclaim(ReclaimRequest{Context: context.Background(), Journal: journal, Root: req.Root})
	if err != nil || reclaimed.Status != ReclaimAdoptable || !reflect.DeepEqual(reclaimed.Binding, created.Binding) {
		t.Fatalf("Reclaim = %#v, %v; want binding %#v", reclaimed, err, created.Binding)
	}

	// The inventory script runs only on a real server. An answer without its
	// sessions list is an error there, not a server with no sessions.
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	incomplete, err := backend.script(ctx, rexLiveNoSessionList+rexInventoryScript, struct{}{})
	cancel()
	if err != nil || !strings.Contains(string(incomplete), "no sessions list") {
		t.Fatalf("inventory of an incomplete session list = %s, %v", incomplete, err)
	}

	// An agent that exits leaves its pane, so the layout still reads as present.
	if err := os.WriteFile(req.AMQPath+".stop-"+req.Plan.Agents[0].Handle, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rexLiveWaitExited(t, backend, session, blocks[0])
	// The process script reads that pane as exited, which it does only when
	// Rex reports last_exit and neither a child nor a foreground process.
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	exitedRead, err := backend.paneProcesses(ctx, strings.TrimPrefix(detect.InstanceIdentity, rexInstancePrefix), session, []string{blocks[0]})
	cancel()
	if err != nil || !exitedRead[blocks[0]].exited || exitedRead[blocks[0]].child != 0 {
		t.Fatalf("process read of exited pane %s = %#v, %v", blocks[0], exitedRead, err)
	}
	inspected, err = backend.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectPresent {
		t.Fatalf("Inspect after an agent exited = %#v, %v", inspected, err)
	}

	// The exited pane is replaced in its place by a new pane that runs the
	// seat's command: the tab keeps its layout and only the pane id changes.
	if err := os.Remove(req.AMQPath + ".stop-" + req.Plan.Agents[0].Handle); err != nil {
		t.Fatal(err)
	}
	exited := blocks[0]
	viewBefore := rexLiveTabView(t, backend, tabID)
	block, err := rexAgentBlock(req, req.Plan.Agents[0])
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	replacement, err := backend.replacePane(ctx, strings.TrimPrefix(detect.InstanceIdentity, rexInstancePrefix), session, tabID, false, slices.Clone(blocks), exited, false, block)
	cancel()
	if err != nil || replacement == exited {
		t.Fatalf("replace pane %s = %q, %v", exited, replacement, err)
	}
	blocks[0] = replacement
	created.Binding.Resources.Resources[1].OpaqueID = rexBlockPrefix + replacement
	journal = rexJournal(t, req, &created.Binding, JournalIntent)
	screen := rexLiveWaitScreen(t, rexPath, session, replacement, rexLiveStubMarker+" me="+req.Plan.Agents[0].Handle+" token=[]")
	inspected, err = backend.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectPresent {
		t.Fatalf("Inspect after the replacement = %#v, %v", inspected, err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	panes, err := backend.paneProcesses(ctx, strings.TrimPrefix(detect.InstanceIdentity, rexInstancePrefix), session, []string{replacement})
	cancel()
	if err != nil || panes[replacement].exited || panes[replacement].child <= 0 {
		t.Fatalf("replacement pane process = %#v, %v", panes, err)
	}
	// The process the pane's command became descends from the child Rex
	// reports for the pane, as the replacement proof requires.
	match := regexp.MustCompile(rexLiveStubMarker + ` me=\S+ token=\[\] pid=(\d+)`).FindStringSubmatch(screen)
	if match == nil {
		t.Fatalf("replacement pane printed no pid:\n%s", screen)
	}
	stubPID, _ := strconv.Atoi(match[1])
	child, err := HolderOf(panes[replacement].child)
	if err != nil || !ProcessRunsUnder(stubPID, child) {
		t.Fatalf("stub pid %d does not run under pane child %d: %v", stubPID, panes[replacement].child, err)
	}
	if viewAfter := rexLiveTabView(t, backend, tabID); viewAfter != strings.ReplaceAll(viewBefore, exited, replacement) {
		t.Fatalf("the tab changed beyond the pane id:\nbefore %s\nafter  %s", viewBefore, viewAfter)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	_, err = backend.replacePane(ctx, strings.TrimPrefix(detect.InstanceIdentity, rexInstancePrefix), session, tabID, false, slices.Clone(blocks), replacement, false, block)
	cancel()
	var unchanged *rexNoChangeError
	if !errors.As(err, &unchanged) {
		t.Fatalf("replacing a running pane = %v, want a refusal that changed nothing", err)
	}
	// Another generation, and a pane set that is not the tab's, refuse before
	// any change.
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	_, err = backend.replacePane(ctx, "019c5a10-75d8-7eef-8db7-ffffffffffff", session, tabID, false, slices.Clone(blocks), replacement, false, block)
	cancel()
	if !errors.As(err, &unchanged) || !strings.Contains(err.Error(), "generation") {
		t.Fatalf("replacement on another generation = %v, want a refusal that changed nothing", err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	_, err = backend.replacePane(ctx, strings.TrimPrefix(detect.InstanceIdentity, rexInstancePrefix), session, tabID, false, blocks[1:], blocks[1], false, block)
	cancel()
	if !errors.As(err, &unchanged) || !strings.Contains(err.Error(), "bound tab changed") {
		t.Fatalf("replacement with a pane set missing %s = %v, want a refusal that changed nothing", blocks[0], err)
	}
	if view := rexLiveTabView(t, backend, tabID); view != strings.ReplaceAll(viewBefore, exited, replacement) {
		t.Fatalf("a refused replacement changed the tab:\n%s", view)
	}

	// A plain shell pane is what Rex restores each pane to after a restart: a
	// login shell at its prompt. The restored-pane path refuses it while a
	// program runs at the prompt and replaces it in place once it is idle.
	instance := strings.TrimPrefix(detect.InstanceIdentity, rexInstancePrefix)
	shellRaw := rexLiveRun(t, rexPath, "split", "-s", "session:"+session, "-b", "block:"+blocks[1], "--focus=false", "--label", "shell", "--json")
	var shellSplit struct {
		BlockIDs []string `json:"block_ids"`
	}
	if err := json.Unmarshal([]byte(shellRaw), &shellSplit); err != nil || len(shellSplit.BlockIDs) != 1 {
		t.Fatalf("shell pane split = %s, %v", shellRaw, err)
	}
	shellPane, err := parseRexID(shellSplit.BlockIDs[0], "block")
	if err != nil {
		t.Fatal(err)
	}
	withShell := append(slices.Clone(blocks), shellPane)
	rexLiveWaitIdle(t, backend, instance, session, shellPane, true)
	rexLiveWrite(t, backend, session, shellPane, "sleep 30\n")
	rexLiveWaitIdle(t, backend, instance, session, shellPane, false)
	shellView := rexLiveTabView(t, backend, tabID)
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	_, err = backend.replacePane(ctx, instance, session, tabID, false, withShell, shellPane, true, block)
	cancel()
	if !errors.As(err, &unchanged) || !strings.Contains(err.Error(), "runs a program") || rexLiveTabView(t, backend, tabID) != shellView {
		t.Fatalf("restored-pane replacement of a busy shell = %v, want a refusal that changed nothing", err)
	}
	rexLiveWrite(t, backend, session, shellPane, "\u0003")
	rexLiveWaitIdle(t, backend, instance, session, shellPane, true)
	shellView = rexLiveTabView(t, backend, tabID)
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	fromShell, err := backend.replacePane(ctx, instance, session, tabID, false, withShell, shellPane, true, block)
	cancel()
	if err != nil {
		t.Fatalf("restored-pane replacement of an idle shell: %v", err)
	}
	rexLiveWaitScreen(t, rexPath, session, fromShell, rexLiveStubMarker+" me="+req.Plan.Agents[0].Handle+" token=[]")
	want := strings.ReplaceAll(strings.ReplaceAll(shellView, shellPane, fromShell), `"label":"shell"`, `"label":"`+req.Plan.Agents[0].Handle+`"`)
	if got := rexLiveTabView(t, backend, tabID); got != want {
		t.Fatalf("the shell pane was not replaced in place:\nbefore %s\nafter  %s", shellView, got)
	}
	rexLiveRun(t, rexPath, "block", "close", "-s", "session:"+session, "block:"+fromShell)

	rexLiveRun(t, rexPath, "window", "rename", "-s", "session:"+session, "window:"+tabID, renamed)
	reclaimed, err = backend.Reclaim(ReclaimRequest{Context: context.Background(), Journal: journal, Root: req.Root})
	if err != nil || reclaimed.Status == ReclaimAbsent || reclaimed.Status == ReclaimAdoptable {
		t.Fatalf("Reclaim of a renamed tab = %#v, %v; want neither absent nor adoptable", reclaimed, err)
	}

	raw := rexLiveRun(t, rexPath, "split", "-s", "session:"+session, "-b", "block:"+blocks[0], "--focus=false", "--label", "user", "--json")
	var split struct {
		BlockIDs []string `json:"block_ids"`
	}
	if err := json.Unmarshal([]byte(raw), &split); err != nil || len(split.BlockIDs) != 1 {
		t.Fatalf("user pane split = %s, %v", raw, err)
	}
	userPane, err := parseRexID(split.BlockIDs[0], "block")
	if err != nil {
		t.Fatal(err)
	}

	// A pane detached from its tab keeps running: the layout is neither present
	// nor absent, and Close preserves every pane.
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	detached, err := backend.script(ctx, rexLiveDetachScript, map[string]string{"session": "session:" + session, "block": "block:" + blocks[1]})
	cancel()
	if err != nil || !strings.Contains(string(detached), `"detached"`) {
		t.Fatalf("detach pane %s: %s, %v", blocks[1], detached, err)
	}
	inspected, err = backend.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectUnknown {
		t.Fatalf("Inspect with a detached pane = %#v, %v", inspected, err)
	}

	closedResult, err := backend.Close(CloseRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || closedResult.Outcome != OutcomeActionRequired {
		t.Fatalf("Close = %#v, %v", closedResult, err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	inv, err := backend.inventory(ctx)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	if _, alive := inv.sessionOf(userPane); !alive {
		t.Fatalf("Close closed the user's pane %s", userPane)
	}
	if inv.live(blocks) != len(blocks) {
		t.Fatalf("Close changed the mismatched layout: %v", blocks)
	}

	for _, id := range append(slices.Clone(blocks), userPane) {
		rexLiveRun(t, rexPath, "block", "close", "-s", "session:"+session, "block:"+id)
	}
	inspected, err = backend.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectAbsent {
		t.Fatalf("Inspect after close = %#v, %v", inspected, err)
	}
}

// rexLiveWriteScript sends data to one pane as if typed.
const rexLiveWriteScript = `local a = rex.args
local attached, err = rex.call("session.attach", {session_id = a.session})
if not attached then return {error = "session.attach: " .. tostring(err)} end
local written, err = rex.call("com.superlogical.terminal.write", {session_id = a.session, block_id = a.block, args = {data = a.data}})
if not written then return {error = "com.superlogical.terminal.write: " .. tostring(err)} end
return {written = true}
`

func rexLiveWrite(t *testing.T, backend *RexBackend, session, block, data string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := backend.script(ctx, rexLiveWriteScript, map[string]string{"session": "session:" + session, "block": "block:" + block, "data": data})
	if err != nil || !strings.Contains(string(raw), `"written"`) {
		t.Fatalf("write to pane %s: %s, %v", block, raw, err)
	}
}

// rexLiveWaitIdle polls until the pane reads as a login shell at its prompt,
// or as anything else when idle is false.
func rexLiveWaitIdle(t *testing.T, backend *RexBackend, instance, session, block string, idle bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		panes, err := backend.paneProcesses(ctx, instance, session, []string{block})
		cancel()
		if err != nil {
			t.Fatalf("process read of pane %s: %v", block, err)
		}
		if panes[block].idle == idle {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pane %s never read as idle=%v: %#v", block, idle, panes[block])
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// TestRexLiveRestartAdoption asks a real Rex server, read only, whether the
// binding of a layout created before the server restarted is the same layout
// now, and logs how each bound pane reads. It changes nothing.
func TestRexLiveRestartAdoption(t *testing.T) {
	if os.Getenv("AMQ_REX_LIVE_RESTART") != "1" {
		t.Skip("set AMQ_REX_LIVE_RESTART=1 with AMQ_REX_LIVE_ROOT, AMQ_REX_LIVE_PROJECT and AMQ_REX_LIVE_SESSION to ask about a layout created before a restart")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("the Rex launcher requires macOS")
	}
	rootPath, project, session := os.Getenv("AMQ_REX_LIVE_ROOT"), os.Getenv("AMQ_REX_LIVE_PROJECT"), os.Getenv("AMQ_REX_LIVE_SESSION")
	if rootPath == "" || project == "" || session == "" {
		t.Fatal("AMQ_REX_LIVE_ROOT (the session root), AMQ_REX_LIVE_PROJECT and AMQ_REX_LIVE_SESSION are required")
	}
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	binding, err := LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	backend := NewRexBackend("")
	detect := backend.Detect()
	if !detect.Available {
		t.Fatalf("Detect = %#v", detect)
	}
	if binding.InstanceIdentity == detect.InstanceIdentity {
		t.Fatal("the server did not restart; this test proves nothing")
	}
	t.Logf("binding generation %s, server generation %s", binding.InstanceIdentity, detect.InstanceIdentity)
	request := ReconcileRequest{Context: context.Background(), Root: root, ProjectRoot: project, Session: session}
	adopted, why, same := backend.sameLayoutAfterRestart(request, binding, detect.InstanceIdentity)
	if !same {
		t.Fatalf("not the same layout after a restart: %s", why)
	}
	t.Logf("same layout; adopted binding resources %v", adopted.Resources.Resources)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	inv, err := backend.inventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bound, _ := rexBoundBlocks(binding)
	sessionID, ok := inv.sessionOf(bound[0])
	if !ok {
		t.Fatalf("pane %s is not in the inventory", bound[0])
	}
	panes, err := backend.paneProcesses(ctx, inv.Instance, sessionID, bound)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range bound {
		t.Logf("pane %s: idle login shell %v, exited %v, processes %v", id, panes[id].idle, panes[id].exited, panes[id].pids)
	}
}

// rexLiveTabView is the view of one tab as JSON with every revision counter
// removed, so two reads of an unchanged tab are equal.
func rexLiveTabView(t *testing.T, backend *RexBackend, tabID string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := backend.script(ctx, rexInventoryScript, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Sessions []struct {
			View struct {
				Windows []map[string]any `json:"windows"`
			} `json:"view"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	var strip func(any) any
	strip = func(value any) any {
		switch v := value.(type) {
		case map[string]any:
			delete(v, "revision")
			for key, item := range v {
				v[key] = strip(item)
			}
		case []any:
			for i, item := range v {
				v[i] = strip(item)
			}
		}
		return value
	}
	for _, s := range parsed.Sessions {
		for _, window := range s.View.Windows {
			if window["window_id"] == "window:"+tabID {
				out, err := json.Marshal(strip(window))
				if err != nil {
					t.Fatal(err)
				}
				return string(out)
			}
		}
	}
	t.Fatalf("tab %s is not in the inventory", tabID)
	return ""
}

func rexLiveRun(t *testing.T, rexPath string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, rexPath, append([]string{"--autostart=false"}, args...)...).Output()
	if err != nil {
		t.Fatalf("rex %v: %v", args, err)
	}
	return string(out)
}

// rexLiveActiveWindow returns the active tab of session.
func rexLiveActiveWindow(t *testing.T, backend *RexBackend, session string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := backend.script(ctx, rexInventoryScript, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Sessions []struct {
			View struct {
				SessionID      string `json:"session_id"`
				ActiveWindowID string `json:"active_window_id"`
			} `json:"view"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	for _, s := range parsed.Sessions {
		if s.View.SessionID == "session:"+session {
			return s.View.ActiveWindowID
		}
	}
	t.Fatalf("session %s is not in the inventory", session)
	return ""
}

// rexLiveCloseTabs closes every pane of the tab this test created, found by
// its id or by either label the test gave it, and the panes it detached.
func rexLiveCloseTabs(t *testing.T, rexPath string, backend *RexBackend, tabID string, blocks []string, labels ...string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	inv, err := backend.inventory(ctx)
	if err != nil {
		t.Logf("cleanup inventory: %v; close the tab named %s by hand", err, labels[0])
		return
	}
	for _, window := range inv.Windows {
		if (tabID == "" || window.ID != tabID) && !slices.Contains(labels, window.Label) {
			continue
		}
		args := []string{"--autostart=false", "block", "close", "-s", "session:" + window.Session}
		for _, block := range window.Blocks {
			args = append(args, "block:"+block)
		}
		if out, err := exec.CommandContext(ctx, rexPath, args...).CombinedOutput(); err != nil {
			t.Logf("cleanup close of tab %s: %v: %s", window.ID, err, out)
		}
	}
	for _, block := range blocks {
		if session, detached := inv.Detached[block]; detached {
			if out, err := exec.CommandContext(ctx, rexPath, "--autostart=false", "block", "close", "-s", "session:"+session, "block:"+block).CombinedOutput(); err != nil {
				t.Logf("cleanup close of detached pane %s: %v: %s", block, err, out)
			}
		}
	}
}

// rexLiveWaitExited polls until the program of one pane has exited. A pane that
// Rex closed on exit fails the call.
func rexLiveWaitExited(t *testing.T, backend *RexBackend, session, block string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		raw, err := backend.script(ctx, rexLiveExitedScript, map[string]string{"session": "session:" + session, "block": "block:" + block})
		cancel()
		var parsed struct {
			Error  string `json:"error"`
			Exited bool   `json:"exited"`
		}
		if err == nil {
			err = json.Unmarshal(raw, &parsed)
		}
		if err != nil || parsed.Error != "" {
			t.Fatalf("pane %s after its program was told to exit: %v %s", block, err, parsed.Error)
		}
		if parsed.Exited {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the program of pane %s never exited", block)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// rexLiveWaitScreen polls one pane's screen until it contains want.
func rexLiveWaitScreen(t *testing.T, rexPath, session, block, want string) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var screen string
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		out, err := exec.CommandContext(ctx, rexPath, "--autostart=false", "capture", "-s", "session:"+session, "-b", "block:"+block, "--trim").CombinedOutput()
		cancel()
		screen = string(out)
		if err == nil && strings.Contains(screen, want) {
			return screen
		}
		if time.Now().After(deadline) {
			t.Fatalf("pane %s never showed %q (last capture error %v):\n%s", block, want, err, screen)
		}
		time.Sleep(250 * time.Millisecond)
	}
}
