//go:build !windows

package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"encoding/json"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"path/filepath"
)

type fakeCmuxSurface struct {
	ID   string
	Type string
}

type fakeCmuxPane struct {
	ID       string
	Surfaces []fakeCmuxSurface
}

type fakeCmuxWorkspace struct {
	ID       string
	Title    string
	WindowID string
	Selected bool
	Panes    []fakeCmuxPane
}

type fakeCmuxServer struct {
	mu              sync.Mutex
	socketPath      string
	generation      string
	windowID        string
	currentWindowID string
	workspaces      []fakeCmuxWorkspace
	seq             int
	log             [][]string
	failOp          string
	unhealthy       bool
}

func newFakeCmuxServer(t *testing.T) (*CmuxBackend, *fakeCmuxServer) {
	t.Helper()
	// Create a real socket stand-in file under /tmp so os.Link(socket, pinned)
	// in /tmp/amq-cmux-* genuinely exercises vnode pinning on all Unix hosts.
	sockDir, err := os.MkdirTemp("/tmp", "amq-cmux-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "cmux.sock")
	if err := os.WriteFile(sockPath, []byte("sock"), 0o600); err != nil {
		t.Fatal(err)
	}
	canonicalSock, err := canonicalCmuxSocket(sockPath)
	if err != nil {
		t.Fatal(err)
	}
	// Resolve a dummy executable for CmuxBackend.resolveExecutable.
	fakeBin := filepath.Join(t.TempDir(), "cmux")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	srv := &fakeCmuxServer{
		socketPath: canonicalSock,
		generation: "dev1:ino1:pid123:start456",
		windowID:   "019c5a10-75d8-7eef-8db7-5ee77f70aaa0",
	}
	b := NewCmuxBackend(fakeBin)
	b.hostname = func() (string, error) { return "test-host", nil }
	b.generation = func(path string) (string, error) {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		if _, statErr := os.Stat(path); statErr != nil {
			return "", statErr
		}
		return srv.generation, nil
	}
	b.run = srv.run
	b.sleep = func(context.Context, time.Duration) error { return nil }
	return b, srv
}

func (s *fakeCmuxServer) nextUUID() string {
	s.seq++
	return fmt.Sprintf("019c5a10-75d8-7eef-8db7-%012x", s.seq)
}

func (s *fakeCmuxServer) ops() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][]string, len(s.log))
	for i, row := range s.log {
		out[i] = slices.Clone(row)
	}
	return out
}

func (s *fakeCmuxServer) run(_ context.Context, args ...string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, slices.Clone(args))

	flags := map[string]string{}
	var pos []string
	for i := 0; i < len(args); {
		arg := args[i]
		if arg == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if arg == "--json" || arg == "--all" {
			i++
			continue
		}
		if strings.HasPrefix(arg, "--") && i+1 < len(args) {
			flags[strings.TrimPrefix(arg, "--")] = args[i+1]
			i += 2
			continue
		}
		pos = append(pos, arg)
		i++
	}
	if len(pos) == 0 {
		return "", errors.New("missing cmux command")
	}
	cmd := pos[0]
	if s.failOp == cmd || s.failOp == "*" {
		return "", errors.New("injected cmux failure")
	}
	switch cmd {
	case "ping":
		return `{"pong":true}`, nil
	case "version":
		return "cmux 0.64.3 (83) [aea6cfcde]", nil
	case "capabilities":
		return fmt.Sprintf(`{"socket_path":%q,"version":2,"protocol":"cmux-socket","methods":["workspace.list"]}`, s.socketPath), nil
	case "list-workspaces":
		type wsRow struct {
			ID       string `json:"id"`
			Title    string `json:"title"`
			WindowID string `json:"window_id"`
			Selected bool   `json:"selected"`
		}
		targetWin := strings.ToLower(strings.TrimSpace(flags["window"]))
		if targetWin == "" {
			targetWin = strings.ToLower(strings.TrimSpace(s.currentWindowID))
		}
		if targetWin == "" {
			targetWin = strings.ToLower(strings.TrimSpace(s.windowID))
		}
		rows := make([]wsRow, 0, len(s.workspaces))
		for _, ws := range s.workspaces {
			if targetWin != "" && strings.ToLower(ws.WindowID) != targetWin {
				continue
			}
			rows = append(rows, wsRow{ID: ws.ID, Title: ws.Title, WindowID: ws.WindowID, Selected: ws.Selected})
		}
		data, _ := json.Marshal(map[string]any{"window_id": targetWin, "workspaces": rows})
		return string(data), nil
	case "new-workspace":
		wsID := s.nextUUID()
		paneID := s.nextUUID()
		surfID := s.nextUUID()
		s.workspaces = append(s.workspaces, fakeCmuxWorkspace{
			ID: wsID, Title: flags["name"], WindowID: s.windowID,
			Panes: []fakeCmuxPane{{ID: paneID, Surfaces: []fakeCmuxSurface{{ID: surfID, Type: "terminal"}}}},
		})
		return fmt.Sprintf("OK workspace:%d", len(s.workspaces)), nil
	case "list-panes":
		wsID := strings.ToLower(flags["workspace"])
		type paneRow struct {
			ID string `json:"id"`
		}
		var rows []paneRow
		for _, ws := range s.workspaces {
			if strings.ToLower(ws.ID) == wsID {
				for _, p := range ws.Panes {
					rows = append(rows, paneRow{ID: p.ID})
				}
			}
		}
		if rows == nil {
			rows = []paneRow{}
		}
		data, _ := json.Marshal(map[string]any{"panes": rows})
		return string(data), nil
	case "list-pane-surfaces":
		wsID := strings.ToLower(flags["workspace"])
		paneID := strings.ToLower(flags["pane"])
		type surfRow struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		}
		var rows []surfRow
		for _, ws := range s.workspaces {
			if strings.ToLower(ws.ID) == wsID {
				for _, p := range ws.Panes {
					if strings.ToLower(p.ID) == paneID {
						for _, sf := range p.Surfaces {
							rows = append(rows, surfRow(sf))
						}
					}
				}
			}
		}
		if rows == nil {
			rows = []surfRow{}
		}
		data, _ := json.Marshal(map[string]any{"surfaces": rows})
		return string(data), nil
	case "new-split":
		wsID := strings.ToLower(flags["workspace"])
		for i := range s.workspaces {
			if strings.ToLower(s.workspaces[i].ID) == wsID {
				paneID := s.nextUUID()
				surfID := s.nextUUID()
				s.workspaces[i].Panes = append(s.workspaces[i].Panes, fakeCmuxPane{
					ID: paneID, Surfaces: []fakeCmuxSurface{{ID: surfID, Type: "terminal"}},
				})
				data, _ := json.Marshal(map[string]any{
					"workspace_id": s.workspaces[i].ID, "surface_id": surfID,
					"window_id": s.workspaces[i].WindowID, "pane_id": paneID, "type": "terminal",
				})
				return string(data), nil
			}
		}
		return "", errors.New("workspace not found")
	case "surface-health":
		wsID := strings.ToLower(flags["workspace"])
		type healthRow struct {
			Type     string `json:"type"`
			InWindow bool   `json:"in_window"`
		}
		var rows []healthRow
		for _, ws := range s.workspaces {
			if strings.ToLower(ws.ID) == wsID {
				for _, p := range ws.Panes {
					for _, sf := range p.Surfaces {
						rows = append(rows, healthRow{Type: sf.Type, InWindow: !s.unhealthy || ws.Selected})
					}
				}
			}
		}
		if rows == nil {
			rows = []healthRow{}
		}
		data, _ := json.Marshal(map[string]any{"surfaces": rows})
		return string(data), nil
	case "tree":
		type tSurf struct {
			ID   string `json:"id"`
			Type string `json:"type,omitempty"`
		}
		type tPane struct {
			Surfaces []tSurf `json:"surfaces"`
		}
		type tWS struct {
			ID       string  `json:"id"`
			WindowID string  `json:"window_id,omitempty"`
			Selected bool    `json:"selected,omitempty"`
			Panes    []tPane `json:"panes"`
		}
		type tWin struct {
			ID         string `json:"id,omitempty"`
			Workspaces []tWS  `json:"workspaces"`
		}
		byWin := make(map[string]int)
		var wins []tWin
		for _, ws := range s.workspaces {
			panes := make([]tPane, 0, len(ws.Panes))
			for _, p := range ws.Panes {
				surfs := make([]tSurf, 0, len(p.Surfaces))
				for _, sf := range p.Surfaces {
					surfs = append(surfs, tSurf(sf))
				}
				panes = append(panes, tPane{Surfaces: surfs})
			}
			wID := ws.WindowID
			idx, ok := byWin[wID]
			if !ok {
				idx = len(wins)
				byWin[wID] = idx
				wins = append(wins, tWin{ID: wID, Workspaces: []tWS{}})
			}
			wins[idx].Workspaces = append(wins[idx].Workspaces, tWS{
				ID: ws.ID, WindowID: ws.WindowID, Selected: ws.Selected, Panes: panes,
			})
		}
		if wins == nil {
			wins = []tWin{}
		}
		data, _ := json.Marshal(map[string]any{"windows": wins})
		return string(data), nil
	case "select-workspace":
		wsID := strings.ToLower(flags["workspace"])
		targetWin := ""
		for _, ws := range s.workspaces {
			if strings.ToLower(ws.ID) == wsID {
				targetWin = ws.WindowID
				break
			}
		}
		for i := range s.workspaces {
			if s.workspaces[i].WindowID == targetWin {
				s.workspaces[i].Selected = strings.ToLower(s.workspaces[i].ID) == wsID
			}
		}
		return "OK workspace:1", nil
	case "send", "send-key":
		return "OK surface:1", nil
	case "close-surface":
		want := strings.ToLower(flags["surface"])
		s.removeSurfaceLocked(want)
		return "OK surface:" + want, nil
	case "close-workspace":
		want := strings.ToLower(flags["workspace"])
		s.workspaces = slices.DeleteFunc(s.workspaces, func(ws fakeCmuxWorkspace) bool { return strings.ToLower(ws.ID) == want })
		return "OK workspace:" + want, nil
	default:
		return "", fmt.Errorf("unknown fake cmux command %q", cmd)
	}
}

