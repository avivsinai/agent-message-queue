//go:build darwin || linux

package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Use the real generated Claude carriers without spawning claude for detection.
type seatReplaceClaudeAdapter struct{ *ClaudeAdapter }

func (seatReplaceClaudeAdapter) Capabilities(context.Context) AdapterCapabilities {
	return AdapterCapabilities{
		Provider: ClaudeProvider, Mode: AdapterModeMint,
		Available: true, Fresh: true, Resume: true, ProviderVersion: "test",
	}
}

type seatReplacePiAdapter struct{ *PiAdapter }

func (seatReplacePiAdapter) Capabilities(context.Context) AdapterCapabilities {
	return AdapterCapabilities{
		Provider: PiProvider, Mode: AdapterModeMint,
		Available: true, Fresh: true, Resume: true, ProviderVersion: "1.2.0",
	}
}

type seatReplaceFixture struct {
	t               *testing.T
	req             SeatReplaceRequest
	backend         *TmuxBackend
	binding         BindingRecord
	holder          HolderIdentity
	panes           map[string]*tmuxSeatView
	closedPanes     []string
	respawned       []string
	onRespawn       func(pane, nonce string) string
	ackDelay        chan struct{}
	ackDone         chan struct{}
	ackAfterCleanup chan struct{}
	ackReleaseOnce  sync.Once
	ackWG           sync.WaitGroup
}

