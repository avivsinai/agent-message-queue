package launch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// fakeRex models one Rex server behind the run seam: whoami, the inventory
// script, and the guarded script with the methods the backend calls.
type fakeRexPane struct {
	ID          string
	Label       string
	Creator     string
	Command     []string
	Cwd         string
	Interactive bool
	KeptOnExit  bool
}

type fakeRexWindow struct {
	ID         string
	Label      string
	Panes      []fakeRexPane
	Directions []string
	Ratios     []float64
}

type fakeRexSession struct {
	ID      string
	Windows []*fakeRexWindow
}

type fakeRex struct {
	t        *testing.T
	instance string
	outside  bool
	sessions []*fakeRexSession
	// calls lists "whoami", "inventory", or "guarded <method>" in order.
	calls         []string
	seq           int
	whoamiErr     error
	inventoryErr  error
	beforeGuarded func()
	// lostReply performs the named method, then fails the call as a lost reply.
	lostReply string
	focused   string
}

type fakeRexLayoutNode struct {
	Block *struct {
		Flavor  string
		Label   string
		Options struct {
			Command     []string
			Cwd         string
			Interactive bool
			Exit        *struct {
				OnCompletion *bool `json:"on_completion"`
			}
		}
	}
	Split *struct {
		Direction string
		Ratio     float64
		Before    fakeRexLayoutNode
		After     fakeRexLayoutNode
	}
}

func (f *fakeRex) nextID(kind string) string {
	f.seq++
	return fmt.Sprintf("%s:019c5a10-75d8-7eef-8db7-%012x", kind, f.seq)
}

func (f *fakeRex) emit(value any) (string, error) {
	raw, err := json.Marshal(value)
	return string(raw), err
}

func (f *fakeRex) run(_ context.Context, stdin string, args ...string) (string, error) {
	f.t.Helper()
	if slices.Contains(args, "--autostart=false") {
		f.t.Fatalf("run seam must receive command args without runner flags: %v", args)
	}
	if reflect.DeepEqual(args, []string{"whoami", "--json"}) && stdin == "" {
		f.calls = append(f.calls, "whoami")
		if f.whoamiErr != nil {
			return "", f.whoamiErr
		}
		value := map[string]any{"instance_id": f.instance, "api_revision": 24, "rex_version": "0.1.0-preview.25"}
		if !f.outside {
			first := f.sessions[0].Windows[0]
			value["session_id"], value["window_id"], value["block_id"] = f.sessions[0].ID, first.ID, first.Panes[0].ID
		}
		return f.emit(value)
	}
	if len(args) != 6 || args[0] != "do" || args[1] != "-e" || args[3] != "--args" || args[4] != "-" || args[5] != "--json" {
		f.t.Fatalf("unknown rex call: %v", args)
	}
	switch args[2] {
	case rexInventoryScript:
		f.calls = append(f.calls, "inventory")
		if f.inventoryErr != nil {
			return "", f.inventoryErr
		}
		return f.emit(map[string]any{"instance_id": f.instance, "api_revision": 24, "sessions": f.views()})
	case rexGuardedScript:
		return f.guarded(stdin)
	}
	f.t.Fatalf("unknown rex script: %q", args[2])
	return "", nil
}

func (f *fakeRex) views() []any {
	views := make([]any, 0, len(f.sessions))
	for _, s := range f.sessions {
		windows := make([]any, 0, len(s.Windows))
		for _, w := range s.Windows {
			blocks := make([]any, 0, len(w.Panes))
			for _, p := range w.Panes {
				blocks = append(blocks, map[string]any{"block_id": p.ID, "label": p.Label, "creator_name": p.Creator, "flavor": p.Creator + ".shell"})
			}
			windows = append(windows, map[string]any{"window_id": w.ID, "label": w.Label, "layers": []any{map[string]any{"kind": "tiled", "blocks": blocks}}})
		}
		views = append(views, map[string]any{"session_id": s.ID, "label": "existing", "revision": 1, "windows": windows})
	}
	return views
}