func (s *fakeCmuxServer) removeSurfaceLocked(surfaceID string) {
	want := strings.ToLower(surfaceID)
	keptWS := s.workspaces[:0]
	for _, ws := range s.workspaces {
		keptPanes := ws.Panes[:0]
		for _, p := range ws.Panes {
			keptSurfs := p.Surfaces[:0]
			for _, sf := range p.Surfaces {
				if strings.ToLower(sf.ID) != want {
					keptSurfs = append(keptSurfs, sf)
				}
			}
			if len(keptSurfs) > 0 {
				p.Surfaces = keptSurfs
				keptPanes = append(keptPanes, p)
			}
		}
		if len(keptPanes) > 0 {
			ws.Panes = keptPanes
			keptWS = append(keptWS, ws)
		}
	}
	s.workspaces = keptWS
}

func (s *fakeCmuxServer) closeSurface(surfaceID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeSurfaceLocked(surfaceID)
}

type cmuxSeatFixture struct {
	t         *testing.T
	backend   *CmuxBackend
	srv       *fakeCmuxServer
	root      *fsq.DeliveryRoot
	project   string
	session   string
	cfg       ProjectConfig
	replace   SeatReplaceRequest
	remove    SeatRemoveRequest
	removeCfg ProjectConfig
	loadErr   error
	priorConv ConversationRecord
	onSubmit  func(LaunchJournal)
}