func newSeatReplaceFixture(t *testing.T, handles []string, deadHandle string) *seatReplaceFixture {
	t.Helper()
	f := &seatReplaceFixture{t: t}
	baseReq := reconcileFixture(t, &reconcileBackend{name: LauncherTMux})
	holder, err := HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	// Avoid RunsUnderProcess(holder) matching our test process as a live seat!
	// Use a distinct dead/synthetic PID for seat holders and mock inspectProcess
	// for live siblings so verifyCallerOutsideBoundSeats distinguishes caller from seats.
	siblingPID := 2147483645
	deadPID := 2147483647
	origInspect := inspectProcess
	inspectProcess = func(pid int) processInfo {
		if pid == siblingPID {
			return processInfo{PID: pid, Running: true, StartToken: "sibling-start", BootID: holder.BootID}
		}
		if pid == deadPID {
			return processInfo{PID: pid, Running: false}
		}
		return origInspect(pid)
	}
	t.Cleanup(func() { inspectProcess = origInspect })

	amqPath, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	providerBin := filepath.Join(binDir, "claude")
	if err := os.WriteFile(providerBin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	b := NewTmuxBackend("tmux")
	b.socketName = "seat-replace-test"
	b.binary = amqPath
	b.hostname = func() (string, error) { return baseReq.HostIdentity, nil }

	f.backend = b
	f.holder = holder
	f.panes = make(map[string]*tmuxSeatView)
	b.run = f.runTmux

	binding := BindingRecord{
		BootID:           holder.BootID,
		Version:          BindingVersion,
		Backend:          LauncherTMux,
		HostIdentity:     baseReq.HostIdentity,
		InstanceIdentity: "tmux-socket:" + b.socketPath(),
		Profile:          TmuxProfile().Identity(),
		LaunchNonce:      testLaunchNonce,
		Resources: ResourceIdentitySet{
			Version: ResourceSetVersion,
			Resources: []ResourceIdentity{
				{OpaqueID: tmuxSessionResource("$1", "trial")},
				{OpaqueID: tmuxEpochPrefix + strconv.Itoa(holder.PID)},
				{OpaqueID: tmuxStartPrefix + "1"},
			},
		},
	}

	cfg := ProjectConfig{
		Schema:             ProjectConfigSchema,
		DefaultSession:     baseReq.Session,
		Layout:             baseReq.Config.Layout,
		RecoverExitedSeats: true,
		Agents:             make([]ProjectAgentConfig, 0, len(handles)),
	}
	adapter := seatReplaceClaudeAdapter{NewClaudeAdapter(ClaudeProvider)}
	adapters := map[string]HarnessAdapter{ClaudeProvider: adapter}

	lease, err := AcquireLease(baseReq.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(handles...); err != nil {
		t.Fatal(err)
	}
	for i, h := range handles {
		pane := fmt.Sprintf("%%%d", i+10)
		binding.Resources.Resources = append(binding.Resources.Resources, ResourceIdentity{
			OpaqueID: tmuxPaneResource(pane),
			Agent:    h,
		})
		cfg.Agents = append(cfg.Agents, ProjectAgentConfig{
			Handle: h, Adapter: ClaudeProvider, Command: []string{ClaudeProvider}, ResumePolicy: ResumeEnabled,
		})
		convID, err := generateNonce()
		if err != nil {
			t.Fatal(err)
		}
		conv := ConversationRecord{
			Version: ConversationVersion, Handle: h, State: CaptureReady, LaunchNonce: testLaunchNonce,
			Identity: ConversationIdentity{Provider: ClaudeProvider, ID: convID},
			ExecutionEvidence: &ConversationExecutionEvidence{
				Backend: LauncherTMux, Profile: binding.Profile, Outcome: OutcomeCreated,
				LaunchNonce: testLaunchNonce, ConversationID: convID,
			},
		}
		if err := WriteConversation(baseReq.Root, lease, conv); err != nil {
			t.Fatal(err)
		}
		ticket, err := NewExecutionTicket(ExecutionTicketRequest{
			Handle: h, LaunchNonce: testLaunchNonce, Mode: AdapterModeMint, Provider: ClaudeProvider,
			ConversationID: convID, Backend: LauncherTMux, Profile: binding.Profile,
			ProjectRoot: baseReq.ProjectRoot, SessionRoot: baseReq.Root.Base(), Cwd: baseReq.ProjectRoot,
			ProviderExecutable: providerBin, AMQExecutable: amqPath,
			TargetArgv: []string{providerBin, "--session-id", convID}, DynamicArgv: []DynamicArg{{Index: 2, Kind: DynamicArgConversationID}},
			DeclaredInputs: declaredConversationInputs(nil, nil),
		})
		if err != nil {
			t.Fatal(err)
		}
		ticket.RecoverExitedSeat = true
		seatHolder := HolderIdentity{PID: siblingPID, ProcessStart: "sibling-start", BootID: holder.BootID, PIDNamespace: holder.PIDNamespace}
		v := &tmuxSeatView{
			session: "$1", window: "@1", pane: pane, handle: h,
			layout: testLaunchNonce, generation: testLaunchNonce, epoch: "1",
			serverPID: holder.PID, panePID: siblingPID,
		}
		if h == deadHandle {
			v.dead = true
			v.deadTime = "12345"
			v.panePID = 0
			seatHolder = HolderIdentity{PID: deadPID, ProcessStart: "dead-start", BootID: holder.BootID, PIDNamespace: holder.PIDNamespace}
		}
		ticket.State = ExecutionAcknowledged
		ticket.Reason = "acknowledged"
		ticket.TmuxPane = &TmuxSeatProcess{
			Session: "$1", Window: "@1", Pane: pane, LayoutNonce: testLaunchNonce,
			Server: holder, PaneProcess: seatHolder, Exec: seatHolder,
		}
		if err := writeExecutionTicket(baseReq.Root, lease, ticket, false); err != nil {
			t.Fatal(err)
		}
		f.panes[pane] = v
	}
	if err := WriteBinding(baseReq.Root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	f.binding = binding
	sessionTrust, err := OpenSessionTrustStore(baseReq.TrustStore.stateDir, baseReq.ProjectRoot, "", baseReq.Root.Base())
	if err != nil {
		t.Fatal(err)
	}
	f.req = SeatReplaceRequest{
		Context:      context.Background(),
		ProjectRoot:  baseReq.ProjectRoot,
		Session:      baseReq.Session,
		Handle:       deadHandle,
		AMQPath:      amqPath,
		Root:         baseReq.Root,
		Config:       cfg,
		Adapters:     adapters,
		Backends:     map[string]Backend{LauncherTMux: b},
		TrustStore:   sessionTrust,
		HostIdentity: baseReq.HostIdentity,
		ConfirmTrust: func(Plan, string) (bool, error) { return true, nil },
		CheckSeatRuntime: func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
			return "wake/" + ticket.LaunchNonce, nil
		},
	}
	// Default respawn handler simulates amq __launch-exec acknowledging immediately.
	f.onRespawn = func(pane, nonce string) string {
		v := f.panes[pane]
		v.generation = nonce
		v.dead = false
		v.deadTime = ""
		v.panePID = siblingPID
		f.startAcknowledgement(v.handle, pane, nonce, siblingPID)
		return "dispatched"
	}
	t.Cleanup(func() {
		f.releaseAcknowledgement()
		f.ackWG.Wait()
	})
	return f
}

func (f *seatReplaceFixture) startAcknowledgement(handle, pane, nonce string, livePID int) {
	f.ackWG.Add(1)
	go func() {
		defer f.ackWG.Done()
		f.ackReplacement(handle, pane, nonce, livePID)
	}()
}

func (f *seatReplaceFixture) releaseAcknowledgement() {
	if f.ackDelay != nil {
		f.ackReleaseOnce.Do(func() { close(f.ackDelay) })
	}
}

func (f *seatReplaceFixture) ackReplacement(handle, pane, nonce string, livePID int) {
	if f.ackDone != nil {
		defer close(f.ackDone)
	}
	if f.ackDelay != nil {
		<-f.ackDelay
	}
	lease, err := acquireExecutionLease(f.req.Root, nonce)
	if err != nil {
		if f.ackAfterCleanup != nil && errors.Is(err, os.ErrNotExist) {
			close(f.ackAfterCleanup)
		}
		return
	}
	defer func() { _ = lease.Release() }()
	if err := lease.LockHandles(handle); err != nil {
		return
	}
	ticket, err := LoadExecutionTicket(f.req.Root, handle)
	if err != nil || ticket.LaunchNonce != nonce {
		return
	}
	liveHolder := HolderIdentity{PID: livePID, ProcessStart: "sibling-start", BootID: f.holder.BootID, PIDNamespace: f.holder.PIDNamespace}
	ticket.State = ExecutionAcknowledged
	ticket.Reason = "acknowledged"
	ticket.TmuxPane = &TmuxSeatProcess{
		Session: "$1", Window: "@1", Pane: pane, LayoutNonce: f.binding.LaunchNonce,
		Server: f.holder, PaneProcess: liveHolder, Exec: liveHolder,
	}
	if err := writeExecutionTicket(f.req.Root, lease, ticket, false); err != nil {
		return
	}
	if conv, err := LoadConversation(f.req.Root, handle); err == nil && conv.State == CapturePending && conv.LaunchNonce == nonce {
		markMintReady(&conv, ticket)
		_ = WriteConversation(f.req.Root, lease, conv)
	}
}

// Regression: an embedded Codex replacement persists spawn_attempted with its
// provider holder; it has no wrapper that can advance the ticket to acknowledged.
func TestReplaceSeatEmbeddedCodexConfirmsSpawn(t *testing.T) {
	for _, exitAfterExec := range []bool{false, true} {
		t.Run(fmt.Sprintf("exit_after_exec=%t", exitAfterExec), func(t *testing.T) {
			f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
			_, executable := testExecutable(t, CodexProvider)
			t.Setenv("PATH", filepath.Dir(executable)+string(os.PathListSeparator)+os.Getenv("PATH"))
			f.req.Adapters = map[string]HarnessAdapter{CodexProvider: seatReplaceCodexAdapter{NewCodexAdapter(CodexProvider)}}
			for i := range f.req.Config.Agents {
				f.req.Config.Agents[i].Adapter = CodexProvider
				f.req.Config.Agents[i].Command = []string{CodexProvider}
			}
			f.backend.healthTimeout = time.Millisecond
			oldExecutable := readProcessExecutable
			readProcessExecutable = func(pid int) (string, error) {
				if pid == 2147483645 {
					return executable, nil
				}
				return oldExecutable(pid)
			}
			t.Cleanup(func() { readProcessExecutable = oldExecutable })
			testProcessHolder, err := HolderOf(os.Getpid())
			if err != nil {
				t.Fatal(err)
			}
			f.onRespawn = func(pane, nonce string) string {
				v := f.panes[pane]
				v.generation, v.dead, v.deadTime, v.panePID = nonce, false, "", 2147483645
				ticket, err := LoadExecutionTicket(f.req.Root, v.handle)
				if err != nil || ticket.LaunchNonce != nonce {
					t.Fatalf("load replacement ticket: %v", err)
				}
				holder := HolderIdentity{PID: 2147483645, ProcessStart: "sibling-start", BootID: f.holder.BootID, PIDNamespace: f.holder.PIDNamespace}
				ticket.State, ticket.Reason, ticket.ProviderProcess = ExecutionSpawnAttempted, "spawn_attempted", &holder
				ticket.TmuxPane = &TmuxSeatProcess{Session: "$1", Window: "@1", Pane: pane, LayoutNonce: f.binding.LaunchNonce, Server: f.holder, PaneProcess: holder, Exec: holder}
				if err := writeExecutionTicket(f.req.Root, &Lease{root: f.req.Root, nonce: nonce, holder: testProcessHolder, secret: seatReplaceTestLeaseSecret(t), handleIDs: []string{v.handle}}, ticket, false); err != nil {
					t.Fatal(err)
				}
				if exitAfterExec {
					v.dead = true
					v.deadTime = strconv.FormatInt(time.Now().Unix(), 10)
				}
				return "dispatched"
			}
			res := ReplaceSeat(f.req)
			if exitAfterExec {
				if res.Reason != "seat_replace_exited_after_ack" || res.Binding != "updated" {
					t.Fatalf("exited embedded Codex replacement = %+v, want finalized dead seat", res)
				}
			} else if res.ExitCode != 0 || res.Outcome != "replaced" {
				t.Fatalf("embedded Codex replacement = %+v, want replaced", res)
			}
			ticket, err := LoadExecutionTicket(f.req.Root, f.req.Handle)
			if err != nil || ticket.State != ExecutionSpawnAttempted || ticket.TmuxPane == nil {
				t.Fatalf("embedded Codex ticket = %+v, err=%v", ticket, err)
			}
		})
	}
}

func TestEmbeddedCodexProofRequiresSeatHolderOutsidePathB(t *testing.T) {
	ticket := ExecutionTicket{Provider: CodexProvider, Mode: AdapterModeCapture, Backend: LauncherRex, LaunchNonce: "018f1f29-7b58-7cc3-98f1-9a74b7d01733", State: ExecutionSpawnAttempted, ProviderProcess: &HolderIdentity{PID: 2147483645}}
	if embeddedCodexExecutionProven(ticket) {
		t.Fatal("embedded Codex proof accepted a missing Rex seat holder")
	}
	ticket.Backend = LauncherTMux
	if !embeddedCodexExecutionProven(ticket) {
		t.Fatal("Path B rejected its holderless seat proof")
	}
}

func TestEmbeddedCodexReadinessRequiresProviderExec(t *testing.T) {
	amqPath, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	amqPath, identity, err := canonicalFile(amqPath)
	if err != nil {
		t.Fatal(err)
	}
	pid := 2147483645
	holder := HolderIdentity{PID: pid, ProcessStart: "sibling-start", PIDNamespace: pidNamespace()}
	oldInspect := inspectProcess
	inspectProcess = func(candidate int) processInfo {
		if candidate == pid {
			return processInfo{PID: pid, Running: true, StartToken: holder.ProcessStart}
		}
		return oldInspect(candidate)
	}
	t.Cleanup(func() { inspectProcess = oldInspect })
	oldExecutable := readProcessExecutable
	readProcessExecutable = func(int) (string, error) { return amqPath, nil }
	t.Cleanup(func() { readProcessExecutable = oldExecutable })
	ticket := ExecutionTicket{Provider: CodexProvider, Mode: AdapterModeCapture, LaunchNonce: "018f1f29-7b58-7cc3-98f1-9a74b7d01733", State: ExecutionSpawnAttempted, ProviderProcess: &holder, TmuxPane: &TmuxSeatProcess{Exec: holder}, AMQExecutable: amqPath, AMQExecutableIdentity: identity}
	if executionProviderReady(ticket) {
		t.Fatal("provider readiness accepted the AMQ image before exec")
	}
	_, providerPath := testExecutable(t, CodexProvider)
	readProcessExecutable = func(int) (string, error) { return providerPath, nil }
	if !executionProviderReady(ticket) {
		t.Fatal("provider readiness rejected the provider image after exec")
	}
}

func seatReplaceTestLeaseSecret(t *testing.T) uint64 {
	t.Helper()
	secret, err := newSecret()
	if err != nil {
		t.Fatal(err)
	}
	liveLeaseSecrets.Store(secret, struct{}{})
	t.Cleanup(func() { liveLeaseSecrets.Delete(secret) })
	return secret
}

type seatReplaceCodexAdapter struct{ *CodexAdapter }

func (seatReplaceCodexAdapter) Capabilities(context.Context) AdapterCapabilities {
	return AdapterCapabilities{Provider: CodexProvider, Mode: AdapterModeCapture, Available: true, Fresh: true, Resume: true, Capture: true, ProviderVersion: codexCaptureMinimumVersion}
}

func (f *seatReplaceFixture) runTmux(_ context.Context, args ...string) (string, error) {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "display-message":
			pane := argValue(args, "-t")
			v, ok := f.panes[pane]
			if !ok {
				return "", errors.New("can't find pane: " + pane)
			}
			format := args[len(args)-1]
			dead := "0"
			if v.dead {
				dead = "1"
			}
			fields := []string{
				v.session, v.window, v.pane, v.handle, v.layout, v.generation,
				strconv.Itoa(v.serverPID), strconv.Itoa(v.panePID), dead, v.deadTime,
			}
			if strings.Contains(format, "remain-on-exit") {
				return strings.Join(append(fields, "on", v.epoch, "1"), tmuxFieldSeparator) + "\n", nil
			}
			if strings.Contains(format, tmuxSeatGenerationOption) {
				return strings.Join(append(fields, v.epoch), tmuxFieldSeparator) + "\n", nil
			}
			return strings.Join([]string{v.pane, v.handle, v.layout, strconv.Itoa(v.serverPID)}, tmuxFieldSeparator) + "\n", nil
		case "list-panes":
			var lines []string
			for _, v := range f.panes {
				lines = append(lines, strings.Join([]string{strconv.Itoa(v.serverPID), v.epoch, v.pane}, tmuxFieldSeparator))
			}
			return strings.Join(lines, "\n") + "\n", nil
		case "if-shell":
			pane := argValue(args, "-t")
			branch := args[len(args)-2]
			if strings.Contains(branch, "kill-pane") {
				v, ok := f.panes[pane]
				if !ok || !v.dead {
					return "refused\n", nil
				}
				delete(f.panes, pane)
				f.closedPanes = append(f.closedPanes, pane)
				return "closed\n", nil
			}
			if strings.Contains(branch, "respawn-pane") {
				f.respawned = append(f.respawned, pane)
				// Extract nonce after tmuxSeatGenerationOption.
				fields := strings.Fields(branch)
				nonce := ""
				for j := 0; j+1 < len(fields); j++ {
					if fields[j] == tmuxSeatGenerationOption {
						nonce = fields[j+1]
						break
					}
				}
				if f.onRespawn != nil {
					return f.onRespawn(pane, nonce) + "\n", nil
				}
				return "dispatched\n", nil
			}
		}
	}
	return "", fmt.Errorf("unexpected tmux command: %v", args)
}

func argValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func TestReplaceSeatRetainedTmuxPaneAndRotatesRevision(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	leadBeforeConv, err := LoadConversation(f.req.Root, "lead")
	if err != nil {
		t.Fatal(err)
	}
	leadBeforeTicket, err := LoadExecutionTicket(f.req.Root, "lead")
	if err != nil {
		t.Fatal(err)
	}
	coderBeforeConv, err := LoadConversation(f.req.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}

	// Dry-run before trust confirmation refuses untrusted_config_digest and writes nothing.
	// Review finding on #3079: the remedy sends the person to an owner terminal
	// outside an agent session, where the trust question can be answered.
	dryUntrusted := f.req
	dryUntrusted.DryRun = true
	if res := ReplaceSeat(dryUntrusted); res.ExitCode != 6 || res.Reason != "untrusted_config_digest" ||
		res.Remedy == nil || !strings.Contains(*res.Remedy, "run amq launch seat replace from an owner terminal outside an agent session") {
		t.Fatalf("untrusted dry-run = %+v, want untrusted_config_digest with the owner terminal remedy", res)
	}

	// Pre-trust the fresh plan so dry-run succeeds cleanly without mutation.
	plan, _, digest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
	if err != nil {
		t.Fatal(err)
	}
	_ = plan
	if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: digest}); err != nil {
		t.Fatal(err)
	}
	dry := f.req
	dry.DryRun = true
	if res := ReplaceSeat(dry); res.ExitCode != 0 || res.Outcome != "would_replace" || res.Binding != "retained" || !slices.Equal(res.SiblingsUntouched, []string{"lead"}) {
		t.Fatalf("dry-run = %+v, want would_replace", res)
	}
	if len(f.respawned) != 0 {
		t.Fatalf("dry-run mutated tmux: %v", f.respawned)
	}

	// Apply replaces only coder, leaves lead untouched, and rotates Revision while keeping LaunchNonce.
	res := ReplaceSeat(f.req)
	if res.ExitCode != 0 || res.Outcome != "replaced" || res.Binding != "updated" ||
		res.LayoutGeneration != testLaunchNonce || res.PreviousGeneration != testLaunchNonce ||
		res.Generation == "" || res.Generation == testLaunchNonce || !validUUID(res.Generation) ||
		!slices.Equal(res.SiblingsUntouched, []string{"lead"}) {
		t.Fatalf("apply result = %+v", res)
	}
	if !slices.Equal(f.respawned, []string{"%11"}) {
		t.Fatalf("respawned panes = %v, want [%%11]", f.respawned)
	}
	afterBinding, err := LoadBinding(f.req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if afterBinding.LaunchNonce != testLaunchNonce || afterBinding.Revision != res.Generation || afterBinding.EffectiveGeneration() != res.Generation {
		t.Fatalf("binding after replace = %+v, want LaunchNonce=%s Revision=%s", afterBinding, testLaunchNonce, res.Generation)
	}
	leadAfterConv, _ := LoadConversation(f.req.Root, "lead")
	leadAfterTicket, _ := LoadExecutionTicket(f.req.Root, "lead")
	if !reflect.DeepEqual(leadAfterConv, leadBeforeConv) || !reflect.DeepEqual(leadAfterTicket, leadBeforeTicket) {
		t.Fatalf("surviving sibling lead was modified")
	}
	coderAfterConv, err := LoadConversation(f.req.Root, "coder")
	if err != nil || coderAfterConv.State != CaptureReady || coderAfterConv.Identity.ID == coderBeforeConv.Identity.ID {
		t.Fatalf("coder conversation = %+v (prior=%s), want fresh CaptureReady", coderAfterConv, coderBeforeConv.Identity.ID)
	}
	coderAfterTicket, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil || coderAfterTicket.RecoveryAttempt != nil || coderAfterTicket.State != ExecutionAcknowledged {
		t.Fatalf("coder ticket = %+v, want finalized ExecutionAcknowledged without RecoveryAttempt", coderAfterTicket)
	}

	// CloseLayout CAS rejects stale LaunchNonce and accepts rotated EffectiveGeneration().
	staleClose := CloseLayout(LayoutCloseRequest{Root: f.req.Root, Session: f.req.Session, Generation: testLaunchNonce, DryRun: true, Backends: f.req.Backends})
	if staleClose.ExitCode != 6 || staleClose.Reason != "generation_mismatch" {
		t.Fatalf("stale generation close = %+v, want generation_mismatch", staleClose)
	}

	// Slice 0 integration: confirming trust in session1 does not touch a sibling session's trust,
	// and a subsequent ordinary resume plan in session1 is trusted with ConfirmTrust == nil.
	siblingTrust, err := OpenSessionTrustStore(f.req.TrustStore.stateDir, f.req.ProjectRoot, "", filepath.Join(f.req.ProjectRoot, ".agent-mail", "sibling"))
	if err != nil {
		t.Fatal(err)
	}
	siblingDigest := testDigest('e')
	if err := siblingTrust.Replace(TrustRecord{SemanticDigest: siblingDigest}); err != nil {
		t.Fatal(err)
	}
	resumeReq := ReconcileRequest{
		ProjectRoot: f.req.ProjectRoot, Session: f.req.Session, AMQPath: f.req.AMQPath,
		Root: f.req.Root, Config: f.req.Config, Adapters: f.req.Adapters, Backends: f.req.Backends,
		TrustStore: f.req.TrustStore, TrustDeclaration: true, ResumeOnly: true,
		HostIdentity: f.req.HostIdentity,
	}
	resumePlan, err := buildReconcilePlan(resumeReq, testConversationID, &ReconcileResult{})
	if err != nil || len(resumePlan) != 2 {
		t.Fatalf("build resume plan = %d, %v", len(resumePlan), err)
	}
	p := Plan{RecoverExitedSeats: f.req.Config.RecoverExitedSeats, Version: PlanVersion, Agents: []AgentPlan{resumePlan[0].plan, resumePlan[1].plan}}
	amqPath, amqID, err := canonicalFile(f.req.AMQPath)
	if err != nil {
		t.Fatal(err)
	}
	resumeReq.AuthorizedAMQ = &PreparedExecutable{Path: amqPath, Identity: amqID}
	resumeTrust, err := resumeReq.planTrust(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := f.req.TrustStore.loadForDigests(resumeTrust.current, resumeTrust.exact); err != nil || !ok {
		t.Fatalf("subsequent resume plan not trusted after seat replace: ok=%t err=%v", ok, err)
	}
	if _, ok, err := siblingTrust.LoadForDigest(siblingDigest); err != nil || !ok {
		t.Fatalf("sibling session trust was altered: ok=%t err=%v", ok, err)
	}
}

type keepConversationTestClaude struct{ *ClaudeAdapter }

func (keepConversationTestClaude) Capabilities(context.Context) AdapterCapabilities {
	return AdapterCapabilities{Provider: ClaudeProvider, Mode: AdapterModeMint, Available: true, ProviderVersion: "test", Fresh: true, Resume: true}
}

// Match a legacy synthetic seat ticket to the current production carrier. Its
// saved conversation identity, holder, execution and evidence are unchanged.
func keepConversationTestMintTicket(t *testing.T, root *fsq.DeliveryRoot, handle string) HarnessAdapter {
	t.Helper()
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), ClaudeProvider)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ticket.TargetArgv = []string{path, "--session-id", ticket.ConversationID}
	ticket.DynamicArgv = []DynamicArg{{Index: 1 + 1, Kind: DynamicArgConversationID}}
	canonical, identity, err := canonicalFile(ticket.TargetArgv[0])
	if err != nil {
		t.Fatal(err)
	}
	ticket.ProviderExecutable = canonical
	ticket.ProviderExecutableIdentity = identity
	lease, err := AcquireLease(root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	return keepConversationTestClaude{ClaudeAdapter: NewClaudeAdapter(path)}
}