func (f *fakeRex) guarded(stdin string) (string, error) {
	f.t.Helper()
	var call struct {
		Instance string          `json:"instance"`
		Session  string          `json:"session"`
		Method   string          `json:"method"`
		Params   json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal([]byte(stdin), &call); err != nil {
		f.t.Fatalf("guarded args %q: %v", stdin, err)
	}
	f.calls = append(f.calls, "guarded "+call.Method)
	if f.beforeGuarded != nil {
		f.beforeGuarded()
		f.beforeGuarded = nil
	}
	if call.Instance != f.instance {
		return f.emit(map[string]any{"instance_id": f.instance, "refused": "generation"})
	}
	var session *fakeRexSession
	for _, s := range f.sessions {
		if s.ID == call.Session {
			session = s
		}
	}
	if session == nil {
		return f.emit(map[string]any{"instance_id": f.instance, "error": "session.attach: session not found (status=404 code=not_found)"})
	}
	var params struct {
		SessionID   string            `json:"session_id"`
		BlockID     string            `json:"block_id"`
		WindowLabel string            `json:"window_label"`
		Focus       *bool             `json:"focus"`
		Layout      fakeRexLayoutNode `json:"layout"`
	}
	if err := json.Unmarshal(call.Params, &params); err != nil || params.SessionID != call.Session {
		f.t.Fatalf("%s params %s: %v", call.Method, call.Params, err)
	}
	var result any
	switch call.Method {
	case "session.new_window":
		if params.Focus == nil || *params.Focus {
			f.t.Fatalf("session.new_window must not focus the new tab: %s", call.Params)
		}
		window := &fakeRexWindow{ID: f.nextID("window"), Label: params.WindowLabel}
		f.addLayout(window, params.Layout)
		session.Windows = append(session.Windows, window)
		ids := make([]string, 0, len(window.Panes))
		for _, p := range window.Panes {
			ids = append(ids, p.ID)
		}
		result = map[string]any{"window_id": window.ID, "block_ids": ids, "revision": 2}
	case "block.close":
		if !f.removePane(session, params.BlockID) {
			return f.emit(map[string]any{"instance_id": f.instance, "error": fmt.Sprintf(`block.close: stream response "control-6" failed: block not found: %s (status=404 code=not_found)`, params.BlockID)})
		}
		result = map[string]any{}
	case "session.focus_block":
		f.focused = params.BlockID
		result = map[string]any{}
	default:
		f.t.Fatalf("unknown guarded method %q", call.Method)
	}
	if call.Method == f.lostReply {
		return "", errors.New("rex do: signal: killed")
	}
	return f.emit(map[string]any{"instance_id": f.instance, "result": result})
}

func (f *fakeRex) addLayout(window *fakeRexWindow, node fakeRexLayoutNode) {
	if node.Split != nil {
		window.Directions = append(window.Directions, node.Split.Direction)
		window.Ratios = append(window.Ratios, node.Split.Ratio)
		f.addLayout(window, node.Split.Before)
		f.addLayout(window, node.Split.After)
		return
	}
	if node.Block == nil || node.Block.Flavor != rexTerminalCreator+".shell" {
		f.t.Fatalf("layout node is not a terminal block: %#v", node)
	}
	exit := node.Block.Options.Exit
	window.Panes = append(window.Panes, fakeRexPane{ID: f.nextID("block"), Label: node.Block.Label, Creator: rexTerminalCreator,
		Command: node.Block.Options.Command, Cwd: node.Block.Options.Cwd, Interactive: node.Block.Options.Interactive,
		KeptOnExit: exit != nil && exit.OnCompletion != nil && !*exit.OnCompletion})
}

func (f *fakeRex) removePane(session *fakeRexSession, id string) bool {
	for wi, w := range session.Windows {
		for pi, p := range w.Panes {
			if p.ID != id {
				continue
			}
			w.Panes = slices.Delete(w.Panes, pi, pi+1)
			if len(w.Panes) == 0 {
				session.Windows = slices.Delete(session.Windows, wi, wi+1)
			}
			return true
		}
	}
	return false
}

// launched returns the one tab the backend created.
func (f *fakeRex) launched() *fakeRexWindow {
	f.t.Helper()
	for _, s := range f.sessions {
		for _, w := range s.Windows {
			if strings.HasPrefix(w.Label, "amq-") {
				return w
			}
		}
	}
	f.t.Fatal("no launched rex tab")
	return nil
}

func newFakeRexBackend(t *testing.T) (*RexBackend, *fakeRex) {
	t.Helper()
	f := &fakeRex{t: t, instance: "019c5a10-75d8-7eef-8db7-eeeeeeeeeeee"}
	for range 2 {
		f.sessions = append(f.sessions, &fakeRexSession{ID: f.nextID("session"), Windows: []*fakeRexWindow{{ID: f.nextID("window"), Label: "existing",
			Panes: []fakeRexPane{{ID: f.nextID("block"), Label: "shell", Creator: rexTerminalCreator}, {ID: f.nextID("block"), Label: "notes", Creator: "other.app"}}}}})
	}
	b := NewRexBackend("")
	b.run = f.run
	b.hostname = func() (string, error) { return "host.test", nil }
	return b, f
}

func rexCreateRequest(t *testing.T) CreateRequest {
	t.Helper()
	_, root := harnessRoot(t)
	project := t.TempDir()
	amq := filepath.Join(t.TempDir(), "amq")
	if err := os.WriteFile(amq, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	nonce := "019c5a10-75d8-7eef-8db7-5ee77f70e7a5"
	return CreateRequest{Root: root, ProjectRoot: project, Session: "collab", AMQPath: amq,
		Plan: Plan{Version: PlanVersion, Agents: []AgentPlan{
			{Handle: "claude", Argv: []string{"claude"}, Cwd: project, AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh, LaunchNonce: nonce, ConversationID: "019c5a10-75d8-7eef-8db7-5ee77f70e7a6"},
			{Handle: "codex", Argv: []string{"codex"}, Cwd: project, AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh, LaunchNonce: nonce, ConversationID: "019c5a10-75d8-7eef-8db7-5ee77f70e7a7"},
		}}}
}

// rexJournal is the journal of req's launch. A created journal carries the
// binding; an intent journal carries it as the candidate, or nothing.
func rexJournal(t *testing.T, req CreateRequest, binding *BindingRecord, phase JournalPhase) LaunchJournal {
	t.Helper()
	journal := LaunchJournal{Phase: phase, ProjectIdentity: req.ProjectRoot, Session: req.Session, Plan: req.Plan,
		LaunchNonce: req.Plan.Agents[0].LaunchNonce, HostIdentity: "host.test", InstanceIdentity: rexInstancePrefix + "019c5a10-75d8-7eef-8db7-eeeeeeeeeeee",
		Backend: LauncherRex, Profile: RexProfile().Identity()}
	if binding != nil {
		journal.HostIdentity, journal.InstanceIdentity, journal.Placement = binding.HostIdentity, binding.InstanceIdentity, binding.Placement
		if phase == JournalCreated {
			journal.Binding = binding
		} else {
			journal.CandidateBinding = binding
		}
	}
	var err error
	journal.RootIdentity, err = canonicalIdentity(req.Root.Base())
	if err != nil {
		t.Fatal(err)
	}
	journal.RootPhysical, err = fsq.StableTreeIdentityInfo(req.Root.FileInfo())
	if err != nil {
		t.Fatal(err)
	}
	return journal
}

func TestRexBackendLifecycleAndRecovery(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	detect := b.Detect()
	if !detect.Available || detect.Profile.Identity() != "rex/darwin/v1" || detect.InstanceIdentity != rexInstancePrefix+f.instance {
		t.Fatalf("Detect = %#v", detect)
	}
	if err := detect.Validate(); err != nil {
		t.Fatal(err)
	}
	var persisted []BindingRecord
	req.PersistCandidate = func(binding BindingRecord) error {
		persisted = append(persisted, binding)
		return nil
	}
	created, err := b.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	if created.Outcome != OutcomeCreated || len(created.Binding.Resources.Resources) != 3 || created.Binding.InstanceIdentity != detect.InstanceIdentity {
		t.Fatalf("Create = %#v", created)
	}
	if len(persisted) != 1 || !reflect.DeepEqual(persisted[0], created.Binding) {
		t.Fatalf("persisted candidates = %#v", persisted)
	}
	tab := f.launched()
	if tab.Panes[0].Label != "claude" || tab.Panes[1].Label != "codex" || !reflect.DeepEqual(tab.Directions, []string{"horizontal"}) || !reflect.DeepEqual(tab.Ratios, []float64{0.5}) {
		t.Fatalf("tab = %#v", tab)
	}
	for i, agent := range req.Plan.Agents {
		want := ResourceIdentity{OpaqueID: rexBlockPrefix + strings.TrimPrefix(tab.Panes[i].ID, "block:"), Agent: agent.Handle}
		if created.Binding.Resources.Resources[i+1] != want {
			t.Fatalf("resources = %#v", created.Binding.Resources)
		}
	}
	inspected, err := b.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectPresent {
		t.Fatalf("Inspect = %#v, %v", inspected, err)
	}
	focused, err := b.Focus(FocusRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || focused.Outcome != OutcomeAttached || f.focused != tab.Panes[0].ID {
		t.Fatalf("Focus = %#v, %v; focused %q", focused, err, f.focused)
	}
	f.outside = true
	reclaimed, err := b.Reclaim(ReclaimRequest{Context: context.Background(), Journal: rexJournal(t, req, &created.Binding, JournalCreated), Root: req.Root})
	if err != nil || reclaimed.Status != ReclaimAdoptable || !reflect.DeepEqual(reclaimed.Binding, created.Binding) {
		t.Fatalf("Reclaim = %#v, %v; want binding %#v", reclaimed, err, created.Binding)
	}
	closed, err := b.Close(CloseRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || closed.Outcome != OutcomeClosed {
		t.Fatalf("Close = %#v, %v", closed, err)
	}
	inspected, err = b.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectAbsent {
		t.Fatalf("Inspect after close = %#v, %v", inspected, err)
	}
	if len(f.sessions[0].Windows) != 1 || len(f.sessions[1].Windows) != 1 || len(f.sessions[0].Windows[0].Panes) != 2 {
		t.Fatalf("close changed unrelated windows: %#v", f.sessions)
	}
}

func TestRexCreateStartsEachPaneWithItsExactArgv(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	req.Plan.Agents[0].Argv = []string{"claude", "--model", "a b", "q'uo\"te", "$HOME;x"}
	req.Plan.Agents[0].EnvOverlay = map[string]string{rexResumeTokenEnv: "inherited", "EXAMPLE": "two words"}
	original := cloneEnv(req.Plan.Agents[0].EnvOverlay)
	if _, err := b.Create(req); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(req.Plan.Agents[0].EnvOverlay, original) || req.Plan.Agents[1].EnvOverlay != nil {
		t.Fatalf("Create changed plan env: %#v", req.Plan.Agents)
	}
	amq, err := filepath.EvalSymlinks(req.AMQPath)
	if err != nil {
		t.Fatal(err)
	}
	root := req.Root.Base()
	want := [][]string{
		{"/usr/bin/env", "AMQ_INTERNAL_LAUNCH_NONCE=019c5a10-75d8-7eef-8db7-5ee77f70e7a5", "EXAMPLE=two words", "OSC7577_TOKEN=",
			amq, "coop", "exec", "--root", root, "--me", "claude", "claude", "--", "--model", "a b", "q'uo\"te", "$HOME;x"},
		{"/usr/bin/env", "AMQ_INTERNAL_LAUNCH_NONCE=019c5a10-75d8-7eef-8db7-5ee77f70e7a5", "OSC7577_TOKEN=",
			amq, "coop", "exec", "--root", root, "--me", "codex", "codex"},
	}
	tab := f.launched()
	for i, pane := range tab.Panes {
		if !reflect.DeepEqual(pane.Command, want[i]) || pane.Cwd != req.ProjectRoot || !pane.Interactive || !pane.KeptOnExit {
			t.Fatalf("pane %d = %#v, want command %q in %s, kept after exit", i, pane, want[i], req.ProjectRoot)
		}
	}
}

func TestRexServerRestartIsDifferentBackendContext(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	created, err := b.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	f.instance = "019c5a10-75d8-7eef-8db7-ffffffffffff"
	if b.Detect().InstanceIdentity == created.Binding.InstanceIdentity {
		t.Fatal("server restart reused binding identity")
	}
	inspected, err := b.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectUnknown || !inspected.ActionRequired || !strings.Contains(inspected.Evidence, "different backend context") {
		t.Fatalf("Inspect = %#v, %v", inspected, err)
	}
}

func TestRexListErrorIsUnknownNotAbsent(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	created, err := b.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	f.inventoryErr = errors.New("injected failure")
	inspected, err := b.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectUnknown || !inspected.ActionRequired {
		t.Fatalf("Inspect = %#v, %v", inspected, err)
	}
	f.inventoryErr = nil
	inspected, err = b.Inspect(InspectRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || inspected.Status != InspectPresent {
		t.Fatalf("Inspect after listing recovers = %#v, %v", inspected, err)
	}
}

func TestRexDetectUnavailableOutsidePane(t *testing.T) {
	b, f := newFakeRexBackend(t)
	f.outside = true
	detect := b.Detect()
	if detect.Available || len(detect.Degradations) != len(RexProfile().Capabilities) || detect.InstanceIdentity != rexInstancePrefix+f.instance || detect.HostIdentity != "host.test" {
		t.Fatalf("Detect = %#v", detect)
	}
	if err := detect.Validate(); err != nil {
		t.Fatal(err)
	}
}

// PR #1664 review: a failed probe reported unavailable with no reason.
func TestRexDetectExplainsFailedProbe(t *testing.T) {
	b, f := newFakeRexBackend(t)
	f.whoamiErr = errors.New("rex CLI not found")
	detect := b.Detect()
	if detect.Available || len(detect.Degradations) != len(RexProfile().Capabilities) || detect.Degradations[0].Reason != "rex CLI not found" {
		t.Fatalf("Detect = %#v", detect)
	}
	if err := detect.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestRexPlacementRowsSplitsVertical(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	req.Placement = &Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutRows}
	created, err := b.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	if tab := f.launched(); !reflect.DeepEqual(tab.Directions, []string{"vertical"}) || created.Binding.Placement.Effective != *req.Placement {
		t.Fatalf("directions=%v placement=%#v", tab.Directions, created.Binding.Placement)
	}
}

func TestRexPlacementMainPutsTheFirstSeatOnTop(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	req.Placement = &Placement{Layout: PlacementLayoutMain}
	if _, err := b.Create(req); err != nil {
		t.Fatal(err)
	}
	if tab := f.launched(); !reflect.DeepEqual(tab.Directions, []string{"vertical"}) || tab.Panes[0].Label != "claude" {
		t.Fatalf("directions=%v panes=%#v", tab.Directions, tab.Panes)
	}
	node := rexMainLayout([]rexLayoutBlock{{Label: "lead"}, {Label: "a"}, {Label: "b"}})
	if node.Split == nil || node.Split.Direction != "vertical" || node.Split.Ratio != 0.5 || node.Split.Before.Block.Label != "lead" ||
		node.Split.After.Split == nil || node.Split.After.Split.Direction != "horizontal" {
		t.Fatalf("main layout = %#v", node.Split)
	}
}

func TestRexPlacementStaggerIsUnsupported(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	req.Placement = &Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutColumns, StaggerMS: 250}
	_, err := b.Create(req)
	var definite *DefinitePreCreateError
	if !errors.As(err, &definite) || !strings.Contains(err.Error(), PlacementUnsupportedReason) || len(f.calls) != 0 {
		t.Fatalf("Create error = %v, calls %v", err, f.calls)
	}
}

// PR #1664 review: Reclaim found the layout by tab label and read a renamed
// tab as absent. It must recover by the recorded identities.
func TestRexReclaimByRecordedIdentity(t *testing.T) {
	for _, tc := range []struct {
		name      string
		candidate bool
		mutate    func(f *fakeRex, tab *fakeRexWindow)
		want      ReclaimStatus
	}{
		{name: "exact match", candidate: true, mutate: func(*fakeRex, *fakeRexWindow) {}, want: ReclaimAdoptable},
		{name: "renamed tab", candidate: true, mutate: func(_ *fakeRex, tab *fakeRexWindow) { tab.Label = "renamed" }, want: ReclaimUnknown},
		{name: "extra pane", candidate: true, mutate: func(f *fakeRex, tab *fakeRexWindow) {
			tab.Panes = append(tab.Panes, fakeRexPane{ID: f.nextID("block"), Label: "shell", Creator: rexTerminalCreator})
		}, want: ReclaimIncomplete},
		{name: "missing pane", candidate: true, mutate: func(_ *fakeRex, tab *fakeRexWindow) { tab.Panes = tab.Panes[:1] }, want: ReclaimIncomplete},
		{name: "changed generation", candidate: true, mutate: func(f *fakeRex, _ *fakeRexWindow) { f.instance = "019c5a10-75d8-7eef-8db7-ffffffffffff" }, want: ReclaimForeign},
		{name: "everything gone", candidate: true, mutate: func(f *fakeRex, _ *fakeRexWindow) { f.sessions[0].Windows = f.sessions[0].Windows[:1] }, want: ReclaimAbsent},
		{name: "intent with same-label tab", mutate: func(*fakeRex, *fakeRexWindow) {}, want: ReclaimForeign},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, f := newFakeRexBackend(t)
			req := rexCreateRequest(t)
			created, err := b.Create(req)
			if err != nil {
				t.Fatal(err)
			}
			var candidate *BindingRecord
			if tc.candidate {
				candidate = &created.Binding
			}
			tc.mutate(f, f.launched())
			reclaimed, err := b.Reclaim(ReclaimRequest{Context: context.Background(), Journal: rexJournal(t, req, candidate, JournalIntent), Root: req.Root})
			if err != nil || reclaimed.Status != tc.want || reclaimed.Evidence == "" {
				t.Fatalf("Reclaim = %#v, %v; want %s", reclaimed, err, tc.want)
			}
			if tc.want == ReclaimAdoptable && !reflect.DeepEqual(reclaimed.Binding, created.Binding) {
				t.Fatalf("adopted binding = %#v, want candidate %#v", reclaimed.Binding, created.Binding)
			}
			if tc.candidate && tc.want != ReclaimAbsent && !reflect.DeepEqual(reclaimed.Resources, created.Binding.Resources.Resources) {
				t.Fatalf("evidence resources = %#v", reclaimed.Resources)
			}
		})
	}
}

// PR #1664 review: a tab can gain a user's own pane, so Close must close only
// the exact owned panes and never the tab.
func TestRexCloseLeavesUserPaneInOwnedTab(t *testing.T) {
	b, f := newFakeRexBackend(t)
	req := rexCreateRequest(t)
	created, err := b.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	tab := f.launched()
	user := fakeRexPane{ID: f.nextID("block"), Label: "mine", Creator: rexTerminalCreator}
	tab.Panes = append(tab.Panes, user)
	f.calls = nil
	closed, err := b.Close(CloseRequest{Binding: created.Binding, Root: req.Root})
	if err != nil || closed.Outcome != OutcomeClosed {
		t.Fatalf("Close = %#v, %v", closed, err)
	}
	if !reflect.DeepEqual(tab.Panes, []fakeRexPane{user}) || f.launched() != tab {
		t.Fatalf("tab after close = %#v", tab)
	}
	if !reflect.DeepEqual(f.calls, []string{"inventory", "guarded block.close", "guarded block.close", "inventory"}) {
		t.Fatalf("close calls = %v", f.calls)
	}
}

// PR #1664 review: the generation was checked before a mutation, not at it.
// A restart between the probe and creation must create nothing.
func TestRexGenerationChangeBeforeCreateCreatesNothing(t *testing.T) {
	b, f := newFakeRexBackend(t)
	f.beforeGuarded = func() { f.instance = "019c5a10-75d8-7eef-8db7-ffffffffffff" }
	_, err := b.Create(rexCreateRequest(t))
	var definite *DefinitePreCreateError
	if !errors.As(err, &definite) || len(f.sessions[0].Windows) != 1 {
		t.Fatalf("Create error = %v, windows %#v", err, f.sessions[0].Windows)
	}
}

// PR #1664 review: a failed creation closed the whole window as a rollback.
// It must leave every resource and return an uncertain error.
func TestRexFailedCreateIsUncertainWithoutCleanup(t *testing.T) {
	b, f := newFakeRexBackend(t)
	f.lostReply = "session.new_window"
	_, err := b.Create(rexCreateRequest(t))
	var definite *DefinitePreCreateError
	if err == nil || errors.As(err, &definite) {
		t.Fatalf("Create error = %v, want uncertain", err)
	}
	if f.calls[len(f.calls)-1] != "guarded session.new_window" || len(f.launched().Panes) != 2 {
		t.Fatalf("calls %v after failed creation", f.calls)
	}
}

func TestReconcileAutoSelectsRexWhenInsideRex(t *testing.T) {
	tmux := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	rex := &reconcileBackend{name: LauncherRex, inspect: InspectAbsent}
	req := reconcileFixture(t, tmux)
	req.Launcher = LauncherAuto
	req.Preferences = []string{LauncherTMux, LauncherRex}
	req.Backends[LauncherRex] = rex
	t.Setenv("CMUX_SURFACE_ID", "")
	t.Setenv("TERM_PROGRAM", "rex")
	result, err := Reconcile(req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Backend != LauncherRex || rex.creates != 1 || tmux.creates != 0 {
		t.Fatalf("result=%#v rex creates=%d tmux creates=%d", result, rex.creates, tmux.creates)
	}
}