func newCmuxSeatFixture(t *testing.T, handles []string, target string, closeTarget bool) *cmuxSeatFixture {
	t.Helper()
	b, srv := newFakeCmuxServer(t)
	r := reconcileFixture(t, b)
	r.Root = tmuxTestRoot(t, handles...)
	r.HostIdentity = b.Detect().HostIdentity
	r.Adapters[ClaudeProvider] = ghosttyTestClaude{reconcileAdapter{name: ClaudeProvider, mode: AdapterModeMint, available: true}}
	r.Config.Agents = nil
	r.AMQPath = writeGhosttySleepAMQ(t)
	for _, h := range handles {
		r.Config.Agents = append(r.Config.Agents, ProjectAgentConfig{Handle: h, Adapter: ClaudeProvider, Command: []string{ClaudeProvider}, ResumePolicy: ResumeEnabled})
	}
	result, err := Reconcile(r)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeCreated {
		t.Fatalf("initial cmux launch = %+v, %v", result, err)
	}
	// Acknowledge all initial seats through PrepareExecution, then mark all
	// holders with a non-ancestor ProcessStart so the test process is an
	// independent caller outside all bound seats.
	for _, h := range handles {
		ackCmuxTicket(t, r.Root, h)
		editCmuxTicket(t, r.Root, h, func(ticket *ExecutionTicket) {
			if ticket.CmuxSeat != nil && ticket.CmuxSeat.Holder != nil {
				ticket.CmuxSeat.Holder.ProcessStart = "other-seat-start"
				ticket.ExecutionProcess = ticket.CmuxSeat.Holder
			} else if ticket.ExecutionProcess != nil {
				ticket.ExecutionProcess = stoppedExecutionProcessForTest(ticket)
			}
		})
	}
	if closeTarget {
		binding := loadCmuxBinding(t, r.Root)
		res, _ := findBoundResource(binding, target)
		surfID, parseErr := parseCmuxSurfaceResource(res.OpaqueID)
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		srv.closeSurface(surfID)
	}

	stateDir := t.TempDir()
	trust, err := OpenSessionTrustStore(stateDir, r.ProjectRoot, "", r.Root.Base())
	if err != nil {
		t.Fatal(err)
	}
	req := SeatReplaceRequest{
		Context:      context.Background(),
		ProjectRoot:  r.ProjectRoot,
		Session:      r.Session,
		Handle:       target,
		AMQPath:      r.AMQPath,
		Root:         r.Root,
		Config:       r.Config,
		Adapters:     r.Adapters,
		Backends:     r.Backends,
		TrustStore:   trust,
		HostIdentity: r.HostIdentity,
		ConfirmTrust: func(_ Plan, _ string) (bool, error) { return true, nil },
		CheckSeatRuntime: func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
			if state == SeatExited {
				return "", nil
			}
			return "wake/" + ticket.LaunchNonce, nil
		},
	}
	req.ReloadConfig = func() (ProjectConfig, error) { return req.Config, nil }

	amqExec, err := resolveLaunchAMQExecutable(req.AMQPath, req.ProjectRoot)
	if err != nil {
		t.Fatal(err)
	}
	_, _, freshDigest, _, _, err := buildSeatReplaceFreshPlan(req, req.Config, amqExec, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := trust.Replace(TrustRecord{SemanticDigest: freshDigest}); err != nil {
		t.Fatal(err)
	}

	priorConv, err := LoadConversation(r.Root, target)
	if err != nil {
		t.Fatal(err)
	}
	removeCfg := r.Config
	filtered := make([]ProjectAgentConfig, 0, len(removeCfg.Agents))
	for _, a := range removeCfg.Agents {
		if a.Handle != target {
			filtered = append(filtered, a)
		}
	}
	removeCfg.Agents = filtered

	f := &cmuxSeatFixture{
		t:         t,
		backend:   b,
		srv:       srv,
		root:      r.Root,
		project:   r.ProjectRoot,
		session:   r.Session,
		cfg:       r.Config,
		replace:   req,
		removeCfg: removeCfg,
		priorConv: priorConv,
	}
	f.remove = SeatRemoveRequest{
		Context:      context.Background(),
		ProjectRoot:  r.ProjectRoot,
		Session:      r.Session,
		Handle:       target,
		Root:         r.Root,
		LoadConfig:   func() (ProjectConfig, error) { return f.removeCfg, f.loadErr },
		Backends:     r.Backends,
		HostIdentity: r.HostIdentity,
		CheckSeatRuntime: func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
			return "", nil
		},
	}

	// Hook send-key enter so wrapper acknowledgement triggers synchronously
	// on the first poll after replaceCmuxSeat releases its lease.
	var submitted *LaunchJournal
	b.run = func(ctx context.Context, args ...string) (string, error) {
		if submitted != nil && cmuxArgvHas(args, "tree") {
			j := *submitted
			submitted = nil
			if f.onSubmit != nil {
				f.onSubmit(j)
			} else if j.SeatOp != nil {
				ackCmuxTicket(t, r.Root, j.SeatOp.Handle)
			}
		}
		out, runErr := srv.run(ctx, args...)
		if runErr == nil && cmuxArgvHas(args, "send-key") && cmuxArgvHas(args, "enter") {
			if j, hasJ, jErr := loadOptionalJournal(r.Root); jErr == nil && hasJ && j.SeatOp != nil {
				submitted = &j
			}
		}
		return out, runErr
	}
	return f
}