func adoptSeatFixture(t *testing.T, fixture *seatReplaceFixture, handle, nativeID string) ConversationRecord {
	t.Helper()
	record, err := LoadConversation(fixture.req.Root, handle)
	if err != nil {
		t.Fatal(err)
	}
	record.Identity.ID = nativeID
	record.ExecutionEvidence.ConversationID = nativeID
	ticket, err := LoadExecutionTicket(fixture.req.Root, handle)
	if err != nil {
		t.Fatal(err)
	}
	ticket.ConversationID = nativeID
	for _, dynamic := range ticket.DynamicArgv {
		if dynamic.Kind == DynamicArgConversationID {
			ticket.TargetArgv[dynamic.Index] = nativeID
		}
	}
	lease, err := AcquireLease(fixture.req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	if err := WriteConversation(fixture.req.Root, lease, record); err != nil {
		t.Fatal(err)
	}
	if err := writeExecutionTicket(fixture.req.Root, lease, ticket, false); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestReplaceSeatReportsSeatStatusWarning(t *testing.T) {
	request := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder").req
	raw, err := os.ReadFile(request.AMQPath)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(os.TempDir(), "amq-seat-status-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	request.AMQPath = filepath.Join(dir, "amq")
	if err := os.WriteFile(request.AMQPath, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range request.Config.Agents {
		if request.Config.Agents[i].Handle == request.Handle {
			request.Config.Agents[i].Env = map[string]string{"AMQ_SEAT_STATUS": "1"}
		}
	}
	result := ReplaceSeat(request)
	if result.ExitCode != 0 || !strings.Contains(result.Warning, "seat status disabled") {
		t.Fatalf("replace result = %+v", result)
	}
}

func TestReplaceSeatKeepConversationResumesSavedID(t *testing.T) {
	for _, adopted := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "adopted"}[adopted], func(t *testing.T) {
			fixture := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
			before, err := LoadConversation(fixture.req.Root, "coder")
			if err != nil {
				t.Fatal(err)
			}
			if adopted {
				fixture.req.Config.Agents[1].AdoptConversation = testConversationID
				before = adoptSeatFixture(t, fixture, "coder", testConversationID)
			}
			fixture.req.Config.Agents[1].Command = []string{ClaudeProvider, "--model", "new-model"}
			fixture.req.KeepConversation = true
			result := ReplaceSeat(fixture.req)
			if result.ExitCode != 0 || result.Outcome != "replaced" || result.Target.ConversationDisposition != string(DispositionResumed) {
				t.Fatalf("keep result = %+v remedy=%s", result, seatRemedy(result))
			}
			after, err := LoadConversation(fixture.req.Root, "coder")
			if err != nil || !reflect.DeepEqual(after, before) {
				t.Fatalf("saved conversation changed: before=%+v after=%+v err=%v", before, after, err)
			}
			ticket, err := LoadExecutionTicket(fixture.req.Root, "coder")
			if err != nil || ticket.ConversationID != before.Identity.ID || ticket.State != ExecutionAcknowledged || !slices.Contains(ticket.TargetArgv, "new-model") {
				t.Fatalf("new execution ticket = %+v, err=%v", ticket, err)
			}
		})
	}
}

// Review finding: copying the stop plan's empty seam dropped stop_seam for an
// exited seat, while the released result reported none.
func TestReplaceSeatExitedStopKeepsNoneSeam(t *testing.T) {
	fixture := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	fixture.req.Config.Agents[1].Command = []string{ClaudeProvider, "--model", "new-model"}
	fixture.req.KeepConversation, fixture.req.Stop = true, true
	fixture.req.PlanStopSeats = func(request StopSeatsRequest) (StopSeatPlan, string, string, error) {
		request.Targets[0].StopState = "already_exited"
		return removeStopSeatPlan{apply: func([]LayoutCloseTarget, func() error) (string, string, error) { return "", "", nil }}, "", "", nil
	}
	result := ReplaceSeat(fixture.req)
	if result.ExitCode != 0 || result.Target.StopSeam != "none" {
		t.Fatalf("exited stop seam = %+v", result)
	}
}

// Review finding: ordinary exited replacement must keep seat_state_changed;
// only a proven native stop may rewrite that outcome.
func TestReplaceSeatOrdinaryStateChangeKeepsReason(t *testing.T) {
	fixture := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	fixture.onRespawn = func(string, string) string { return "refused" }
	result := ReplaceSeat(fixture.req)
	if result.ExitCode != 6 || result.Reason != "seat_state_changed" {
		t.Fatalf("ordinary pane state change = %+v", result)
	}
}

// Review finding: PR #2818 review: model replacement omitted StopLive, so
// the merged planner could not stop the live Pi seat.
func TestReplaceSeatModelStopPlansNativePiShutdown(t *testing.T) {
	testReplaceSeatModelStopNativePi(t, "")
}

// Review finding: tmux can report the old pane alive once after native stop
// succeeds, so one read returned stop_indeterminate.
func TestReplaceSeatModelStopWaitsForPaneExit(t *testing.T) {
	testReplaceSeatModelStopNativePi(t, "delayed")
}

// Review finding: no row proved that a pane which stays alive reaches the
// stop deadline with real sleeps.
func TestReplaceSeatModelStopTimesOutWhenPaneStaysLive(t *testing.T) {
	testReplaceSeatModelStopNativePi(t, "never_exit")
}

// Review finding: no row proved that changed pane identity refuses before the
// first post-stop sleep.
func TestReplaceSeatModelStopRefusesChangedPaneWithoutSleep(t *testing.T) {
	f := testReplaceSeatModelStopNativePi(t, "wrong_layout")
	facts, err := f.req.TrustStore.readFacts()
	if err != nil || facts == nil || len(facts.Models) != 2 {
		t.Fatalf("fallback trust write facts = %#v, %v", facts, err)
	}
}

// Review finding: no row proved that a transient pane read error is retried.
func TestReplaceSeatModelStopRetriesPaneReadError(t *testing.T) {
	testReplaceSeatModelStopNativePi(t, "read_error")
}

// Review finding: a wake-retirement failure after native shutdown left the old
// seat stopped while the result looked like an ordinary pre-stop refusal.
func TestReplaceSeatModelStopPreservesWakeFailureReason(t *testing.T) {
	testReplaceSeatModelStopNativePi(t, "wake")
}

// Review finding: a confirmation failure after dispatch must retain its
// specific unconfirmed outcome instead of claiming the new model did not start.
func TestReplaceSeatModelStopPreservesPostDispatchUnconfirmed(t *testing.T) {
	testReplaceSeatModelStopNativePi(t, "confirm")
}

func testReplaceSeatModelStopNativePi(t *testing.T, mode string) *seatReplaceFixture {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "lead")
	f.req.Handle = "coder"
	providerBin := filepath.Join(filepath.Dir(f.req.AMQPath), "pi")
	if err := os.WriteFile(providerBin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(providerBin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	f.req.Adapters[PiProvider] = seatReplacePiAdapter{NewPiAdapter(PiProvider)}
	for i := range f.req.Config.Agents {
		if f.req.Config.Agents[i].Handle == "coder" {
			f.req.Config.Agents[i].Adapter = PiProvider
			f.req.Config.Agents[i].Command = []string{PiProvider, "--model", "old"}
		}
	}
	lease, err := AcquireLease(f.req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("coder"); err != nil {
		t.Fatal(err)
	}
	ticket, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}
	ticket.Provider, ticket.ProviderVersion = PiProvider, "1.2.0"
	ticket.ProviderExecutable, ticket.ProviderExecutableIdentity, err = canonicalFile(providerBin)
	if err != nil {
		t.Fatal(err)
	}
	ticket.TargetArgv = []string{ticket.ProviderExecutable, "--model", "old", "--session-id", ticket.ConversationID}
	ticket.DynamicArgv = []DynamicArg{{Index: 4, Kind: DynamicArgConversationID}}
	if err := WriteExecutionTicket(f.req.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	record, err := LoadConversation(f.req.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}
	record.Identity.Provider = PiProvider
	if err := WriteConversation(f.req.Root, lease, record); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	declarationPath := filepath.Join(t.TempDir(), "launch.json")
	declaration := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["pi","--model","old"],"resume_policy":"resume"}]}`)
	if err := os.WriteFile(declarationPath, declaration, 0o600); err != nil {
		t.Fatal(err)
	}
	originalCfg := f.req.Config
	originalCfg.Agents = slices.Clone(originalCfg.Agents)
	for i := range originalCfg.Agents {
		originalCfg.Agents[i].Command = slices.Clone(originalCfg.Agents[i].Command)
	}
	edit, updated, err := PlanModelDeclaration(declarationPath, "coder", "provider/new-model", f.req.Config, true)
	if err != nil {
		t.Fatal(err)
	}
	f.req.Model, f.req.ModelEdit, f.req.Config, f.req.DeclarationPath = "provider/new-model", &edit, updated, declarationPath
	f.req.ReloadConfig = func() (ProjectConfig, error) { return originalCfg, nil }
	f.req.KeepConversation, f.req.Stop = true, true
	planned, stopped, sleeps := false, false, 0
	previousInspect := inspectProcess
	t.Cleanup(func() { inspectProcess = previousInspect })
	defaultRespawn := f.onRespawn
	f.onRespawn = func(pane, nonce string) string {
		inspectProcess = previousInspect
		if mode == "confirm" {
			v := f.panes[pane]
			v.generation, v.dead, v.deadTime, v.panePID = nonce, false, "", 2147483645
			f.panes[pane] = v
			f.req.Backends[LauncherTMux].(*TmuxBackend).healthTimeout = 20 * time.Millisecond
			f.req.Backends[LauncherTMux].(*TmuxBackend).healthPoll = time.Millisecond
			return "dispatched"
		}
		return defaultRespawn(pane, nonce)
	}
	f.req.PlanStopSeats = func(request StopSeatsRequest) (StopSeatPlan, string, string, error) {
		planned = true
		if !request.StopLive || !request.ModelOnlyReplacement {
			t.Fatalf("native stop request = %+v", request)
		}
		request.Targets[0].StopState = "still_running"
		request.Targets[0].StopSeam = "pi_bridge_shutdown"
		return removeStopSeatPlan{apply: func(targets []LayoutCloseTarget, _ func() error) (string, string, error) {
			stopped = true
			targets[0].StopState, targets[0].WakeState = "stopped", "retired"
			markPaneDead := func() {
				pane := f.panes["%11"]
				pane.dead, pane.deadTime, pane.panePID = true, "12345", 0
				inspectProcess = func(pid int) processInfo {
					if pid == 2147483645 {
						return processInfo{PID: pid, Running: false}
					}
					return previousInspect(pid)
				}
			}
			if mode == "never_exit" || mode == "wrong_layout" {
				previousSleep := f.backend.sleep
				f.backend.sleep = func(ctx context.Context, delay time.Duration) error {
					sleeps++
					if previousSleep != nil {
						return previousSleep(ctx, delay)
					}
					return sleepContext(ctx, delay)
				}
			}
			switch mode {
			case "delayed", "read_error":
				previousRun := f.backend.run
				reads := 0
				f.backend.run = func(ctx context.Context, args ...string) (string, error) {
					if len(args) > 0 && slices.Contains(args, "display-message") && argValue(args, "-t") == "%11" && strings.Contains(args[len(args)-1], "remain-on-exit") {
						reads++
						if reads == 1 && mode == "read_error" {
							return "", errors.New("transient pane read")
						}
						if reads == 2 {
							markPaneDead()
						}
					}
					return previousRun(ctx, args...)
				}
			case "wrong_layout":
				f.panes["%11"].layout = "other-layout"
			case "never_exit":
			default:
				markPaneDead()
			}
			if mode == "wake" {
				targets[0].WakeState = "unknown"
				return "coder", "wake_unverified", errors.New("wake retirement failed after native shutdown")
			}
			return "", "", nil
		}}, "", "", nil
	}
	if mode == "never_exit" || mode == "wrong_layout" {
		f.req.Wait = 90 * time.Millisecond
	}
	result := ReplaceSeat(f.req)
	if mode == "never_exit" || mode == "wrong_layout" {
		if !planned || !stopped || result.ExitCode != 6 || result.Reason != "stop_indeterminate" ||
			result.Target.StopState != "stopped" || result.Target.StopSeam != "pi_bridge_shutdown" {
			t.Fatalf("post-stop refusal = %+v, planned=%t, stopped=%t", result, planned, stopped)
		}
		if mode == "never_exit" && sleeps == 0 {
			t.Fatalf("live pane deadline: sleeps=%d result=%+v", sleeps, result)
		}
		if mode == "wrong_layout" && sleeps != 0 {
			t.Fatalf("changed pane slept %d times before refusal: result=%+v", sleeps, result)
		}
		return f
	}
	if mode == "confirm" {
		if !planned || !stopped || result.ExitCode != 6 || result.Reason != "seat_replace_unconfirmed" ||
			result.Target.StopState != "stopped" || result.Target.StopSeam != "pi_bridge_shutdown" {
			t.Fatalf("post-dispatch confirmation failure = %+v, planned=%t, stopped=%t", result, planned, stopped)
		}
		return f
	}
	if mode == "wake" {
		if !planned || !stopped || result.ExitCode != 6 || result.Reason != "wake_unverified" ||
			result.Target.StopState != "stopped" || result.Target.StopSeam != "pi_bridge_shutdown" {
			t.Fatalf("stopped wake failure = %+v, planned=%t, stopped=%t", result, planned, stopped)
		}
		return f
	}
	if !planned || !stopped || result.ExitCode != 0 || result.Outcome != "replaced" || result.Target.StopState != "stopped" || result.Target.StopSeam != "pi_bridge_shutdown" ||
		result.Model != "provider/new-model" || !result.DeclarationReplaced || result.Target.ConversationDisposition != string(DispositionResumed) {
		why := result.Reason
		if result.Remedy != nil {
			why = *result.Remedy
		}
		t.Fatalf("native Pi model stop = %+v, planned=%t, stopped=%t, detail=%s", result, planned, stopped, why)
	}
	return f
}

// Review finding: PR #2818 review: after a Pi replacement exited, rerunning
// with the model already declared must resume instead of requiring a new edit.
func TestReplaceSeatPiExitedResumeAllowsDeclaredModel(t *testing.T) {
	f := testReplaceSeatModelStopNativePi(t, "")
	pane := f.panes["%11"]
	pane.dead, pane.deadTime, pane.panePID = true, "23456", 0
	previousInspect := inspectProcess
	inspectProcess = func(pid int) processInfo {
		if pid == 2147483645 {
			return processInfo{PID: pid, Running: false}
		}
		return previousInspect(pid)
	}
	declaredCfg := f.req.Config
	edit, updated, err := PlanModelDeclaration(f.req.DeclarationPath, "coder", "provider/new-model", declaredCfg, true)
	if err != nil {
		t.Fatal(err)
	}
	retry := f.req
	retry.Model, retry.ModelEdit, retry.Config = "provider/new-model", &edit, updated
	retry.ReloadConfig = func() (ProjectConfig, error) { return declaredCfg, nil }
	result := ReplaceSeat(retry)
	if result.ExitCode != 0 || result.Outcome != "replaced" || result.Target.ConversationDisposition != string(DispositionResumed) {
		t.Fatalf("same-model exited resume = %+v remedy=%s", result, seatRemedy(result))
	}
}

// Review finding: removing the model-change guard for every caller let a live
// same-model request plan a stop without already-running or exited-seat proof.
func TestReplaceSeatLiveDeclaredModelRequiresModelChangeBeforeStop(t *testing.T) {
	f := testReplaceSeatModelStopNativePi(t, "")
	previousInspect := inspectProcess
	inspectProcess = func(pid int) processInfo {
		if pid == 2147483645 {
			return processInfo{PID: pid, Running: false}
		}
		return previousInspect(pid)
	}
	t.Cleanup(func() { inspectProcess = previousInspect })
	declaredCfg := f.req.Config
	edit, updated, err := PlanModelDeclaration(f.req.DeclarationPath, "coder", "provider/new-model", declaredCfg, true)
	if err != nil {
		t.Fatal(err)
	}
	retry := f.req
	retry.Model, retry.ModelEdit, retry.Config = "provider/new-model", &edit, updated
	retry.ReloadConfig = func() (ProjectConfig, error) { return declaredCfg, nil }
	stopCalls := 0
	retry.PlanStopSeats = func(StopSeatsRequest) (StopSeatPlan, string, string, error) {
		stopCalls++
		return nil, "", "", errors.New("same-model live request planned a stop")
	}
	result := ReplaceSeat(retry)
	if result.ExitCode != 6 || result.Reason != "keep_conversation_requires_model_only" ||
		!strings.Contains(seatRemedy(result), "requires a model or reasoning-effort change") {
		t.Fatalf("same-model live refusal = %+v remedy=%s", result, seatRemedy(result))
	}
	if stopCalls != 0 {
		t.Fatalf("same-model live request planned %d stops", stopCalls)
	}
}

// Review finding: PR #2818 review: an already-running model with a stale
// declaration must save the requested declaration and trust before completion.
func TestReplaceSeatAlreadyAppliedUpdatesDeclarationAndTrust(t *testing.T) {
	f, declarationPath := newAlreadyAppliedModelReplaceFixture(t)
	stopCalls := 0
	f.req.PlanStopSeats = func(StopSeatsRequest) (StopSeatPlan, string, string, error) {
		stopCalls++
		return nil, "", "", errors.New("already-applied request planned a stop")
	}
	result := ReplaceSeat(f.req)
	if result.Reason != "model_already_applied" || result.SeatGeneration != testLaunchNonce || !result.DeclarationReplaced {
		t.Fatalf("already-applied result = %+v remedy=%s", result, seatRemedy(result))
	}
	if stopCalls != 0 {
		t.Fatalf("already-applied request planned %d stops", stopCalls)
	}
	written, err := os.ReadFile(declarationPath)
	if err != nil || !strings.Contains(string(written), `"opus"`) || strings.Contains(string(written), `"sonnet"`) {
		t.Fatalf("declaration after already-applied = %s, err=%v", written, err)
	}
	if _, trusted, err := f.req.TrustStore.LoadForDigest(result.TrustDigest); err != nil || !trusted {
		t.Fatalf("new declaration trust = %t, err=%v", trusted, err)
	}
}

// Review finding: fixture audit: the trust-write failure fixture used
// inconsistent store roots that production constructors cannot create.
func TestReplaceSeatAlreadyAppliedTrustFailureKeepsDeclarationResult(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores trust directory mode 0500")
	}
	f, declarationPath := newAlreadyAppliedModelReplaceFixture(t)
	stopCalls := 0
	f.req.PlanStopSeats = func(StopSeatsRequest) (StopSeatPlan, string, string, error) {
		stopCalls++
		return nil, "", "", errors.New("already-applied request planned a stop")
	}
	trustStateDir := f.req.TrustStore.stateDir
	t.Cleanup(func() { _ = os.Chmod(trustStateDir, 0o700) })
	f.req.Preflight = func() error {
		// The initial trust read is complete. Later reads remain possible, but
		// the final write fails at the filesystem.
		return os.Chmod(trustStateDir, 0o500)
	}
	result := ReplaceSeat(f.req)
	if result.ExitCode != 6 || result.Reason != "trust_state_unwritable" || result.SeatGeneration != testLaunchNonce || !result.DeclarationReplaced {
		t.Fatalf("already-applied trust failure = %+v remedy=%s", result, seatRemedy(result))
	}
	if stopCalls != 0 {
		t.Fatalf("already-applied trust failure planned %d stops", stopCalls)
	}
	written, err := os.ReadFile(declarationPath)
	if err != nil || !strings.Contains(string(written), `"opus"`) || strings.Contains(string(written), `"sonnet"`) {
		t.Fatalf("declaration after trust failure = %s, err=%v", written, err)
	}
	remedy := seatRemedy(result)
	if !strings.Contains(remedy, "before the next launch") || strings.Contains(remedy, "dispatch") ||
		!strings.Contains(remedy, "permission denied") {
		t.Fatalf("trust failure remedy = %q", remedy)
	}
}

func newAlreadyAppliedModelReplaceFixture(t *testing.T) (*seatReplaceFixture, string) {
	t.Helper()
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "lead")
	f.req.Handle = "coder"
	f.req.Config.Agents[1].Command = []string{ClaudeProvider, "--model", "sonnet"}
	lease, err := AcquireLease(f.req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("coder"); err != nil {
		t.Fatal(err)
	}
	ticket, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}
	ticket.TargetArgv = []string{ticket.ProviderExecutable, "--model", "opus", "--session-id", ticket.ConversationID}
	ticket.DynamicArgv = []DynamicArg{{Index: 4, Kind: DynamicArgConversationID}}
	if err := WriteExecutionTicket(f.req.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	declarationPath := filepath.Join(t.TempDir(), "launch.json")
	declaration := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","sonnet"],"resume_policy":"resume"}]}`)
	if err := os.WriteFile(declarationPath, declaration, 0o600); err != nil {
		t.Fatal(err)
	}
	originalCfg := f.req.Config
	originalCfg.Agents = slices.Clone(originalCfg.Agents)
	for i := range originalCfg.Agents {
		originalCfg.Agents[i].Command = slices.Clone(originalCfg.Agents[i].Command)
	}
	edit, updated, err := PlanModelDeclaration(declarationPath, "coder", "opus", f.req.Config, true)
	if err != nil {
		t.Fatal(err)
	}
	f.req.Model, f.req.ModelEdit, f.req.Config, f.req.DeclarationPath = "opus", &edit, updated, declarationPath
	f.req.ReloadConfig = func() (ProjectConfig, error) { return originalCfg, nil }
	f.req.KeepConversation = true
	return f, declarationPath
}

