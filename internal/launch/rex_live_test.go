package launch

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const rexLiveStubMarker = "AMQ_REX_LIVE_STUB"

// rexLiveStub prints one marker line naming the handle after --me and the
// Program Resume token it received, then its arguments, and stays alive so the
// pane can be inspected. It exits once the file <stub>.stop-<handle> exists.
const rexLiveStub = `#!/bin/sh
me=
prev=
for arg do
  if [ "$prev" = "--me" ]; then me=$arg; fi
  prev=$arg
done
printf '` + rexLiveStubMarker + ` me=%s token=[%s]\n' "$me" "${OSC7577_TOKEN-unset}"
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
// Reclaim, an incomplete session list, a renamed tab, a user's pane, a
// detached pane, and Close. It must run inside a pane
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
	if created.Outcome != OutcomeCreated || len(created.Binding.Resources.Resources) != 3 {
		t.Fatalf("Create = %#v", created)
	}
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
	inspected, err = backend.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectPresent {
		t.Fatalf("Inspect after an agent exited = %#v, %v", inspected, err)
	}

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
	// nor absent, and Close still closes that pane.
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
	if err != nil || closedResult.Outcome != OutcomeClosed {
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
	if inv.live(blocks) != 0 {
		t.Fatalf("owned panes survived Close: %v", blocks)
	}

	rexLiveRun(t, rexPath, "block", "close", "-s", "session:"+session, "block:"+userPane)
	inspected, err = backend.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectAbsent {
		t.Fatalf("Inspect after close = %#v, %v", inspected, err)
	}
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