func loadCmuxBinding(t *testing.T, root *fsq.DeliveryRoot) BindingRecord {
	t.Helper()
	b, err := LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func ackCmuxTicket(t *testing.T, root *fsq.DeliveryRoot, handle string) {
	t.Helper()
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		t.Fatal(err)
	}
	env := make([]string, 0, len(ticket.TargetEnv))
	for k, v := range ticket.TargetEnv {
		env = append(env, k+"="+v)
	}
	_, err = PrepareExecution(root, handle, ticket.LaunchNonce, ExecutionEnvelope{
		Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable, ProviderExecutable: ticket.ProviderExecutable,
		TargetArgv: ticket.TargetArgv, Environment: env, Execution: ticket.Execution,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func editCmuxTicket(t *testing.T, root *fsq.DeliveryRoot, handle string, fn func(*ExecutionTicket)) {
	t.Helper()
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		t.Fatal(err)
	}
	fn(&ticket)
	lease, err := AcquireLease(root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(handle); err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(root, lease, ticket); err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

func cmuxArgvValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func TestCmuxReplaceSeatHappyPath(t *testing.T) {
	f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
	origBinding := loadCmuxBinding(t, f.root)
	leadTicketBefore, err := LoadExecutionTicket(f.root, "lead")
	if err != nil {
		t.Fatal(err)
	}
	leadConvBefore, err := LoadConversation(f.root, "lead")
	if err != nil {
		t.Fatal(err)
	}

	// Dry-run is strictly read-only and never pins a socket or splits.
	dry := f.replace
	dry.DryRun = true
	beforeDry := len(f.srv.ops())
	dryRes := ReplaceSeat(dry)
	if dryRes.ExitCode != 0 || dryRes.Outcome != "would_replace" || dryRes.Binding != "retained" ||
		dryRes.Backend == nil || *dryRes.Backend != LauncherCMux || !reflect.DeepEqual(dryRes.SiblingsUntouched, []string{"lead"}) {
		t.Fatalf("dry-run = %+v", dryRes)
	}
	for _, op := range f.srv.ops()[beforeDry:] {
		if cmuxArgvHas(op, "new-split") || cmuxArgvHas(op, "send") || cmuxArgvHas(op, "send-key") {
			t.Fatalf("dry-run mutated backend: %v", op)
		}
		if sock := cmuxArgvValue(op, "--socket"); sock != "" && sock != f.srv.socketPath {
			t.Fatalf("dry-run pinned temp socket %q, want public bound socket %q (%v)", sock, f.srv.socketPath, op)
		}
	}

	// Apply pins socket vnode, splits off lead, verifies via PrepareExecution,
	// promotes fresh conversation, rotates Revision, keeps LaunchNonce, leaves lead untouched.
	beforeApply := len(f.srv.ops())
	res := ReplaceSeat(f.replace)
	if res.ExitCode != 0 || res.Outcome != "replaced" || res.Reason != "replaced" ||
		res.Binding != "updated" || res.LayoutGeneration != origBinding.LaunchNonce ||
		res.PreviousGeneration != origBinding.EffectiveGeneration() ||
		res.Generation == origBinding.EffectiveGeneration() ||
		res.Target.Resource == "" || res.Target.Resource == res.Target.PreviousResource ||
		res.Target.ConversationDisposition != "fresh" || res.Target.Mailbox != "preserved" ||
		!reflect.DeepEqual(res.SiblingsUntouched, []string{"lead"}) {
		t.Fatalf("apply = %+v", res)
	}

	var splits, sends, enters int
	for _, op := range f.srv.ops()[beforeApply:] {
		if cmuxArgvHas(op, "new-split") {
			splits++
			if sock := cmuxArgvValue(op, "--socket"); sock == "" || sock == f.srv.socketPath {
				t.Fatalf("new-split ran without pinned temp --socket: %v", op)
			}
		}
		if cmuxArgvHas(op, "send") {
			sends++
			if sock := cmuxArgvValue(op, "--socket"); sock == "" || sock == f.srv.socketPath {
				t.Fatalf("send ran without pinned temp --socket: %v", op)
			}
		}
		if cmuxArgvHas(op, "send-key") {
			enters++
		}
	}
	if splits != 1 || sends != 1 || enters != 1 {
		t.Fatalf("ops counts: splits=%d sends=%d enters=%d", splits, sends, enters)
	}

	afterBinding := loadCmuxBinding(t, f.root)
	if afterBinding.LaunchNonce != origBinding.LaunchNonce || afterBinding.Revision != res.Generation {
		t.Fatalf("binding generations: got %+v want nonce=%s rev=%s", afterBinding, origBinding.LaunchNonce, res.Generation)
	}
	if newRes, count := findBoundResource(afterBinding, "coder"); count != 1 || newRes.OpaqueID != res.Target.Resource {
		t.Fatalf("updated coder resource = %+v count=%d want %s", newRes, count, res.Target.Resource)
	}
	if _, hasJ, err := loadOptionalJournal(f.root); err != nil || hasJ {
		t.Fatalf("journal should be cleared: has=%v err=%v", hasJ, err)
	}
	afterConv, err := LoadConversation(f.root, "coder")
	if err != nil || afterConv.State != CaptureReady || afterConv.Identity.ID == f.priorConv.Identity.ID {
		t.Fatalf("coder conversation = %+v err=%v prior=%+v", afterConv, err, f.priorConv)
	}
	if leadAfter, err := LoadExecutionTicket(f.root, "lead"); err != nil || !reflect.DeepEqual(leadAfter, leadTicketBefore) {
		t.Fatalf("lead ticket mutated: %+v err=%v", leadAfter, err)
	}
	if leadConvAfter, err := LoadConversation(f.root, "lead"); err != nil || !reflect.DeepEqual(leadConvAfter, leadConvBefore) {
		t.Fatalf("lead conversation mutated: %+v err=%v", leadConvAfter, err)
	}
}

func TestCmuxReplaceSeatKeepConversationResumesSavedID(t *testing.T) {
	f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
	f.replace.Adapters[ClaudeProvider] = keepConversationTestMintTicket(t, f.replace.Root, "coder")
	f.replace.Config.Agents[1].Command = []string{ClaudeProvider, "--model", "new-model"}
	f.replace.KeepConversation = true
	res := ReplaceSeat(f.replace)
	if res.ExitCode != 0 || res.Target.ConversationDisposition != string(DispositionResumed) {
		t.Fatalf("keep = %+v remedy=%s", res, seatRemedy(res))
	}
	after, err := LoadConversation(f.replace.Root, "coder")
	if err != nil || !reflect.DeepEqual(after, f.priorConv) {
		t.Fatalf("saved conversation changed: before=%+v after=%+v err=%v", f.priorConv, after, err)
	}
	ticket, err := LoadExecutionTicket(f.replace.Root, "coder")
	if err != nil || ticket.ConversationID != f.priorConv.Identity.ID || !slices.Contains(ticket.TargetArgv, "new-model") {
		t.Fatalf("ticket = %+v err=%v", ticket, err)
	}
}

func TestCmuxReplaceSeatPreflightRefusalsAndStop(t *testing.T) {
	t.Run("open_surface_refused_with_and_without_stop", func(t *testing.T) {
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		res := ReplaceSeat(f.replace)
		if res.ExitCode != 6 || res.Reason != "seat_live_or_unverified" {
			t.Fatalf("open surface = %+v", res)
		}
		stopReq := f.replace
		stopReq.Stop = true
		stopRes := ReplaceSeat(stopReq)
		if stopRes.ExitCode != 6 || stopRes.Reason != StopLiveSeatReason(ClaudeProvider) {
			t.Fatalf("open surface --stop = %+v", stopRes)
		}
	})

	t.Run("moved_surface_outside_workspace_refused", func(t *testing.T) {
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		binding := loadCmuxBinding(t, f.root)
		res, _ := findBoundResource(binding, "coder")
		oldID, _ := parseCmuxSurfaceResource(res.OpaqueID)
		f.srv.mu.Lock()
		f.srv.workspaces = append(f.srv.workspaces, fakeCmuxWorkspace{
			ID: f.srv.nextUUID(), Title: "other", WindowID: f.srv.windowID,
			Panes: []fakeCmuxPane{{ID: f.srv.nextUUID(), Surfaces: []fakeCmuxSurface{{ID: oldID, Type: "terminal"}}}},
		})
		f.srv.mu.Unlock()
		got := ReplaceSeat(f.replace)
		if got.ExitCode != 6 || got.Reason != "seat_leaf_moved" {
			t.Fatalf("moved surface = %+v", got)
		}
	})

	t.Run("sole_seat_absent_refused", func(t *testing.T) {
		f := newCmuxSeatFixture(t, []string{"solo"}, "solo", true)
		got := ReplaceSeat(f.replace)
		if got.ExitCode != 6 || got.Reason != "seat_terminal_absent" {
			t.Fatalf("sole absent = %+v", got)
		}
	})

	t.Run("wrong_socket_generation_refused", func(t *testing.T) {
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		f.srv.mu.Lock()
		f.srv.generation = "different-server-gen"
		f.srv.mu.Unlock()
		got := ReplaceSeat(f.replace)
		if got.ExitCode != 6 || got.Reason != "backend_unverified" {
			t.Fatalf("wrong generation = %+v", got)
		}
	})

	t.Run("generation_mismatch_undeclared_untrusted_and_stop", func(t *testing.T) {
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		genReq := f.replace
		genReq.Generation = "019c5a10-75d8-7eef-8db7-5ee77f70e000"
		if res := ReplaceSeat(genReq); res.ExitCode != 6 || res.Reason != "generation_mismatch" {
			t.Fatalf("generation mismatch = %+v", res)
		}
		undecl := f.replace
		undecl.Config = f.removeCfg
		undecl.ReloadConfig = func() (ProjectConfig, error) { return f.removeCfg, nil }
		if res := ReplaceSeat(undecl); res.ExitCode != 6 || res.Reason != "seat_not_declared" {
			t.Fatalf("undeclared = %+v", res)
		}
		untrusted := f.replace
		untrusted.ConfirmTrust = nil
		freshTrust, err := OpenSessionTrustStore(t.TempDir(), f.project, "", f.root.Base())
		if err != nil {
			t.Fatal(err)
		}
		untrusted.TrustStore = freshTrust
		if res := ReplaceSeat(untrusted); res.ExitCode != 6 || res.Reason != "untrusted_config_digest" {
			t.Fatalf("untrusted = %+v", res)
		}

		// --stop retires leftover wake on absent-surface seat and replaces cleanly.
		retired := false
		stopReq := f.replace
		stopReq.Stop = true
		stopReq.CheckTargetVacant = func(_ *fsq.DeliveryRoot, _ string) (string, error) {
			return "wake_active_or_unverified", errors.New("stale wake")
		}
		stopReq.PlanStopSeats = func(sReq StopSeatsRequest) (StopSeatPlan, string, string, error) {
			sReq.Targets[0].StopState = "already_exited"
			sReq.Targets[0].WakeState = "would_retire"
			return removeStopSeatPlan{apply: func(targets []LayoutCloseTarget, _ func() error) (string, string, error) {
				retired = true
				targets[0].WakeState = "retired"
				return "", "", nil
			}}, "", "", nil
		}
		res := ReplaceSeat(stopReq)
		if res.ExitCode != 0 || res.Outcome != "replaced" || !retired || res.Target.WakeState != "retired" {
			t.Fatalf("stop wake retire = %+v retired=%v", res, retired)
		}
	})
}

func TestCmuxReplaceSeatCrashRecoveryAndAbandonFailed(t *testing.T) {
	t.Run("intent_before_dispatch_rolls_back_cleanly", func(t *testing.T) {
		t.Parallel()
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		req := f.replace
		req.CrashHook = func(stage string) error {
			if stage == "seat_cmux_intent_written" {
				return errors.New("boom intent")
			}
			return nil
		}
		if res := ReplaceSeat(req); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("crash intent = %+v", res)
		}
		if res := ReplaceSeat(f.replace); res.ExitCode != 6 || res.Reason != "seat_op_aborted_clean" {
			t.Fatalf("rollback = %+v", res)
		}
		if _, hasJ, err := loadOptionalJournal(f.root); err != nil || hasJ {
			t.Fatalf("journal should be cleared: has=%v err=%v", hasJ, err)
		}
	})

	t.Run("dispatched_split_lost_reply_never_auto_rolls_back", func(t *testing.T) {
		t.Parallel()
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		origRun := f.backend.run
		var movedID string
		f.backend.run = func(ctx context.Context, args ...string) (string, error) {
			if cmuxArgvHas(args, "new-split") {
				out, err := origRun(ctx, args...)
				if err != nil {
					return "", err
				}
				surfID, pErr := parseCmuxSplitSurface(out)
				if pErr != nil {
					t.Fatal(pErr)
				}
				movedID = surfID
				// Move created surface to another workspace while reply is lost.
				f.srv.closeSurface(movedID)
				f.srv.mu.Lock()
				f.srv.workspaces = append(f.srv.workspaces, fakeCmuxWorkspace{
					ID: f.srv.nextUUID(), Title: "other", WindowID: f.srv.windowID,
					Panes: []fakeCmuxPane{{ID: f.srv.nextUUID(), Surfaces: []fakeCmuxSurface{{ID: movedID, Type: "terminal"}}}},
				})
				f.srv.mu.Unlock()
				return "", errors.New("lost split reply")
			}
			return origRun(ctx, args...)
		}
		first := ReplaceSeat(f.replace)
		if first.ExitCode != 6 || first.Reason != "seat_replace_indeterminate" || movedID == "" {
			t.Fatalf("first split = %+v moved=%q", first, movedID)
		}
		f.backend.run = origRun

		retry := ReplaceSeat(f.replace)
		if retry.ExitCode != 6 || retry.Reason != "seat_replace_unfinished" {
			t.Fatalf("retry lost split = %+v", retry)
		}
		if retry.Remedy == nil || !strings.Contains(*retry.Remedy, "amq cleanup --launch-journal") {
			t.Fatalf("remedy should name cleanup --launch-journal: %+v", retry.Remedy)
		}
		if j, hasJ, err := loadOptionalJournal(f.root); err != nil || !hasJ || j.SeatOp == nil || j.SeatOp.Phase != SeatOpPhaseIntent || !j.SeatOp.Dispatched {
			t.Fatalf("indeterminate intent journal must be preserved: has=%v j=%+v err=%v", hasJ, j, err)
		}
	})

	t.Run("mutated_before_ticket_partial_then_close_and_abandon_failed", func(t *testing.T) {
		t.Parallel()
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		req := f.replace
		req.CrashHook = func(stage string) error {
			if stage == "seat_cmux_mutated" {
				return errors.New("boom mutated")
			}
			return nil
		}
		if res := ReplaceSeat(req); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("crash mutated = %+v", res)
		}
		if res := ReplaceSeat(f.replace); res.ExitCode != 6 || res.Reason != "seat_replace_partial" {
			t.Fatalf("partial refusal = %+v", res)
		}
		// While the new surface is still open in cmux, --abandon-failed refuses fail-closed.
		abandon := f.replace
		abandon.AbandonFailed = true
		if res := ReplaceSeat(abandon); res.ExitCode != 6 || res.Reason != "seat_live_or_unverified" {
			t.Fatalf("abandon open surface = %+v", res)
		}
		// Once operator closes the unprogressed surface, --abandon-failed settles cleanly.
		j, err := LoadJournal(f.root)
		if err != nil {
			t.Fatal(err)
		}
		newID, _ := parseCmuxSurfaceResource(j.SeatOp.NewResource)
		f.srv.closeSurface(newID)

		failProviderExecForTest(t, f.root, "coder", j.SeatOp.SeatNonce)

		abandon.CrashHook = func(stage string) error {
			if stage == "seat_cmux_settling_written" {
				return errors.New("crash after Abandon journal")
			}
			return nil
		}
		if res := ReplaceSeat(abandon); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("Abandon journal crash = %+v", res)
		}
		res := ReplaceSeat(f.replace)
		if res.ExitCode != 0 || res.Outcome != "abandoned_failed" || res.Binding != "updated" {
			t.Fatalf("plain Abandon resume = %+v", res)
		}
		if b := loadCmuxBinding(t, f.root); !slices.Equal(boundHandlesSorted(b), []string{"lead"}) {
			t.Fatalf("settled binding = %+v", b)
		}
		if gotConv, err := LoadConversation(f.root, "coder"); err != nil || !reflect.DeepEqual(gotConv, f.priorConv) {
			t.Fatalf("prior conv not restored: %+v err=%v", gotConv, err)
		}
		if _, hasT, err := loadOptionalExecutionTicket(f.root, "coder"); err != nil || hasT {
			t.Fatalf("untouched prior ticket should be retired: has=%v err=%v", hasT, err)
		}
	})

	t.Run("published_before_journal_clear_finishes", func(t *testing.T) {
		t.Parallel()
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		req := f.replace
		req.CrashHook = func(stage string) error {
			if stage == "seat_cmux_binding_published" {
				return errors.New("boom published")
			}
			return nil
		}
		if res := ReplaceSeat(req); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("crash published = %+v", res)
		}
		editCmuxTicket(t, f.root, "coder", func(ticket *ExecutionTicket) {
			if ticket.CmuxSeat != nil && ticket.CmuxSeat.Holder != nil {
				ticket.CmuxSeat.Holder.ProcessStart = "other-seat-start"
				ticket.ExecutionProcess = ticket.CmuxSeat.Holder
			}
		})
		res := ReplaceSeat(f.replace)
		if res.ExitCode != 6 || res.Reason != "seat_replace_exited_after_ack" || res.Binding != "updated" {
			t.Fatalf("finish published = %+v", res)
		}
		if _, hasJ, err := loadOptionalJournal(f.root); err != nil || hasJ {
			t.Fatalf("journal not cleared: has=%v err=%v", hasJ, err)
		}
	})

	t.Run("absent_target_enforces_wake_vacancy_and_lost_sibling_refusal", func(t *testing.T) {
		t.Parallel()
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		f.backend.sleep = func(context.Context, time.Duration) error { return errors.New("bounded poll") }
		f.onSubmit = func(LaunchJournal) {}
		if res := ReplaceSeat(f.replace); res.ExitCode != 6 || res.Reason != "seat_replace_unconfirmed" {
			t.Fatalf("unconfirmed = %+v", res)
		}
		j, err := LoadJournal(f.root)
		if err != nil {
			t.Fatal(err)
		}
		newID, _ := parseCmuxSurfaceResource(j.SeatOp.NewResource)
		f.srv.closeSurface(newID)

		blocked := f.replace
		blocked.AbandonFailed = true
		blocked.CheckTargetVacant = func(_ *fsq.DeliveryRoot, _ string) (string, error) {
			return "wake_active_or_unverified", errors.New("active wake")
		}
		if res := ReplaceSeat(blocked); res.ExitCode != 6 || res.Reason != "wake_active_or_unverified" {
			t.Fatalf("active wake should refuse absent target: %+v", res)
		}

		// Lost sibling after settling journal written refuses without mutating binding.
		origBinding := loadCmuxBinding(t, f.root)
		lostSib := f.replace
		lostSib.AbandonFailed = true
		lostSib.CrashHook = func(stage string) error {
			if stage == "seat_cmux_settling_written" {
				f.srv.mu.Lock()
				f.srv.workspaces = nil
				f.srv.mu.Unlock()
			}
			return nil
		}
		if res := ReplaceSeat(lostSib); res.ExitCode != 6 || res.Reason != "layout_changed" {
			t.Fatalf("lost sibling = %+v", res)
		}
		if b := loadCmuxBinding(t, f.root); !reflect.DeepEqual(b, origBinding) {
			t.Fatalf("binding mutated despite lost sibling: %+v", b)
		}
	})

	t.Run("acked_then_exited", func(t *testing.T) {
		t.Parallel()
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		f.onSubmit = func(j LaunchJournal) {
			ackCmuxTicket(t, f.root, j.SeatOp.Handle)
			editCmuxTicket(t, f.root, j.SeatOp.Handle, func(ticket *ExecutionTicket) {
				ticket.CmuxSeat.Holder.ProcessStart = "exited-after-ack"
				ticket.ExecutionProcess = ticket.CmuxSeat.Holder
			})
		}
		res := ReplaceSeat(f.replace)
		if res.ExitCode != 6 || res.Reason != "seat_replace_exited_after_ack" || res.Binding != "updated" {
			t.Fatalf("exited after ack = %+v", res)
		}
		if _, hasJ, err := loadOptionalJournal(f.root); err != nil || hasJ {
			t.Fatalf("journal should be cleared: has=%v err=%v", hasJ, err)
		}
	})
}