// Review finding: PR #2818 review: deriving the previous trust digest must not
// mutate the shared Agents declaration used by the pending replacement.
func TestEnsureSeatReplaceTrustLeavesSharedAgentsUnchanged(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	f.req.Config.Agents[1].Command = []string{ClaudeProvider, "--model", "old"}
	declarationPath := filepath.Join(t.TempDir(), "launch.json")
	if err := os.WriteFile(declarationPath, []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","old"],"resume_policy":"resume"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	edit, updated, err := PlanModelDeclaration(declarationPath, "coder", "new", f.req.Config, true)
	if err != nil {
		t.Fatal(err)
	}
	f.req.Model, f.req.ModelEdit, f.req.Config = "new", &edit, updated
	plan, _, digest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ensureSeatReplaceTrust(f.req, plan, digest, f.req.AMQPath, testConversationID, new(SeatReplaceResult)); err != nil {
		t.Fatal(err)
	}
	if got := declaredModelValue(f.req.Config.Agents[1].Command); got != "new" {
		t.Fatalf("trust derivation mutated shared command model to %q", got)
	}
}

// Review finding: the ticket of a replacement in its own pane also stores
// --keep-conversation, and launch and close named the command without it.
func TestInterruptedPaneReplacementNamesItsExactRerun(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	f.req.Adapters[ClaudeProvider] = keepConversationTestMintTicket(t, f.req.Root, "coder")
	f.req.KeepConversation = true
	_, _, digest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: digest}); err != nil {
		t.Fatal(err)
	}
	launch := ReconcileRequest{
		ProjectRoot: f.req.ProjectRoot, Session: f.req.Session, AMQPath: f.req.AMQPath, Root: f.req.Root, Config: f.req.Config,
		Launcher: LauncherTMux, Adapters: f.req.Adapters, Backends: f.req.Backends, TrustStore: f.req.TrustStore, TrustDeclaration: true, HostIdentity: f.req.HostIdentity,
		ConfirmTrust: func(Plan, string) (bool, error) { return true, nil },
	}
	preview := launch
	preview.DryRun = true
	checkInterruptedKeepRemedies(t, f.req, launch, preview, "seat_conversation_staged")
}

