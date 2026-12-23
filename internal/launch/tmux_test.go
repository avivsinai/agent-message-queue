package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestTmuxBackendLifecycleAndRecovery(t *testing.T) {
	testenv.LeaveCallerTmux(t)
	// Bead agent-message-queue-j51: this proof starts a real tmux server and
	// missed a 5s command deadline under load. It is not part of make ci.
	if os.Getenv("AMQ_TMUX_LIVE") != "1" {
		t.Skip("set AMQ_TMUX_LIVE=1 to run the real tmux lifecycle proof")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	project := t.TempDir()
	root := tmuxTestRoot(t, "claude", "codex")
	fakeAMQ := filepath.Join(t.TempDir(), "amq")
	if err := os.WriteFile(fakeAMQ, []byte("#!/bin/sh\nexec /bin/sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	nonce := "019c5a10-75d8-7eef-8db7-5ee77f70e7a5"
	plan := Plan{Version: PlanVersion, Agents: []AgentPlan{
		{Handle: "claude", Argv: []string{"/bin/sleep", "60"}, Cwd: project, AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh, LaunchNonce: nonce, ConversationID: "019c5a10-75d8-7eef-8db7-5ee77f70e7a6"},
		{Handle: "codex", Argv: []string{"/bin/sleep", "60"}, Cwd: project, AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh, LaunchNonce: nonce, ConversationID: "019c5a10-75d8-7eef-8db7-5ee77f70e7a7"},
	}}
	backend := NewTmuxBackend("tmux")
	backend.socketName = fmt.Sprintf("amq-test-%d-%d", os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() { stopTmuxTestServer(t, backend) })

	detect := backend.Detect()
	if !detect.Available {
		t.Fatalf("Detect = %#v", detect)
	}
	if detect.Profile.VersionRange != tmuxProfileVersionRange || !detect.Profile.Has(CapReclaim) {
		t.Fatalf("profile = %#v", detect.Profile)
	}
	created, err := backend.Create(CreateRequest{
		ProjectRoot: project, Session: "collab", Plan: plan, AMQPath: fakeAMQ, Root: root,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.Outcome != OutcomeCreated || len(withoutTmuxEpoch(created.Binding.Resources.Resources)) != 3 {
		t.Fatalf("Create = %#v", created)
	}
	inspection, err := backend.Inspect(InspectRequest{Binding: created.Binding, Root: root})
	if err != nil || inspection.Status != InspectPresent {
		t.Fatalf("Inspect = %#v, %v", inspection, err)
	}

	journal := LaunchJournal{
		ProjectIdentity: project, Session: "collab", Plan: plan, LaunchNonce: nonce,
		HostIdentity: detect.HostIdentity, InstanceIdentity: detect.InstanceIdentity,
		Backend: LauncherTMux, Profile: detect.Profile.Identity(),
	}
	journal.RootIdentity, err = canonicalIdentity(root.Base())
	if err != nil {
		t.Fatal(err)
	}
	journal.RootPhysical, _ = fsq.StableTreeIdentityInfo(root.FileInfo())
	reclaimed, err := backend.Reclaim(ReclaimRequest{Context: context.Background(), Journal: journal, Root: root})
	if err != nil || reclaimed.Status != ReclaimAdoptable || len(reclaimed.Resources) != 3 {
		t.Fatalf("Reclaim = %#v, %v", reclaimed, err)
	}

	if _, err := backend.Create(CreateRequest{ProjectRoot: project, Session: "collab", Plan: plan, AMQPath: fakeAMQ, Root: root}); err == nil {
		t.Fatal("duplicate Create succeeded")
	}
	afterDuplicate, _ := backend.Inspect(InspectRequest{Binding: created.Binding, Root: root})
	if afterDuplicate.Status != InspectPresent {
		t.Fatalf("duplicate Create changed live resource: %#v", afterDuplicate)
	}

	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	name, err := tmuxSessionName(project, "collab")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.run(ctx, backend.args("set-environment", "-t", "="+name, tmuxNonceEnvironment, "foreign")...); err != nil {
		t.Fatal(err)
	}
	foreign, _ := backend.Reclaim(ReclaimRequest{Context: ctx, Journal: journal, Root: root})
	if foreign.Status != ReclaimForeign {
		t.Fatalf("foreign Reclaim = %#v", foreign)
	}
	if _, err := backend.run(ctx, backend.args("set-environment", "-t", "="+name, tmuxNonceEnvironment, nonce)...); err != nil {
		t.Fatal(err)
	}
	foreignBinding := created.Binding
	foreignBinding.InstanceIdentity = "tmux-socket:/foreign"
	foreignInspection, err := backend.Inspect(InspectRequest{Binding: foreignBinding, Root: root})
	if err != nil || foreignInspection.Status != InspectUnknown {
		t.Fatalf("foreign Inspect = %#v, %v", foreignInspection, err)
	}

	closed, err := backend.Close(CloseRequest{Binding: created.Binding, Root: root})
	if err != nil || closed.Outcome != OutcomeClosed {
		t.Fatalf("Close = %#v, %v", closed, err)
	}
	absent, err := backend.Inspect(InspectRequest{Binding: created.Binding, Root: root})
	if err != nil || absent.Status != InspectAbsent {
		t.Fatalf("Inspect after Close = %#v, %v", absent, err)
	}
}

func TestTmuxReconcileCrashRestartThenRelaunchResumes(t *testing.T) {
	testenv.LeaveCallerTmux(t)
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	backend := NewTmuxBackend("tmux")
	backend.socketName = fmt.Sprintf("amq-restart-%d-%d", os.Getpid(), time.Now().UnixNano())
	backend.focus = func(context.Context, string) error { return nil }
	req := reconcileFixture(t, backend)
	fakeAMQ := filepath.Join(t.TempDir(), "amq")
	if err := os.WriteFile(fakeAMQ, []byte("#!/bin/sh\nexec /bin/sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Register after every TempDir used by the live pane so process teardown
	// runs before Go removes those directories.
	t.Cleanup(func() { stopTmuxTestServer(t, backend) })
	req.AMQPath = fakeAMQ
	req.HostIdentity = backend.Detect().HostIdentity
	crash := fmt.Errorf("injected process crash")
	req.CrashHook = func(stage string) error {
		if stage == "backend_created" {
			return crash
		}
		return nil
	}
	first, err := Reconcile(req)
	if !errors.Is(err, crash) || first.Plan == nil {
		t.Fatalf("crashed Reconcile = %#v, %v", first, err)
	}
	if _, err := LoadJournal(req.Root); err != nil {
		t.Fatalf("journal after crash: %v", err)
	}
	req.CrashHook = nil
	recovered, err := Reconcile(req)
	if err != nil || recovered.AggregateCode != 0 || recovered.Recovery == nil || recovered.Recovery.Status != ReclaimAdoptable {
		t.Fatalf("recovered Reconcile = %#v, %v", recovered, err)
	}
	binding, err := LoadBinding(req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadJournal(req.Root); !os.IsNotExist(err) {
		t.Fatalf("journal after recovery: %v", err)
	}
	ticket, err := LoadExecutionTicket(req.Root, "claude")
	if err != nil || ticket.State != ExecutionPending {
		t.Fatalf("recovered execution ticket = %#v, %v", ticket, err)
	}
	if _, err := PrepareExecution(req.Root, "claude", ticket.LaunchNonce, ExecutionEnvelope{
		Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable,
		ProviderExecutable: ticket.ProviderExecutable, TargetArgv: ticket.TargetArgv, Execution: ticket.Execution,
	}); err != nil {
		t.Fatalf("provider start acknowledgement = %v", err)
	}
	relaunched, err := Reconcile(req)
	if err != nil || relaunched.AggregateCode != 0 || relaunched.Outcome != OutcomeAttached || relaunched.Agents[0].ConversationDisposition != DispositionResumed {
		t.Fatalf("resume Reconcile = %#v, %v", relaunched, err)
	}
	inspection, err := backend.Inspect(InspectRequest{Binding: binding, Root: req.Root})
	if err != nil || inspection.Status != InspectPresent {
		t.Fatalf("resource after resume = %#v, %v", inspection, err)
	}
}

func tmuxTestRoot(t *testing.T, handles ...string) *fsq.DeliveryRoot {
	t.Helper()
	path := t.TempDir()
	if err := fsq.EnsureRootDirs(path); err != nil {
		t.Fatal(err)
	}
	config := `{"version":1,"agents":["` + strings.Join(handles, `","`) + `"]}`
	if err := os.WriteFile(filepath.Join(path, "meta", "config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	authorization, _, err := fsq.OpenMailboxConfigAuthorization(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = authorization.Close() })
	repaired := fsq.RepairMailboxLayoutForAgentsWithAuthorization(root, authorization, handles)
	if repaired.Status != "repaired" {
		t.Fatalf("repair mailbox root: %#v", repaired)
	}
	return root
}

func stopTmuxTestServer(t *testing.T, backend *TmuxBackend) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	output, err := backend.run(ctx, backend.args("list-panes", "-a", "-F", "#{pane_pid}")...)
	if err != nil {
		if tmuxNoServer(output, backend.socketPath(), err) {
			removeTmuxTestSocket(t, backend)
		}
		return
	}
	pids := make([]int, 0, 2)
	for _, field := range strings.Fields(output) {
		pid, parseErr := strconv.Atoi(field)
		if parseErr != nil || pid <= 0 {
			t.Fatalf("parse tmux test pane pid %q", field)
		}
		pids = append(pids, pid)
	}
	if len(pids) == 0 {
		t.Fatal("tmux test server reported no panes")
	}
	if output, err := backend.run(ctx, backend.args("kill-server")...); err != nil {
		t.Fatalf("kill tmux test server: %v\n%s", err, output)
	}
	removeTmuxTestSocket(t, backend)
	deadline := time.Now().Add(backendCommandTimeout)
	for {
		live := pids[:0]
		for _, pid := range pids {
			if processAlive(pid) {
				live = append(live, pid)
			}
		}
		pids = live
		if len(pids) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("tmux test teardown left pane pids alive after %s: %v", backendCommandTimeout, pids)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTmuxFocusHonorsTerminalForPerson(t *testing.T) {
	for _, tt := range []struct {
		name        string
		interactive bool
		want        string
	}{
		{name: "interactive", interactive: true},
		{name: "no terminal", want: "this run has no terminal for a person; from a terminal outside tmux, run tmux -L 'vuaw socket with spaces' attach-session -t =amq-project-demo"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := NewTmuxBackend("tmux")
			b.socketName = "vuaw socket with spaces"
			b.hostname = func() (string, error) { return "host", nil }
			b.getenv = func(string) string { return "" }
			var focused string
			b.focus = func(_ context.Context, id string) error { focused = id; return nil }
			var commands []string
			b.run = func(_ context.Context, args ...string) (string, error) {
				args = args[2:] // Explicit private socket.
				commands = append(commands, strings.Join(args, " "))
				switch args[0] {
				case "has-session":
					return "", nil
				case "show-environment":
					return "AMQ_LAUNCH_NONCE=nonce\n", nil
				case "display-message":
					return "$1\n", nil
				case "list-panes":
					return "$1|amq-project-demo|%1|claude\n", nil
				default:
					t.Fatalf("unexpected tmux query %v", args)
					return "", nil
				}
			}
			result, err := b.Focus(FocusRequest{Interactive: tt.interactive, Binding: BindingRecord{
				Version: BindingVersion, Backend: LauncherTMux, HostIdentity: "host", InstanceIdentity: "tmux-socket:" + b.socketPath(),
				Profile: TmuxProfile().Identity(), LaunchNonce: "nonce",
				Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{
					{OpaqueID: tmuxSessionResource("$1", "amq-project-demo")}, {OpaqueID: tmuxPaneResource("%1"), Agent: "claude"},
				}},
			}})
			if err != nil {
				t.Fatal(err)
			}
			if result.Outcome != OutcomeAttached || result.Evidence != tt.want || focused != map[bool]string{true: "$1"}[tt.interactive] {
				t.Fatalf("focus=%#v called=%q", result, focused)
			}
			for _, command := range commands {
				if strings.HasPrefix(command, "switch-client ") || strings.HasPrefix(command, "attach-session ") {
					t.Fatalf("focus sent terminal access through the command reader: %v", commands)
				}
			}
		})
	}
}

func TestTmuxInsideWithoutClientDoesNotFocusHealthySession(t *testing.T) {
	b := NewTmuxBackend("tmux")
	b.hostname = func() (string, error) { return "host", nil }
	b.getenv = func(name string) string {
		if name == "TMUX" {
			return "/owned/socket with spaces,1,0"
		}
		return ""
	}
	var commands []string
	b.run = func(_ context.Context, args ...string) (string, error) {
		args = args[2:] // Production resolves the caller's own socket.
		commands = append(commands, strings.Join(args, " "))
		switch args[0] {

		case "has-session":
			return "", nil
		case "show-environment":
			return "AMQ_LAUNCH_NONCE=nonce\n", nil
		case "list-clients":
			return "", nil
		case "display-message":
			return "1\n", nil
		case "list-panes":
			return "$1|amq-project-demo|%1|claude\n", nil
		case "switch-client":
			return "", errors.New("no current client")
		default:
			t.Fatalf("unexpected tmux query %v", args)
			return "", nil
		}
	}
	result, err := b.Focus(FocusRequest{Binding: BindingRecord{
		Version: BindingVersion, Backend: LauncherTMux, HostIdentity: "host", InstanceIdentity: "tmux-socket:/owned/socket with spaces",
		Profile: TmuxProfile().Identity(), LaunchNonce: "nonce",
		Resources: ResourceIdentitySet{Version: ResourceSetVersion, Resources: []ResourceIdentity{
			{OpaqueID: tmuxSessionResource("$1", "amq-project-demo")}, {OpaqueID: tmuxPaneResource("%1"), Agent: "claude"},
		}},
	}})
	if err != nil {
		t.Fatalf("healthy session with no attached client cannot be focused: %v; commands: %v", err, commands)
	}
	if result.Outcome != OutcomeAttached || result.Evidence != "no tmux client is attached; from a terminal outside tmux, run tmux -S '/owned/socket with spaces' attach-session -t =amq-project-demo" {
		t.Fatalf("focus = %#v", result)
	}
	wantCommands := []string{"has-session", "show-environment", "list-panes", "list-clients"}
	if len(commands) != len(wantCommands) {
		t.Fatalf("no-client query must replace switch-client: %v", commands)
	}
	for i, command := range commands {
		if !strings.HasPrefix(command, wantCommands[i]+" ") {
			t.Fatalf("unexpected focus query: %v", commands)
		}
	}
	if commands[len(commands)-1] != "list-clients -F #{client_name}" {
		t.Fatalf("wrong client fact query: %v", commands)
	}
}

func TestTmuxRespawnsOneRetainedGeneration(t *testing.T) {
	if os.Getenv("AMQ_TMUX_LIVE") != "1" {
		t.Skip("set AMQ_TMUX_LIVE=1 for the real tmux respawn boundary")
	}
	testenv.LeaveCallerTmux(t)
	b := NewTmuxBackend("tmux")
	b.socketName = fmt.Sprintf("amq-retained-%d-%d", os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() { stopTmuxTestServer(t, b) })
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	out, err := b.run(ctx, b.args("new-session", "-d", "-P", "-F", "#{pane_id}", "read ignored")...)
	if err != nil {
		t.Fatal(err)
	}
	pane := strings.TrimSpace(out)
	agent := AgentPlan{Handle: "builder", LaunchNonce: "019c5a10-75d8-7eef-8db7-5ee77f70e7a5"}
	if err = b.markPane(ctx, pane, agent, agent.LaunchNonce, true); err != nil {
		t.Fatal(err)
	}
	if _, err = b.run(ctx, b.args("send-keys", "-t", pane, "Enter")...); err != nil {
		t.Fatal(err)
	}
	var old tmuxSeatView
	for {
		old, err = b.seatView(ctx, pane)
		if err != nil {
			t.Fatal(err)
		}
		if old.dead {
			break
		}
		if err = sleepContext(ctx, 10*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	const next = "019c5a10-75d8-7eef-8db7-5ee77f70e7a6"
	if err = b.respawnRetained(ctx, old, next, "exec /bin/sleep 30"); err != nil {
		t.Fatal(err)
	}
	live, err := b.seatView(ctx, pane)
	if err != nil || live.dead || live.generation != next {
		t.Fatalf("respawn: %+v, %v", live, err)
	}
	if err = b.respawnRetained(ctx, old, next, "exec /bin/sleep 30"); err == nil {
		t.Fatal("replayed the consumed pane generation")
	}
	after, err := b.seatView(ctx, pane)
	if err != nil || after != live {
		t.Fatalf("replay changed live pane: %+v, %v", after, err)
	}
}

// tmux leaves its socket file behind after the server exits. Only a private
// server's exact socket path is removed, never the default one.
func removeTmuxTestSocket(t *testing.T, backend *TmuxBackend) {
	t.Helper()
	if backend.socketName == "" || backend.socketName == "default" {
		return
	}
	if err := os.Remove(backend.socketPath()); err != nil && !os.IsNotExist(err) {
		t.Errorf("remove tmux test socket: %v", err)
	}
}