func TestCmuxReplaceSeatRejectsMismatchedSurfaceEnvironment(t *testing.T) {
	f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
	t.Setenv("CMUX_SURFACE_ID", "019c5a10-75d8-7eef-8db7-ffffffffffff")
	var dispatchErr error
	f.backend.sleep = func(context.Context, time.Duration) error { return errors.New("bounded poll") }
	f.onSubmit = func(j LaunchJournal) {
		ticket, err := LoadExecutionTicket(f.root, j.SeatOp.Handle)
		if err != nil {
			t.Fatal(err)
		}
		dispatchErr = verifyCmuxDispatch(f.root, ticket)
	}
	_ = ReplaceSeat(f.replace)
	if dispatchErr == nil || !strings.Contains(dispatchErr.Error(), "CMUX_SURFACE_ID") {
		t.Fatalf("expected CMUX_SURFACE_ID mismatch error, got %v", dispatchErr)
	}
}

func TestCmuxRemoveSeatHappyPathRefusalsAndCrashRecovery(t *testing.T) {
	t.Run("absent_surface_happy_path", func(t *testing.T) {
		t.Parallel()
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		origBinding := loadCmuxBinding(t, f.root)
		leadTicketBefore, err := LoadExecutionTicket(f.root, "lead")
		if err != nil {
			t.Fatal(err)
		}

		dry := f.remove
		dry.DryRun = true
		if dryRes := RemoveSeat(dry); dryRes.ExitCode != 0 || dryRes.Outcome != "would_remove" || dryRes.Target.Ticket != "would_remove" {
			t.Fatalf("dry remove = %+v", dryRes)
		}

		res := RemoveSeat(f.remove)
		if res.ExitCode != 0 || res.Outcome != "removed" || res.Binding != "updated" ||
			res.LayoutGeneration != origBinding.LaunchNonce || res.Generation == origBinding.EffectiveGeneration() ||
			res.Target.Ticket != "removed" || res.Target.Conversation != "preserved" || res.Target.Mailbox != "preserved" ||
			!reflect.DeepEqual(res.SiblingsUntouched, []string{"lead"}) {
			t.Fatalf("remove = %+v", res)
		}
		afterBinding := loadCmuxBinding(t, f.root)
		if afterBinding.LaunchNonce != origBinding.LaunchNonce || afterBinding.Revision != res.Generation ||
			!slices.Equal(boundHandlesSorted(afterBinding), []string{"lead"}) {
			t.Fatalf("after binding = %+v", afterBinding)
		}
		if _, hasT, err := loadOptionalExecutionTicket(f.root, "coder"); err != nil || hasT {
			t.Fatalf("coder ticket should be retired: has=%v err=%v", hasT, err)
		}
		if gotConv, err := LoadConversation(f.root, "coder"); err != nil || !reflect.DeepEqual(gotConv, f.priorConv) {
			t.Fatalf("coder conv must be preserved: %+v err=%v", gotConv, err)
		}
		if leadAfter, err := LoadExecutionTicket(f.root, "lead"); err != nil || !reflect.DeepEqual(leadAfter, leadTicketBefore) {
			t.Fatalf("lead ticket mutated: %+v err=%v", leadAfter, err)
		}
	})

	t.Run("open_surface", func(t *testing.T) {
		t.Parallel()
		open := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", false)
		if res := RemoveSeat(open.remove); res.ExitCode != 6 || res.Reason != "seat_live_or_unverified" {
			t.Fatalf("open surface remove = %+v", res)
		}
	})

	t.Run("declaration_first", func(t *testing.T) {
		t.Parallel()
		decl := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		decl.removeCfg = decl.cfg
		if res := RemoveSeat(decl.remove); res.ExitCode != 6 || res.Reason != "seat_still_declared" {
			t.Fatalf("still declared = %+v", res)
		}
	})

	t.Run("last_bound_seat", func(t *testing.T) {
		t.Parallel()
		solo := newCmuxSeatFixture(t, []string{"solo"}, "solo", true)
		if res := RemoveSeat(solo.remove); res.ExitCode != 6 || res.Reason != "last_bound_seat" {
			t.Fatalf("last bound seat = %+v", res)
		}
	})

	t.Run("moved_seat", func(t *testing.T) {
		t.Parallel()
		moved := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		binding := loadCmuxBinding(t, moved.root)
		res, _ := findBoundResource(binding, "coder")
		oldID, _ := parseCmuxSurfaceResource(res.OpaqueID)
		moved.srv.mu.Lock()
		moved.srv.workspaces = append(moved.srv.workspaces, fakeCmuxWorkspace{
			ID: moved.srv.nextUUID(), Title: "other", WindowID: moved.srv.windowID,
			Panes: []fakeCmuxPane{{ID: moved.srv.nextUUID(), Surfaces: []fakeCmuxSurface{{ID: oldID, Type: "terminal"}}}},
		})
		moved.srv.mu.Unlock()
		if got := RemoveSeat(moved.remove); got.ExitCode != 6 || got.Reason != "seat_leaf_moved" {
			t.Fatalf("moved remove = %+v", got)
		}
	})

	t.Run("post_close_redeclaration_preserves_mutated_journal", func(t *testing.T) {
		t.Parallel()
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		calls := 0
		f.remove.LoadConfig = func() (ProjectConfig, error) {
			calls++
			if calls >= 3 {
				return f.cfg, nil
			}
			return f.removeCfg, nil
		}
		if res := RemoveSeat(f.remove); res.ExitCode != 6 || res.Reason != "seat_still_declared" {
			t.Fatalf("post-close redeclaration = %+v", res)
		}
		if j, hasJ, err := loadOptionalJournal(f.root); err != nil || !hasJ || j.SeatOp == nil || j.SeatOp.Phase != SeatOpPhaseMutated {
			t.Fatalf("mutated journal must be preserved: has=%v j=%+v err=%v", hasJ, j, err)
		}
	})

	t.Run("post_close_stop_wake_refuses_preserving_mutated_journal", func(t *testing.T) {
		t.Parallel()
		f2 := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		req := f2.remove
		req.Stop = true
		planCalls := 0
		req.PlanStopSeats = func(sReq StopSeatsRequest) (StopSeatPlan, string, string, error) {
			planCalls++
			if planCalls == 1 {
				sReq.Targets[0].StopState = "already_exited"
				sReq.Targets[0].WakeState = "would_retire"
				return removeStopSeatPlan{apply: func(targets []LayoutCloseTarget, _ func() error) (string, string, error) {
					targets[0].WakeState = "retired"
					return "", "", nil
				}}, "", "", nil
			}
			sReq.Targets[0].WakeState = "would_retire"
			return nil, "", "", nil
		}
		if res := RemoveSeat(req); res.ExitCode != 6 || res.Reason != "wake_changed" {
			t.Fatalf("post-close new wake = %+v", res)
		}
		if j, hasJ, err := loadOptionalJournal(f2.root); err != nil || !hasJ || j.SeatOp == nil || j.SeatOp.Phase != SeatOpPhaseMutated {
			t.Fatalf("mutated journal must be preserved: has=%v j=%+v err=%v", hasJ, j, err)
		}
	})

	for _, stage := range []string{"seat_remove_mutated", "seat_remove_binding_published"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			f3 := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
			cReq := f3.remove
			cReq.CrashHook = func(s string) error {
				if s == stage {
					return errors.New("boom " + stage)
				}
				return nil
			}
			if res := RemoveSeat(cReq); res.ExitCode != 6 || res.Reason != "crash_injected" {
				t.Fatalf("crash at %s = %+v", stage, res)
			}
			res := RemoveSeat(f3.remove)
			if res.ExitCode != 0 || res.Outcome != "removed" {
				t.Fatalf("recover %s = %+v", stage, res)
			}
			if _, hasJ, err := loadOptionalJournal(f3.root); err != nil || hasJ {
				t.Fatalf("journal not cleared after %s: has=%v err=%v", stage, hasJ, err)
			}
		})
	}
}