func TestReplaceSeatRefusesLiveSeatAndSerializesCompetingWriters(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")

	// Live sibling seat is refused with zero mutations.
	liveReq := f.req
	liveReq.Handle = "lead"
	if res := ReplaceSeat(liveReq); res.ExitCode != 6 || res.Reason != "seat_live_or_unverified" {
		t.Fatalf("live seat replace = %+v, want seat_live_or_unverified", res)
	}
	liveStopReq := liveReq
	liveStopReq.Stop = true
	if res := ReplaceSeat(liveStopReq); res.ExitCode != 6 || res.Reason != "stop_preconditions_unproven" {
		t.Fatalf("live seat --stop = %+v, want stop_preconditions_unproven", res)
	}

	// Inject crash right after staging ticket+conversation so FreshReplace attempt stays unresolved.
	_, _, digest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: digest}); err != nil {
		t.Fatal(err)
	}
	crashReq := f.req
	crashReq.CrashHook = func(stage string) error {
		if stage == "seat_conversation_staged" {
			return errors.New("crash before respawn")
		}
		return nil
	}
	if res := ReplaceSeat(crashReq); res.ExitCode != 6 {
		t.Fatalf("injected crash = %+v, want exit 6", res)
	}

	// Competing Reconcile (even with RecoverExitedSeats == false!), CloseLayout, InspectReboot,
	// and competing ReplaceSeat on lead MUST all refuse seat_replace_unresolved.
	reconcileCfg := f.req.Config
	reconcileCfg.RecoverExitedSeats = false
	recRes, recErr := Reconcile(ReconcileRequest{
		ProjectRoot: f.req.ProjectRoot, Session: f.req.Session, AMQPath: f.req.AMQPath,
		Root: f.req.Root, Config: reconcileCfg, Adapters: f.req.Adapters, Backends: f.req.Backends,
		TrustStore: f.req.TrustStore, HostIdentity: f.req.HostIdentity,
		ConfirmTrust: func(Plan, string) (bool, error) { return true, nil },
	})
	if recErr != nil || recRes.AggregateCode != 6 || recRes.Reason != "seat_replace_unresolved" {
		t.Fatalf("competing Reconcile (RecoverExitedSeats=false) = %+v, err=%v, want seat_replace_unresolved", recRes, recErr)
	}
	closeRes := CloseLayout(LayoutCloseRequest{
		Root: f.req.Root, Session: f.req.Session, DryRun: true, Backends: f.req.Backends,
		CheckRuntime: func(*fsq.DeliveryRoot, []LayoutCloseTarget) (string, string, error) { return "", "", nil },
	})
	if closeRes.ExitCode != 6 || closeRes.Reason != "seat_replace_unresolved" {
		t.Fatalf("competing CloseLayout = %+v, want seat_replace_unresolved", closeRes)
	}
	rebootState := InspectReboot(f.req.Root, f.req.HostIdentity, f.req.Backends)
	if rebootState.Status != "action_required" || rebootState.Reason != "seat_replace_unresolved" {
		t.Fatalf("competing InspectReboot = %+v, want seat_replace_unresolved", rebootState)
	}
	otherSeat := f.req
	otherSeat.Handle = "lead"
	if res := ReplaceSeat(otherSeat); res.ExitCode != 6 || res.Reason != "seat_replace_unresolved" {
		t.Fatalf("competing ReplaceSeat(lead) = %+v, want seat_replace_unresolved", res)
	}

	// Zero-effect rollback on rerun restores PriorConversation and PriorTicket cleanly.
	dryRoll := f.req
	dryRoll.DryRun = true
	if res := ReplaceSeat(dryRoll); res.ExitCode != 0 || res.Outcome != "would_rollback_clean" {
		t.Fatalf("zero-effect dry-run = %+v, want would_rollback_clean", res)
	}
	if res := ReplaceSeat(f.req); res.ExitCode != 6 || res.Reason != "seat_op_aborted_clean" {
		t.Fatalf("zero-effect rollback apply = %+v, want seat_op_aborted_clean", res)
	}
	restoredTicket, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil || restoredTicket.LaunchNonce != testLaunchNonce || restoredTicket.RecoveryAttempt != nil {
		t.Fatalf("restored ticket = %+v, err=%v", restoredTicket, err)
	}
	restoredConv, err := LoadConversation(f.req.Root, "coder")
	if err != nil || restoredConv.State != CaptureReady || restoredConv.LaunchNonce != testLaunchNonce {
		t.Fatalf("restored conversation = %+v, err=%v", restoredConv, err)
	}
}

func TestReplaceSeatDeadAtNewGenAndCrashSafeAbandonFailed(t *testing.T) {
	for _, soleSeat := range []bool{false, true} {
		name := "with-sibling"
		handles := []string{"lead", "coder"}
		if soleSeat {
			name = "sole-seat"
			handles = []string{"coder"}
		}
		t.Run(name, func(t *testing.T) {
			f := newSeatReplaceFixture(t, handles, "coder")
			dir, err := closeStateDir(f.req.Root)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := writeLastClose(dir, testLaunchNonce); err != nil {
				t.Fatal(err)
			}
			_ = dir.Close()
			priorConv, err := LoadConversation(f.req.Root, "coder")
			if err != nil {
				t.Fatal(err)
			}
			_, _, digest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: digest}); err != nil {
				t.Fatal(err)
			}
			// Simulate respawn consuming generation and dying immediately before wrapper acknowledges.
			f.onRespawn = func(pane, nonce string) string {
				v := f.panes[pane]
				v.generation = nonce
				v.dead = true
				v.deadTime = "99999"
				return "dispatched"
			}
			if res := ReplaceSeat(f.req); res.ExitCode != 6 || res.Reason != "seat_replace_exited_unconfirmed" {
				t.Fatalf("dead-at-new-gen initial = %+v, want seat_replace_exited_unconfirmed", res)
			}

			// Plain rerun preserves attempt and snapshots untouched.
			if res := ReplaceSeat(f.req); res.ExitCode != 6 || res.Reason != "seat_replace_exited_unconfirmed" {
				t.Fatalf("dead-at-new-gen plain rerun = %+v, want seat_replace_exited_unconfirmed", res)
			}

			// --abandon-failed dry-run passes with would_abandon_failed.
			abandonDry := f.req
			abandonDry.AbandonFailed = true
			abandonDry.DryRun = true
			if res := ReplaceSeat(abandonDry); res.ExitCode != 0 || res.Outcome != "would_abandon_failed" {
				t.Fatalf("abandon-failed dry-run = %+v, want would_abandon_failed", res)
			}

			// Crash at Step 1 (seat_settling_journal_written) BEFORE pane closure.
			journalCrash := f.req
			journalCrash.AbandonFailed = true
			journalCrash.CrashHook = func(stage string) error {
				if stage == "seat_settling_journal_written" {
					return errors.New("crash before pane close")
				}
				return nil
			}
			if res := ReplaceSeat(journalCrash); res.ExitCode != 6 {
				t.Fatalf("abandon-failed journal-written crash = %+v, want exit 6", res)
			}

			// Regression (codex-lead review of d74b4554): while the failed target pane is still
			// present after seat_settling_journal_written, settlement replay must require fresh
			// vacancy evidence (CheckTargetVacant) or replan --stop before closing the pane.
			activeWakeDry := f.req
			activeWakeDry.DryRun = true
			activeWakeDry.CheckTargetVacant = func(*fsq.DeliveryRoot, string) (string, error) {
				return "wake_active_or_unverified", errors.New("leftover target wake active")
			}
			if res := ReplaceSeat(activeWakeDry); res.ExitCode != 6 || res.Reason != "wake_active_or_unverified" {
				t.Fatalf("journal-written dry-run with active wake = %+v, want wake_active_or_unverified", res)
			}
			activeWakeApply := f.req
			activeWakeApply.CheckTargetVacant = activeWakeDry.CheckTargetVacant
			if res := ReplaceSeat(activeWakeApply); res.ExitCode != 6 || res.Reason != "wake_active_or_unverified" {
				t.Fatalf("journal-written apply with active wake = %+v, want wake_active_or_unverified", res)
			}
			if len(f.closedPanes) != 0 {
				t.Fatalf("active wake replay closed panes: %v", f.closedPanes)
			}
			stopPlanned := false
			stopReplayDry := f.req
			stopReplayDry.DryRun = true
			stopReplayDry.Stop = true
			stopReplayDry.PlanStopSeats = func(sreq StopSeatsRequest) (StopSeatPlan, string, string, error) {
				stopPlanned = true
				sreq.Targets[0].WakeState = "retired"
				return nil, "", "", nil
			}
			if res := ReplaceSeat(stopReplayDry); res.ExitCode != 0 || res.Outcome != "would_abandon_failed" || !stopPlanned {
				t.Fatalf("journal-written --stop dry-run = %+v, stopPlanned=%t, want would_abandon_failed", res, stopPlanned)
			}

			// Resume from Step 1 and crash right after publishing settled binding (or sole-seat unlink) BEFORE ClearJournal!
			abandonCrash := f.req
			abandonCrash.CrashHook = func(stage string) error {
				if stage == "seat_settling_binding_published" {
					return errors.New("crash before ClearJournal")
				}
				return nil
			}
			if res := ReplaceSeat(abandonCrash); res.ExitCode != 6 {
				t.Fatalf("abandon-failed post-publish crash = %+v, want exit 6", res)
			}

			// Regression (codex-lead review of 1ea75e8f): resumeSettlingAbsentSeatOp must enforce
			// --if-generation CAS against the live post-publication (or absent) binding and
			// check caller independence before replaying settlement.
			staleGenDry := f.req
			staleGenDry.DryRun = true
			staleGenDry.Generation = testLaunchNonce
			if res := ReplaceSeat(staleGenDry); res.ExitCode != 6 || res.Reason != "generation_mismatch" {
				t.Fatalf("post-publish stale --if-generation = %+v, want generation_mismatch", res)
			}
			callerBlockedDry := f.req
			callerBlockedDry.DryRun = true
			callerBlockedDry.CheckCaller = func(*fsq.DeliveryRoot, []string) (string, error) {
				return "caller_in_target_session", errors.New("caller is inside target session")
			}
			if res := ReplaceSeat(callerBlockedDry); res.ExitCode != 6 || res.Reason != "caller_in_target_session" {
				t.Fatalf("post-publish caller-in-session = %+v, want caller_in_target_session", res)
			}

			// Plain rerun (without --abandon-failed!) reads Settlement.Disposition == "abandon_failed"
			// and finishes unambiguously with exit 0 abandoned_failed!
			plainDry := f.req
			plainDry.DryRun = true
			if res := ReplaceSeat(plainDry); res.ExitCode != 0 || res.Outcome != "would_abandon_failed" {
				t.Fatalf("post-publish plain dry-run = %+v, want would_abandon_failed", res)
			}
			if res := ReplaceSeat(f.req); res.ExitCode != 0 || res.Outcome != "abandoned_failed" {
				t.Fatalf("post-publish plain rerun = %+v, want abandoned_failed", res)
			}
			if _, present, err := loadOptionalJournal(f.req.Root); err != nil || present {
				t.Fatalf("journal still present after settling_absent completion: present=%t err=%v", present, err)
			}
			restoredConv, err := LoadConversation(f.req.Root, "coder")
			if err != nil || !reflect.DeepEqual(restoredConv, priorConv) {
				t.Fatalf("restored conversation = %+v, want %+v", restoredConv, priorConv)
			}
			if _, err := LoadExecutionTicket(f.req.Root, "coder"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unprogressed failed ticket still exists: %v", err)
			}
			if soleSeat {
				if _, err := LoadBinding(f.req.Root); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("sole-seat binding should be unlinked, got err=%v", err)
				}
				dir, err := closeStateDir(f.req.Root)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := readLastClose(dir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("sole-seat unlink without consultants kept close evidence: %v", err)
				}
				preview := CloseLayout(LayoutCloseRequest{Root: f.req.Root, Session: f.req.Session, DryRun: true, Backends: f.req.Backends})
				if preview.Outcome != "already_closed" || preview.ClosedAt != "" {
					t.Fatalf("sole-seat removal retained an older close time: %+v", preview)
				}
			} else {
				settledBinding, err := LoadBinding(f.req.Root)
				if err != nil || settledBinding.LaunchNonce != testLaunchNonce || !validUUID(settledBinding.Revision) || !slices.Equal(boundHandlesSorted(settledBinding), []string{"lead"}) {
					t.Fatalf("settled sibling binding = %+v, err=%v", settledBinding, err)
				}
				if _, ok := f.panes["%10"]; !ok {
					t.Fatalf("sibling lead pane was closed!")
				}
			}
		})
	}
}