// Regression for prepub review finding on 39d7a6d7 (agent-message-queue-oalz):
// unscoped `cmux list-workspaces` lists only the current window, so seat
// replace, remove, and crash recovery must read the bound workspace from the
// all-window tree when the bound workspace lives in another cmux window.
func TestCmuxReplaceAndRemoveSeatInNonCurrentWindow(t *testing.T) {
	focusOtherWindow := func(srv *fakeCmuxServer) {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		otherWin := srv.nextUUID()
		srv.workspaces = append(srv.workspaces, fakeCmuxWorkspace{
			ID: srv.nextUUID(), Title: "other-window", WindowID: otherWin, Selected: true,
			Panes: []fakeCmuxPane{{ID: srv.nextUUID(), Surfaces: []fakeCmuxSurface{{ID: srv.nextUUID(), Type: "terminal"}}}},
		})
		srv.currentWindowID = otherWin
	}

	t.Run("replace_dry_run_apply_and_recovery_in_non_current_window", func(t *testing.T) {
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		focusOtherWindow(f.srv)

		dry := f.replace
		dry.DryRun = true
		if res := ReplaceSeat(dry); res.ExitCode != 0 || res.Outcome != "would_replace" {
			t.Fatalf("replace dry-run in other window = %+v", res)
		}

		if res := ReplaceSeat(f.replace); res.ExitCode != 0 || res.Outcome != "replaced" {
			t.Fatalf("replace apply in other window = %+v", res)
		}

		f2 := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		focusOtherWindow(f2.srv)
		cReq := f2.replace
		cReq.CrashHook = func(stage string) error {
			if stage == "seat_cmux_binding_published" {
				return errors.New("boom published")
			}
			return nil
		}
		if res := ReplaceSeat(cReq); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("replace crash at published in other window = %+v", res)
		}
		editCmuxTicket(t, f2.root, "coder", func(ticket *ExecutionTicket) {
			if ticket.CmuxSeat != nil && ticket.CmuxSeat.Holder != nil {
				ticket.CmuxSeat.Holder.ProcessStart = "other-seat-start"
				ticket.ExecutionProcess = ticket.CmuxSeat.Holder
			}
		})
		if res := ReplaceSeat(f2.replace); res.ExitCode != 6 || res.Reason != "seat_replace_exited_after_ack" || res.Binding != "updated" {
			t.Fatalf("replace recovery in other window = %+v", res)
		}
		if _, hasJ, err := loadOptionalJournal(f2.root); err != nil || hasJ {
			t.Fatalf("journal not cleared after recovery in other window: has=%v err=%v", hasJ, err)
		}
	})

	t.Run("remove_dry_run_apply_and_recovery_in_non_current_window", func(t *testing.T) {
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		focusOtherWindow(f.srv)

		dry := f.remove
		dry.DryRun = true
		if res := RemoveSeat(dry); res.ExitCode != 0 || res.Outcome != "would_remove" {
			t.Fatalf("remove dry-run in other window = %+v", res)
		}

		cReq := f.remove
		cReq.CrashHook = func(stage string) error {
			if stage == "seat_remove_mutated" {
				return errors.New("boom mutated")
			}
			return nil
		}
		if res := RemoveSeat(cReq); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("remove crash at mutated in other window = %+v", res)
		}
		if res := RemoveSeat(f.remove); res.ExitCode != 0 || res.Outcome != "removed" {
			t.Fatalf("remove recovery in other window = %+v", res)
		}
	})

	// Regression for prepub review finding on 37c0f7bf (agent-message-queue-oalz):
	// restoreCmuxWindowSelectedWorkspace must preserve the original window ID and
	// skip selection restore if the saved workspace moved to another window or the
	// temporary selection is no longer current in that window.
	t.Run("selection_restore_skips_moved_workspace_and_restores_same_window", func(t *testing.T) {
		addSavedSiblingWS := func(f *cmuxSeatFixture) (savedWS, boundWS string) {
			f.srv.mu.Lock()
			defer f.srv.mu.Unlock()
			boundWS = f.srv.workspaces[0].ID
			f.srv.workspaces[0].Selected = false
			savedWS = f.srv.nextUUID()
			f.srv.workspaces = append(f.srv.workspaces, fakeCmuxWorkspace{
				ID: savedWS, Title: "saved-sibling", WindowID: f.srv.workspaces[0].WindowID, Selected: true,
				Panes: []fakeCmuxPane{{ID: f.srv.nextUUID(), Surfaces: []fakeCmuxSurface{{ID: f.srv.nextUUID(), Type: "terminal"}}}},
			})
			f.srv.unhealthy = true
			return savedWS, boundWS
		}

		// Case 1: saved workspace moves to a different window before restore -> must NOT select it.
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		savedWS, boundWS := addSavedSiblingWS(f)
		req := f.replace
		req.CrashHook = func(stage string) error {
			if stage == "seat_cmux_ticket_staged" {
				f.srv.mu.Lock()
				otherWin := f.srv.nextUUID()
				for i := range f.srv.workspaces {
					if f.srv.workspaces[i].ID == savedWS {
						f.srv.workspaces[i].WindowID = otherWin
						f.srv.workspaces[i].Selected = false
					}
				}
				f.srv.mu.Unlock()
			}
			return nil
		}
		beforeOps := len(f.srv.ops())
		if res := ReplaceSeat(req); res.ExitCode != 0 || res.Outcome != "replaced" {
			t.Fatalf("replace with moved saved workspace = %+v", res)
		}
		var selects []string
		for _, op := range f.srv.ops()[beforeOps:] {
			if cmuxArgvHas(op, "select-workspace") {
				selects = append(selects, cmuxArgvValue(op, "--workspace"))
			}
		}
		if !slices.Equal(selects, []string{boundWS}) {
			t.Fatalf("select-workspace targets = %v, want only temporary [%s] (must skip moved saved workspace %s)", selects, boundWS, savedWS)
		}

		// Case 2: saved workspace stays in bound window and temporary selection stays current -> restores savedWS.
		f2 := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		savedWS2, boundWS2 := addSavedSiblingWS(f2)
		beforeOps2 := len(f2.srv.ops())
		if res := ReplaceSeat(f2.replace); res.ExitCode != 0 || res.Outcome != "replaced" {
			t.Fatalf("replace with stationary saved workspace = %+v", res)
		}
		var selects2 []string
		for _, op := range f2.srv.ops()[beforeOps2:] {
			if cmuxArgvHas(op, "select-workspace") {
				selects2 = append(selects2, cmuxArgvValue(op, "--workspace"))
			}
		}
		if !slices.Equal(selects2, []string{boundWS2, savedWS2}) {
			t.Fatalf("select-workspace targets = %v, want [%s %s]", selects2, boundWS2, savedWS2)
		}
	})
}

func TestCmuxModelDeclarationPersistence(t *testing.T) {
	exerciseBackendModelDeclaration(t, func(t *testing.T) (SeatReplaceRequest, string) {
		f := newCmuxSeatFixture(t, []string{"lead", "coder"}, "coder", true)
		return f.replace, f.priorConv.Identity.ID
	})
}