func TestAbandonFailedRefusesProgressedEvidence(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	_, _, digest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: digest}); err != nil {
		t.Fatal(err)
	}
	f.onRespawn = func(pane, nonce string) string {
		v := f.panes[pane]
		v.generation = nonce
		v.dead = true
		v.deadTime = "99999"
		return "dispatched"
	}
	_ = ReplaceSeat(f.req)

	// Advance ticket to ExecutionSpawnAttempted (progressed beyond pending).
	ticket, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireLease(f.req.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("coder"); err != nil {
		t.Fatal(err)
	}
	ticket.State = ExecutionSpawnAttempted
	ticket.Reason = "spawn_attempted"
	if err := writeExecutionTicket(f.req.Root, lease, ticket, false); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}

	abandon := f.req
	abandon.AbandonFailed = true
	if res := ReplaceSeat(abandon); res.ExitCode != 6 || res.Reason != "seat_replace_progressed_evidence" {
		t.Fatalf("progressed --abandon-failed = %+v, want seat_replace_progressed_evidence", res)
	}
	if len(f.closedPanes) != 0 {
		t.Fatalf("progressed --abandon-failed closed panes: %v", f.closedPanes)
	}
	preserved, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil || preserved.State != ExecutionSpawnAttempted {
		t.Fatalf("progressed ticket was modified: %+v, err=%v", preserved, err)
	}
}

// Regression (codex-lead review of 1ea75e8f): after seat_binding_published, retrying
// amq launch seat replace to finalize the published binding must not be blocked by
// the replacement seat's own live wake or exec identity vacancy check, while a fresh
// initial replace without --stop still refuses an active leftover wake.
func TestReplaceSeatPublishedRetryAllowsActiveReplacementWake(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	_, _, digest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: digest}); err != nil {
		t.Fatal(err)
	}

	// Fresh initial replace without --stop refuses an active leftover wake.
	initialWithWake := f.req
	initialWithWake.CheckTargetVacant = func(*fsq.DeliveryRoot, string) (string, error) {
		return "wake_active_or_unverified", errors.New("leftover wake active")
	}
	if res := ReplaceSeat(initialWithWake); res.ExitCode != 6 || res.Reason != "wake_active_or_unverified" {
		t.Fatalf("initial replace with active wake = %+v, want wake_active_or_unverified", res)
	}

	// Crash right after publishing the new binding revision (replacement is already live).
	crashReq := f.req
	crashReq.CrashHook = func(stage string) error {
		if stage == "seat_binding_published" {
			return errors.New("crash after WriteBinding")
		}
		return nil
	}
	if res := ReplaceSeat(crashReq); res.ExitCode != 6 {
		t.Fatalf("seat_binding_published crash = %+v, want exit 6", res)
	}

	// Retry with CheckTargetVacant reporting an active replacement wake MUST converge.
	retryDry := f.req
	retryDry.DryRun = true
	retryDry.CheckTargetVacant = func(*fsq.DeliveryRoot, string) (string, error) {
		return "wake_active_or_unverified", errors.New("replacement wake is already live")
	}
	if res := ReplaceSeat(retryDry); res.ExitCode != 0 || res.Outcome != "would_finish_published" {
		t.Fatalf("post-publish dry-run with active replacement wake = %+v, want would_finish_published", res)
	}
	retryApply := f.req
	retryApply.CheckTargetVacant = retryDry.CheckTargetVacant
	if res := ReplaceSeat(retryApply); res.ExitCode != 0 || res.Outcome != "replaced" {
		t.Fatalf("post-publish apply with active replacement wake = %+v, want replaced", res)
	}
}

func seatRemedy(result SeatReplaceResult) string {
	if result.Remedy == nil {
		return ""
	}
	return *result.Remedy
}

func TestReplaceSeatKeepConversationRefusesNonModelEditsWithNoMutation(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	before, err := LoadConversation(f.req.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}
	oldTicket, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}
	f.req.Config.Agents[1].Command = []string{ClaudeProvider, "--model", "new-model", "--verbose"}
	f.req.KeepConversation = true
	confirmations, stopCalls := 0, 0
	f.req.ConfirmTrust = func(Plan, string) (bool, error) {
		confirmations++
		return true, nil
	}
	f.req.PlanStopSeats = func(StopSeatsRequest) (StopSeatPlan, string, string, error) {
		stopCalls++
		return nil, "", "", nil
	}
	result := ReplaceSeat(f.req)
	if result.ExitCode != 6 || result.Reason != "keep_conversation_requires_model_only" {
		t.Fatalf("non-model result = %+v remedy=%s", result, seatRemedy(result))
	}
	after, err := LoadConversation(f.req.Root, "coder")
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("conversation written on refusal: before=%+v after=%+v err=%v", before, after, err)
	}
	ticket, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil || !reflect.DeepEqual(ticket, oldTicket) {
		t.Fatalf("ticket written on refusal: before=%+v after=%+v err=%v", oldTicket, ticket, err)
	}
	if _, exists, err := loadOptionalJournal(f.req.Root); err != nil || exists {
		t.Fatalf("journal written on refusal: exists=%t err=%v", exists, err)
	}
	if binding, present, err := loadOptionalBinding(f.req.Root); err != nil || !present || !reflect.DeepEqual(binding, f.binding) {
		t.Fatalf("binding written on refusal: present=%t err=%v changed=%t", present, err, !reflect.DeepEqual(binding, f.binding))
	}
	if confirmations != 0 || stopCalls != 0 || len(f.closedPanes) != 0 || len(f.respawned) != 0 {
		t.Fatalf("refusal side effects: confirms=%d stops=%d closed=%v respawned=%v", confirmations, stopCalls, f.closedPanes, f.respawned)
	}
}
