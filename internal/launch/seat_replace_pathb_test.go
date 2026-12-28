//go:build !windows

package launch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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

type pathBSeatFixture struct {
	t             *testing.T
	mu            sync.Mutex
	req           SeatReplaceRequest
	backend       *TmuxBackend
	holder        HolderIdentity
	siblingPID    int
	binding       BindingRecord
	panes         map[string]*tmuxSeatView
	commands      map[string]string // start command of each created pane
	retain        map[string]bool
	look          string // second session of the group, which was used last
	sessionUp     bool
	nextPaneNum   int
	created       []string
	createdTitles []string
	closedPanes   []string
	ackWG         sync.WaitGroup
	onNewWindow   func(pane, handle, nonce string)
}

func newPathBSeatFixture(t *testing.T, recoverExited bool) *pathBSeatFixture {
	t.Helper()
	// Start from the existing seatReplaceFixture so trust, adapters, and fake holders stay consistent.
	base := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	base.req.Config.RecoverExitedSeats = recoverExited

	f := &pathBSeatFixture{
		t:           t,
		req:         base.req,
		backend:     base.backend,
		holder:      base.holder,
		siblingPID:  base.panes["%10"].panePID,
		binding:     base.binding,
		panes:       make(map[string]*tmuxSeatView, len(base.panes)),
		commands:    map[string]string{},
		retain:      map[string]bool{},
		sessionUp:   true,
		nextPaneNum: 30,
	}
	// Keep surviving sibling "lead" (remain-on-exit matches recoverExited), delete vanished "coder" pane!
	for k, v := range base.panes {
		if v.handle == "coder" {
			continue
		}
		cp := *v
		f.panes[k] = &cp
		f.retain[k] = recoverExited
	}
	f.backend.run = f.runTmux

	// Pre-trust the fresh plan so crash-matrix tests focus on Path B state transitions.
	_, _, digest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: digest}); err != nil {
		t.Fatal(err)
	}
	// Default onNewWindow simulates amq __launch-exec acknowledging immediately.
	f.onNewWindow = func(pane, handle, nonce string) {
		f.ackWG.Add(1)
		go func() {
			defer f.ackWG.Done()
			f.ackPathBReplacement(handle, pane, nonce)
		}()
	}
	return f
}

// koow: an absent pane does not prove that the execution-only Pi seat exited.
func TestPathBReplaceChecksExecutionProcessAfterPaneExits(t *testing.T) {
	f := newPathBSeatFixture(t, false)
	ticket, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}
	live := HolderIdentity{PID: f.siblingPID, ProcessStart: "sibling-start", BootID: f.holder.BootID, PIDNamespace: f.holder.PIDNamespace}
	ticket.ExecutionProcess, ticket.TmuxPane = &live, nil
	if err := writeExecutionTicketForTest(f.req.Root, ticket, false); err != nil {
		t.Fatal(err)
	}
	if got := ReplaceSeat(f.req); got.ExitCode != 6 || got.Reason != "seat_live_or_unverified" || got.Target.StopState != "still_running" || len(f.created) != 0 {
		t.Fatalf("replace of live execution process = %+v created=%v", got, f.created)
	}

	dead := HolderIdentity{PID: 2147483647, ProcessStart: "dead-start", BootID: f.holder.BootID, PIDNamespace: f.holder.PIDNamespace}
	ticket.ExecutionProcess = &dead
	if err := writeExecutionTicketForTest(f.req.Root, ticket, false); err != nil {
		t.Fatal(err)
	}
	if got := ReplaceSeat(f.req); got.ExitCode != 0 || got.Outcome != "replaced" || len(f.created) != 1 {
		t.Fatalf("replace after execution process exited = %+v created=%v", got, f.created)
	}
}

func TestPathBReplaceSeatEmbeddedCodexConfirmsSpawn(t *testing.T) {
	f := newPathBSeatFixture(t, false)
	f.backend.healthTimeout = time.Millisecond
	_, executable := testExecutable(t, CodexProvider)
	t.Setenv("PATH", filepath.Dir(executable)+string(os.PathListSeparator)+os.Getenv("PATH"))
	f.req.Adapters = map[string]HarnessAdapter{CodexProvider: seatReplaceCodexAdapter{NewCodexAdapter(CodexProvider)}}
	for i := range f.req.Config.Agents {
		f.req.Config.Agents[i].Adapter = CodexProvider
		f.req.Config.Agents[i].Command = []string{CodexProvider}
	}
	oldExecutable := readProcessExecutable
	readProcessExecutable = func(pid int) (string, error) {
		if pid == f.siblingPID {
			return executable, nil
		}
		return oldExecutable(pid)
	}
	t.Cleanup(func() { readProcessExecutable = oldExecutable })
	testProcessHolder, err := HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	f.onNewWindow = func(pane, handle, nonce string) {
		ticket, err := LoadExecutionTicket(f.req.Root, handle)
		if err != nil || ticket.LaunchNonce != nonce {
			t.Fatalf("load replacement ticket: %v", err)
		}
		holder := HolderIdentity{PID: f.siblingPID, ProcessStart: "sibling-start", BootID: f.holder.BootID, PIDNamespace: f.holder.PIDNamespace}
		ticket.State, ticket.Reason, ticket.ProviderProcess = ExecutionSpawnAttempted, "spawn_attempted", &holder
		if err := writeExecutionTicket(f.req.Root, &Lease{root: f.req.Root, nonce: nonce, holder: testProcessHolder, secret: seatReplaceTestLeaseSecret(t), handleIDs: []string{handle}}, ticket, false); err != nil {
			t.Fatal(err)
		}
	}
	res := ReplaceSeat(f.req)
	if res.ExitCode != 0 || res.Outcome != "replaced" {
		t.Fatalf("Path B embedded Codex replacement = %+v, want replaced", res)
	}
	ticket, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil || ticket.State != ExecutionSpawnAttempted || ticket.TmuxPane != nil {
		t.Fatalf("Path B embedded Codex ticket = %+v, err=%v", ticket, err)
	}
}

func (f *pathBSeatFixture) ackPathBReplacement(handle, pane, nonce string) {
	lease, err := acquireExecutionLease(f.req.Root, nonce)
	if err != nil {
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
	liveHolder := HolderIdentity{PID: f.siblingPID, ProcessStart: "sibling-start", BootID: f.holder.BootID, PIDNamespace: f.holder.PIDNamespace}
	ticket.State = ExecutionAcknowledged
	ticket.Reason = "acknowledged"
	ticket.ProviderProcess = &liveHolder
	ticket.TmuxPane = &TmuxSeatProcess{
		Session: "$1", Window: "@30", Pane: pane, LayoutNonce: f.binding.LaunchNonce,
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

func (f *pathBSeatFixture) runTmux(_ context.Context, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-V":
			return "tmux 3.4", nil
		case "has-session":
			if !f.sessionUp {
				return "", errors.New("can't find session")
			}
			return "", nil
		case "list-sessions":
			if !f.sessionUp {
				return "", errors.New("no server running")
			}
			format := args[len(args)-1]
			if format == "#{pid}" {
				return strconv.Itoa(f.holder.PID) + "\n", nil
			}
			return "$1|trial\n", nil
		case "show-environment":
			if !f.sessionUp {
				return "", errors.New("can't find session")
			}
			return tmuxNonceEnvironment + "=" + f.binding.LaunchNonce + "\n", nil
		case "display-message":
			format := args[len(args)-1]
			if format == "#{pid}" {
				return strconv.Itoa(f.holder.PID) + "\n", nil
			}
			pane := argValue(args, "-t")
			v, ok := f.panes[pane]
			if !ok {
				return "", errors.New("can't find pane: " + pane)
			}
			if f.look != "" && v.session == "$1" {
				seen := *v
				seen.session = f.look
				v = &seen
			}
			dead := "0"
			if v.dead {
				dead = "1"
			}
			if strings.Contains(format, "remain-on-exit") {
				rem := "off"
				matchCmd := "0"
				if f.retain[pane] {
					rem = "on"
					matchCmd = "1"
				}
				return strings.Join([]string{
					v.session, v.window, v.pane, v.handle, v.layout, v.generation,
					strconv.Itoa(v.serverPID), strconv.Itoa(v.panePID), dead, v.deadTime, rem, v.epoch, matchCmd,
				}, tmuxFieldSeparator) + "\n", nil
			}
			if strings.Contains(format, tmuxSeatGenerationOption) {
				return strings.Join([]string{
					v.session, v.window, v.pane, v.handle, v.layout, v.generation,
					strconv.Itoa(v.serverPID), strconv.Itoa(v.panePID), dead, v.deadTime, v.epoch,
				}, tmuxFieldSeparator) + "\n", nil
			}
			return strings.Join([]string{v.pane, v.handle, v.layout, strconv.Itoa(v.serverPID)}, tmuxFieldSeparator) + "\n", nil
		case "list-panes":
			format := args[len(args)-1]
			sessionScope := ""
			if slices.Contains(args, "-s") {
				sessionScope = argValue(args, "-t")
			}
			var lines []string
			listed := make([]*tmuxSeatView, 0, 2*len(f.panes))
			for _, v := range f.panes {
				listed = append(listed, v)
				if f.look != "" && v.session == "$1" {
					seen := *v
					seen.session = f.look
					listed = append(listed, &seen)
				}
			}
			for _, v := range listed {
				if sessionScope != "" && sessionScope != "=trial" && v.session != sessionScope {
					continue
				}
				dead := "0"
				if v.dead {
					dead = "1"
				}
				if strings.Contains(format, tmuxSeatGenerationOption) {
					fields := []string{
						v.session, v.window, v.pane, v.handle, v.layout, v.generation,
						strconv.Itoa(v.serverPID), strconv.Itoa(v.panePID), dead, v.deadTime, v.epoch,
					}
					_, match, _ := strings.Cut(format, "#{m:*")
					if nonce, _, ok := strings.Cut(match, "*,#{pane_start_command}}"); ok {
						started := "0"
						if strings.Contains(f.commands[v.pane], nonce) {
							started = "1"
						}
						fields = append(fields, started)
					}
					lines = append(lines, strings.Join(fields, tmuxFieldSeparator))
				} else if strings.Contains(format, "session_name") {
					lines = append(lines, strings.Join([]string{v.session, "trial", v.pane, v.handle}, tmuxFieldSeparator))
				} else if strings.Contains(format, "pane_dead_status") {
					lines = append(lines, strings.Join([]string{strconv.Itoa(v.serverPID), v.epoch, v.pane, dead, "", ""}, tmuxFieldSeparator))
				} else {
					lines = append(lines, strings.Join([]string{strconv.Itoa(v.serverPID), v.epoch, v.pane}, tmuxFieldSeparator))
				}
			}
			return strings.Join(lines, "\n") + "\n", nil
		case "new-window":
			handle := argValue(args, "-n")
			f.nextPaneNum++
			winID := fmt.Sprintf("@%d", f.nextPaneNum)
			paneID := fmt.Sprintf("%%%d", f.nextPaneNum)
			f.panes[paneID] = &tmuxSeatView{
				session: "$1", window: winID, pane: paneID, handle: handle,
				serverPID: f.holder.PID, panePID: f.siblingPID, epoch: "1",
			}
			f.commands[paneID] = args[len(args)-1]
			f.created = append(f.created, paneID)
			f.createdTitles = append(f.createdTitles, handle)
			return winID + tmuxFieldSeparator + paneID + "\n", nil
		case "set-option":
			pane := argValue(args, "-t")
			if v, ok := f.panes[pane]; ok {
				for j := i + 1; j < len(args); j++ {
					switch args[j] {
					case "@amq_pane_agent":
						if j+1 < len(args) {
							v.handle = args[j+1]
						}
					case tmuxPaneNonceOption:
						if j+1 < len(args) {
							v.layout = args[j+1]
						}
					case "remain-on-exit":
						if j+1 < len(args) && args[j+1] == "on" {
							f.retain[pane] = true
						}
					case tmuxSeatGenerationOption:
						if j+1 < len(args) {
							v.generation = args[j+1]
							if f.onNewWindow != nil {
								cb := f.onNewWindow
								h, p, n := v.handle, v.pane, v.generation
								f.mu.Unlock()
								cb(p, h, n)
								f.mu.Lock()
							}
						}
					}
				}
			}
			return "", nil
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
		}
	}
	return "", fmt.Errorf("unexpected tmux command: %v", args)
}

func TestReplaceSeatPathBVanishedTmuxPaneAndRotatesRevision(t *testing.T) {
	f := newPathBSeatFixture(t, false)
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

	// Dry-run returns would_replace with zero mutations and empty new resource.
	dryReq := f.req
	dryReq.DryRun = true
	dryRes := ReplaceSeat(dryReq)
	if dryRes.ExitCode != 0 || dryRes.Outcome != "would_replace" || dryRes.Target.PreviousResource != "tmux:v1:pane:%11" || dryRes.Target.Resource != "" || !slices.Equal(dryRes.SiblingsUntouched, []string{"lead"}) {
		t.Fatalf("Path B dry-run = %+v, want would_replace", dryRes)
	}
	if len(f.created) != 0 {
		t.Fatalf("dry-run created tmux window: %v", f.created)
	}

	// Apply creates a new window, binds the new pane, rotates Revision (LaunchNonce unchanged), and clears journal.
	res := ReplaceSeat(f.req)
	if res.ExitCode != 0 || res.Outcome != "replaced" || res.Binding != "updated" ||
		res.LayoutGeneration != testLaunchNonce || res.PreviousGeneration != testLaunchNonce ||
		!validUUID(res.Generation) || res.Generation == testLaunchNonce ||
		res.Target.PreviousResource != "tmux:v1:pane:%11" || res.Target.Resource != "tmux:v1:pane:%31" {
		t.Fatalf("Path B apply = %+v", res)
	}
	if len(f.created) != 1 || f.created[0] != "%31" {
		t.Fatalf("created windows = %v, want [%%31]", f.created)
	}
	if !slices.Equal(f.createdTitles, []string{"collab/coder"}) {
		t.Fatalf("created window titles = %v, want [collab/coder]", f.createdTitles)
	}
	if _, present, err := loadOptionalJournal(f.req.Root); err != nil || present {
		t.Fatalf("journal still present after Path B apply: present=%t err=%v", present, err)
	}
	updatedBinding, err := LoadBinding(f.req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if updatedBinding.LaunchNonce != testLaunchNonce || updatedBinding.Revision != res.Generation {
		t.Fatalf("updated binding = %+v", updatedBinding)
	}
	if coderRes, count := findBoundResource(updatedBinding, "coder"); count != 1 || coderRes.OpaqueID != "tmux:v1:pane:%31" {
		t.Fatalf("coder bound resource = %+v (count=%d), want tmux:v1:pane:%%31", coderRes, count)
	}
	// The replaced ticket nonce is neither the layout nor the new revision;
	// only the recorded layout ties the seat to its binding.
	replaced, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}
	if layout, resource := replaced.SeatLayout(); layout != updatedBinding.LaunchNonce || resource != "tmux:v1:pane:%31" ||
		replaced.LaunchNonce == updatedBinding.LaunchNonce || replaced.LaunchNonce == updatedBinding.Revision {
		t.Fatalf("replaced ticket nonce %s layout %s resource %s, binding %+v", replaced.LaunchNonce, layout, resource, updatedBinding)
	}

	// Sibling "lead" conversation, ticket, and pane were never touched.
	leadAfterConv, err := LoadConversation(f.req.Root, "lead")
	if err != nil || !reflect.DeepEqual(leadBeforeConv, leadAfterConv) {
		t.Fatalf("sibling conversation changed: before=%+v after=%+v err=%v", leadBeforeConv, leadAfterConv, err)
	}
	leadAfterTicket, err := LoadExecutionTicket(f.req.Root, "lead")
	if err != nil || !reflect.DeepEqual(leadBeforeTicket, leadAfterTicket) {
		t.Fatalf("sibling ticket changed: before=%+v after=%+v err=%v", leadBeforeTicket, leadAfterTicket, err)
	}
	coderAfterConv, err := LoadConversation(f.req.Root, "coder")
	if err != nil || coderAfterConv.State != CaptureReady || coderAfterConv.Identity.ID == coderBeforeConv.Identity.ID {
		t.Fatalf("coder conversation after Path B = %+v (before=%+v, err=%v)", coderAfterConv, coderBeforeConv, err)
	}

	// Regression (codex-lead review of 988cbbcb, finding 3): previewing the just-replaced
	// live default seat must recognize the seat's layout/pane association and refuse
	// seat_live_or_unverified (not ticket_unverified), and a second exit+replacement must succeed.
	livePreview := f.req
	livePreview.DryRun = true
	if res := ReplaceSeat(livePreview); res.ExitCode != 6 || res.Reason != "seat_live_or_unverified" {
		t.Fatalf("preview of just-replaced live default seat = %+v, want seat_live_or_unverified", res)
	}

	// Simulate the replaced default seat (%31) exiting and vanishing, then replace a second time.
	f.mu.Lock()
	delete(f.panes, "%31")
	f.mu.Unlock()
	prevTicket, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}
	deadHolder := HolderIdentity{PID: 999998, ProcessStart: "dead-start", BootID: f.holder.BootID, PIDNamespace: f.holder.PIDNamespace}
	prevTicket.ProviderProcess = &deadHolder
	if prevTicket.TmuxPane != nil {
		prevTicket.TmuxPane.PaneProcess = deadHolder
		prevTicket.TmuxPane.Exec = deadHolder
	}
	lease, err := AcquireLease(f.req.Root, prevTicket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("coder"); err != nil {
		t.Fatal(err)
	}
	if err := writeExecutionTicket(f.req.Root, lease, prevTicket, false); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}

	secondDry := f.req
	secondDry.DryRun = true
	secondDry.Generation = res.Generation
	if res2Dry := ReplaceSeat(secondDry); res2Dry.ExitCode != 0 || res2Dry.Outcome != "would_replace" || res2Dry.Target.PreviousResource != "tmux:v1:pane:%31" {
		t.Fatalf("second Path B dry-run = %+v, want would_replace", res2Dry)
	}
	secondReq := f.req
	secondReq.Generation = res.Generation
	res2 := ReplaceSeat(secondReq)
	if res2.ExitCode != 0 || res2.Outcome != "replaced" || res2.LayoutGeneration != testLaunchNonce ||
		res2.PreviousGeneration != res.Generation || res2.Generation == res.Generation ||
		res2.Target.PreviousResource != "tmux:v1:pane:%31" || res2.Target.Resource != "tmux:v1:pane:%32" {
		t.Fatalf("second Path B apply = %+v", res2)
	}
}

// Review finding: a replacement whose program ended right after its start was
// reported as replaced, and one that ended earlier was refused without a cause.
//
// Review finding: the command sends no Context, and the report of the end gave
// that nil Context to the version probe of the provider, which panicked.
func TestReplaceSeatReportsProgramThatEndsAtOnce(t *testing.T) {
	f := newPathBSeatFixture(t, false)
	f.req.Adapters[ClaudeProvider] = contextProbeClaude{seatReplaceClaudeAdapter{NewClaudeAdapter(ClaudeProvider)}}
	f.req.Context = nil
	inspect := inspectProcess
	t.Cleanup(func() { inspectProcess = inspect })
	check := f.req.CheckSeatRuntime
	f.req.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		id, err := check(ticket, state)
		if state == SeatReplacement && err == nil {
			f.ackWG.Wait()
			inspectProcess = func(pid int) processInfo {
				if pid == f.siblingPID {
					return processInfo{PID: pid}
				}
				return inspect(pid)
			}
			f.mu.Lock()
			delete(f.panes, "%31")
			f.mu.Unlock()
		}
		return id, err
	}
	result := ReplaceSeat(f.req)
	for _, reason := range []string{result.Reason, "replaced", "seat_replace_exited_after_ack"} {
		got := result
		if reason != result.Reason {
			f.req.Context = context.Background()
			got.Reason = reason
			got = reportReplacementEnd(f.req, got)
		}
		if got.ExitCode != 6 || got.Reason != "seat_replace_exited_after_ack" || got.Remedy == nil ||
			!strings.Contains(*got.Remedy, "pane %31 is gone") || !strings.HasSuffix(*got.Remedy, "run amq launch seat replace --session collab --handle coder --keep-conversation") {
			t.Errorf("result after %s = %+v remedy=%s", reason, got, seatRemedy(got))
		}
	}
}

// contextProbeClaude uses the Context as the version probe of a provider does.
type contextProbeClaude struct{ seatReplaceClaudeAdapter }

func (a contextProbeClaude) Capabilities(ctx context.Context) AdapterCapabilities {
	exec.CommandContext(ctx, ClaudeProvider, "--version")
	return a.seatReplaceClaudeAdapter.Capabilities(ctx)
}

// Finding agent-message-queue-ty7i: next to a living seat, no command started an
// ended seat with its saved conversation, and a launch that met a pane that was
// gone named no command at all.
func TestLaunchNamesReplacementThatKeepsConversationOfEndedSeat(t *testing.T) {
	f := newPathBSeatFixture(t, false)
	f.req.Adapters[ClaudeProvider] = keepConversationTestMintTicket(t, f.req.Root, "coder")
	prior, err := LoadConversation(f.req.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	if err := os.MkdirAll(filepath.Join(config, "projects", "p"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "projects", "p", prior.Identity.ID+".jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	launch := ReconcileRequest{
		ProjectRoot: f.req.ProjectRoot, Session: f.req.Session, AMQPath: f.req.AMQPath, Root: f.req.Root, Config: f.req.Config,
		Launcher: LauncherTMux, Adapters: f.req.Adapters, Backends: f.req.Backends, TrustStore: f.req.TrustStore, HostIdentity: f.req.HostIdentity,
		ConfirmTrust: func(Plan, string) (bool, error) { return true, nil },
	}
	keep := launch
	keep.OnLive = map[string]string{"lead": OnLiveKeep, "coder": OnLiveKeep}
	preview := launch
	preview.DryRun = true
	// The first launch confirms the trust that the preview needs.
	for i, name := range []string{"launch", "keep", "preview"} {
		result, err := Reconcile([]ReconcileRequest{launch, keep, preview}[i])
		if err != nil {
			t.Fatal(err)
		}
		if result.AggregateCode != 6 || !strings.Contains(result.Detail, "seat coder: pane ") || !strings.HasSuffix(result.Detail, "tmux kept no exit status or text") ||
			result.Remedy != "correct the cause; coder starts with its saved conversation; then run amq launch seat replace --session collab --handle coder --keep-conversation" {
			t.Errorf("%s = %q, remedy %q", name, result.Detail, result.Remedy)
		}
	}
	f.req.KeepConversation = true
	// Review finding: after an interruption, launch and close named the command
	// without --keep-conversation, and that command refused.
	checkInterruptedKeepRemedies(t, f.req, launch, preview, "seat_pathb_staged")
	if result := ReplaceSeat(f.req); result.Reason != "seat_op_aborted_clean" {
		t.Fatalf("rerun after the interruption = %+v remedy=%s", result, seatRemedy(result))
	}
	if result := ReplaceSeat(f.req); result.ExitCode != 0 || result.Outcome != "replaced" {
		t.Fatalf("replacement = %+v remedy=%s", result, seatRemedy(result))
	}
	if ticket, err := LoadExecutionTicket(f.req.Root, "coder"); err != nil || ticket.ConversationID != prior.Identity.ID {
		t.Fatalf("ticket = %+v, %v, want conversation %q", ticket, err, prior.Identity.ID)
	}
}

// Review finding: a window of the user kept the tmux session open after the last
// agent, and launch stopped on that window without a cause or a command.
func TestLaunchNamesEndedSeatsBesideWindowOfUser(t *testing.T) {
	f := newPathBSeatFixture(t, false)
	user := *f.panes["%10"]
	user.pane, user.handle = "%9", ""
	delete(f.panes, "%10")
	f.panes["%9"] = &user
	run := f.backend.run
	f.backend.run = func(ctx context.Context, args ...string) (string, error) {
		if slices.Contains(args, "list-windows") {
			return strings.Join([]string{"$1", "trial", "@9", ""}, tmuxFieldSeparator), nil
		}
		return run(ctx, args...)
	}
	result, err := Reconcile(ReconcileRequest{
		ProjectRoot: f.req.ProjectRoot, Session: f.req.Session, AMQPath: f.req.AMQPath, Root: f.req.Root, Config: f.req.Config,
		Launcher: LauncherTMux, Adapters: f.req.Adapters, Backends: f.req.Backends, TrustStore: f.req.TrustStore, HostIdentity: f.req.HostIdentity,
		ConfirmTrust: func(Plan, string) (bool, error) { return true, nil },
	})
	if err != nil || result.Restart == nil || !slices.Equal(result.Restart.Handles, []string{"lead", "coder"}) {
		t.Fatalf("launch = %+v, %v, want the end of both seats", result, err)
	}
}

// checkInterruptedKeepRemedies stops a replacement at stage, and wants its exact
// rerun from launch, from the preview and from close.
func checkInterruptedKeepRemedies(t *testing.T, req SeatReplaceRequest, launch, preview ReconcileRequest, stage string) {
	t.Helper()
	req.CrashHook = func(reached string) error {
		if reached == stage {
			return errors.New("interrupted")
		}
		return nil
	}
	if result := ReplaceSeat(req); result.ExitCode != 6 || seatRemedy(result) != "interrupted" {
		t.Fatalf("interrupted replacement = %+v remedy=%s", result, seatRemedy(result))
	}
	remedies := map[string]string{"close": seatRemedy(SeatReplaceResult{Remedy: CloseLayout(LayoutCloseRequest{
		Root: req.Root, Session: req.Session, DryRun: true, Backends: req.Backends,
		CheckRuntime: func(*fsq.DeliveryRoot, []LayoutCloseTarget) (string, string, error) { return "", "", nil },
	}).Remedy})}
	// The preview runs first: a launch records trust in the shared store.
	for i, name := range []string{"preview", "launch"} {
		result, err := Reconcile([]ReconcileRequest{preview, launch}[i])
		if err != nil {
			t.Fatal(err)
		}
		remedies[name] = result.Remedy
	}
	for name, remedy := range remedies {
		if !strings.Contains(remedy, "run amq launch seat replace --session collab --handle coder --keep-conversation") {
			t.Errorf("remedy of %s = %q, want the exact rerun", name, remedy)
		}
	}
}

// Finding agent-message-queue-ty7i: with two ended seats, each replacement
// refused because of the missing pane of the other one. Review finding: so did
// the rerun that rolls back an interrupted replacement.
func TestReplaceSeatIgnoresSiblingWhosePaneIsGone(t *testing.T) {
	f := newPathBSeatFixture(t, false)
	delete(f.panes, "%10")
	interrupted := f.req
	interrupted.CrashHook = func(stage string) error {
		if stage == "seat_pathb_staged" {
			return errors.New("interrupted")
		}
		return nil
	}
	if result := ReplaceSeat(interrupted); result.ExitCode != 6 {
		t.Fatalf("interrupted replacement = %+v", result)
	}
	if result := ReplaceSeat(f.req); result.Reason != "seat_op_aborted_clean" {
		t.Fatalf("rerun after the interruption = %+v remedy=%s", result, seatRemedy(result))
	}
	if result := ReplaceSeat(f.req); result.ExitCode != 0 || result.Outcome != "replaced" {
		t.Fatalf("replacement = %+v remedy=%s", result, seatRemedy(result))
	}
}

func TestReplaceSeatPathBTitleTimeoutDoesNotBlockReplacement(t *testing.T) {
	f := newPathBSeatFixture(t, false)
	original := f.backend.run
	f.backend.run = func(ctx context.Context, args ...string) (string, error) {
		if slices.Contains(args, "automatic-rename") {
			f.mu.Lock()
			paneID := f.created[len(f.created)-1]
			generationStamped := f.panes[paneID].generation != ""
			f.mu.Unlock()
			if !generationStamped {
				t.Error("title update ran before replacement generation stamping")
			}
			<-ctx.Done()
			return "", ctx.Err()
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return original(ctx, args...)
	}
	res := ReplaceSeat(f.req)
	if res.ExitCode != 0 || res.Outcome != "replaced" || res.Target.Resource != "tmux:v1:pane:%31" {
		t.Fatalf("replacement with title timeout = %+v", res)
	}
	binding, err := LoadBinding(f.req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if resource, count := findBoundResource(binding, "coder"); count != 1 || resource.OpaqueID != "tmux:v1:pane:%31" {
		t.Fatalf("replacement binding = %+v, count %d", resource, count)
	}
}

func TestReplaceSeatPathBTitleHonorsCallerCancellation(t *testing.T) {
	f := newPathBSeatFixture(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.req.Context = ctx
	original := f.backend.run
	titleStarted := make(chan struct{})
	titleReturned := make(chan struct{})
	f.backend.run = func(ctx context.Context, args ...string) (string, error) {
		if slices.Contains(args, "automatic-rename") {
			close(titleStarted)
			<-ctx.Done()
			close(titleReturned)
			return "", ctx.Err()
		}
		return original(ctx, args...)
	}
	resultCh := make(chan SeatReplaceResult, 1)
	go func() { resultCh <- ReplaceSeat(f.req) }()
	select {
	case <-titleStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("title update did not start")
	}
	binding, err := LoadBinding(f.req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if resource, count := findBoundResource(binding, "coder"); count != 1 || resource.OpaqueID != "tmux:v1:pane:%31" {
		t.Errorf("binding was not published before title update: %+v, count %d", resource, count)
	}
	cancel()
	select {
	case <-titleReturned:
	case <-time.After(500 * time.Millisecond):
		<-resultCh
		t.Fatal("title update ignored caller cancellation")
	}
	select {
	case res := <-resultCh:
		if res.ExitCode != 0 || res.Outcome != "replaced" || res.Target.Resource != "tmux:v1:pane:%31" {
			t.Fatalf("replacement after cancellation = %+v", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("replacement did not finish after title cancellation")
	}
}

func TestReplaceSeatPathBRefusesNonSessionLayoutAndLiveDefaultSeat(t *testing.T) {
	// Live non-retained seat (remain-on-exit off) refuses seat_live_or_unverified, not seat_leaf_moved.
	f := newPathBSeatFixture(t, false)
	liveReq := f.req
	liveReq.Handle = "lead"
	if res := ReplaceSeat(liveReq); res.ExitCode != 6 || res.Reason != "seat_live_or_unverified" {
		t.Fatalf("live default seat = %+v, want seat_live_or_unverified", res)
	}

	// Non-session tmux layout with absent pane refuses seat_terminal_absent.
	nonSession := f.binding
	kept := make([]ResourceIdentity, 0, len(nonSession.Resources.Resources))
	for _, res := range nonSession.Resources.Resources {
		if strings.HasPrefix(res.OpaqueID, "tmux:v1:session:") {
			continue
		}
		kept = append(kept, res)
	}
	nonSession.Resources.Resources = kept
	lease, err := AcquireLease(f.req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteBinding(f.req.Root, lease, nonSession); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if res := ReplaceSeat(f.req); res.ExitCode != 6 || res.Reason != "seat_terminal_absent" {
		t.Fatalf("non-session absent pane = %+v, want seat_terminal_absent", res)
	}
}

// Review finding: PR #2818 review found that path B admitted a live holder
// when the native Pi model-stop request was set.
func TestReplaceSeatPathBRefusesLiveHolderWithNativeModelStop(t *testing.T) {
	f := newPathBSeatFixture(t, false)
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
	liveHolder := HolderIdentity{PID: f.siblingPID, ProcessStart: "sibling-start", BootID: f.holder.BootID, PIDNamespace: f.holder.PIDNamespace}
	ticket.Provider = PiProvider
	ticket.ProviderProcess = &liveHolder
	ticket.TmuxPane.Exec, ticket.TmuxPane.PaneProcess = liveHolder, liveHolder
	if err := WriteExecutionTicket(f.req.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	req := f.req
	req.Stop, req.KeepConversation = true, true
	declarationPath := filepath.Join(t.TempDir(), "launch.json")
	declaration := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["pi","--model","old"],"resume_policy":"resume"}]}`)
	if err := os.WriteFile(declarationPath, declaration, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseProjectConfig(declarationPath, declaration)
	if err != nil {
		t.Fatal(err)
	}
	edit, updated, err := PlanModelDeclaration(declarationPath, "coder", "provider/new-model", cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	req.Model, req.ModelEdit, req.Config, req.DeclarationPath = "provider/new-model", &edit, updated, declarationPath
	planned := false
	req.PlanStopSeats = func(StopSeatsRequest) (StopSeatPlan, string, string, error) {
		planned = true
		return nil, "", "", errors.New("live holder must be refused before stop planning")
	}
	result := ReplaceSeat(req)
	if planned || result.ExitCode != 6 || result.Reason != "stop_preconditions_unproven" {
		t.Fatalf("path B live native-stop replacement = %+v, stop planned = %t", result, planned)
	}
}

func TestReplaceSeatPathBCrashRecoveryMatrix(t *testing.T) {
	t.Run("intent_zero_effect_rollback_and_competing_writers", func(t *testing.T) {
		f := newPathBSeatFixture(t, false)
		priorConv, err := LoadConversation(f.req.Root, "coder")
		if err != nil {
			t.Fatal(err)
		}
		priorTicket, err := LoadExecutionTicket(f.req.Root, "coder")
		if err != nil {
			t.Fatal(err)
		}

		crashReq := f.req
		crashReq.CrashHook = func(stage string) error {
			if stage == "seat_pathb_staged" {
				return errors.New("crash before new-window")
			}
			return nil
		}
		if res := ReplaceSeat(crashReq); res.ExitCode != 6 {
			t.Fatalf("seat_pathb_staged crash = %+v, want exit 6", res)
		}

		// Competing Reconcile, CloseLayout, InspectReboot, and ReplaceSeat(lead) must all refuse.
		recRes, recErr := Reconcile(ReconcileRequest{
			ProjectRoot: f.req.ProjectRoot, Session: f.req.Session, AMQPath: f.req.AMQPath,
			Root: f.req.Root, Config: f.req.Config, Adapters: f.req.Adapters, Backends: f.req.Backends,
			TrustStore: f.req.TrustStore, HostIdentity: f.req.HostIdentity,
			ConfirmTrust: func(Plan, string) (bool, error) { return true, nil },
		})
		if recErr != nil || recRes.AggregateCode != 6 {
			t.Fatalf("competing Reconcile = %+v, err=%v, want exit 6", recRes, recErr)
		}
		if closeRes := CloseLayout(LayoutCloseRequest{
			Root: f.req.Root, Session: f.req.Session, DryRun: true, Backends: f.req.Backends,
			CheckRuntime: func(*fsq.DeliveryRoot, []LayoutCloseTarget) (string, string, error) { return "", "", nil },
		}); closeRes.ExitCode != 6 || closeRes.Remedy == nil || !strings.Contains(*closeRes.Remedy, "run amq launch seat replace --session collab --handle coder") {
			t.Fatalf("competing CloseLayout = %+v, want exit 6 and the unfinished replacement", closeRes)
		}
		if rebootState := InspectReboot(f.req.Root, f.req.HostIdentity, f.req.Backends); rebootState.Status != "action_required" {
			t.Fatalf("competing InspectReboot = %+v, want action_required", rebootState)
		}
		other := f.req
		other.Handle = "lead"
		if res := ReplaceSeat(other); res.ExitCode != 6 || res.Reason != "launch_journal_unresolved" {
			t.Fatalf("competing ReplaceSeat(lead) = %+v, want launch_journal_unresolved", res)
		}

		// --dry-run reports would_rollback_clean; apply restores snapshots and clears journal.
		dry := f.req
		dry.DryRun = true
		if res := ReplaceSeat(dry); res.ExitCode != 0 || res.Outcome != "would_rollback_clean" {
			t.Fatalf("intent dry-run = %+v, want would_rollback_clean", res)
		}
		if res := ReplaceSeat(f.req); res.ExitCode != 6 || res.Reason != "seat_op_aborted_clean" {
			t.Fatalf("intent rollback apply = %+v, want seat_op_aborted_clean", res)
		}
		if _, present, err := loadOptionalJournal(f.req.Root); err != nil || present {
			t.Fatalf("journal still present after rollback: present=%t err=%v", present, err)
		}
		gotConv, err := LoadConversation(f.req.Root, "coder")
		if err != nil || !reflect.DeepEqual(gotConv, priorConv) {
			t.Fatalf("restored conv = %+v, want %+v", gotConv, priorConv)
		}
		gotTicket, err := LoadExecutionTicket(f.req.Root, "coder")
		if err != nil || !reflect.DeepEqual(gotTicket, priorTicket) {
			t.Fatalf("restored ticket = %+v, want %+v", gotTicket, priorTicket)
		}
	})

	t.Run("window_created_before_mutated_adopts_without_respawning", func(t *testing.T) {
		f := newPathBSeatFixture(t, false)
		crashReq := f.req
		crashReq.CrashHook = func(stage string) error {
			if stage == "seat_pathb_window_created" {
				return errors.New("crash between new-window and mutated journal write")
			}
			return nil
		}
		if res := ReplaceSeat(crashReq); res.ExitCode != 6 {
			t.Fatalf("seat_pathb_window_created crash = %+v, want exit 6", res)
		}
		f.ackWG.Wait()
		if len(f.created) != 1 {
			t.Fatalf("created = %v, want 1", f.created)
		}

		// Dry-run discovers the created pane in tmux and plans would_resume_verification.
		dry := f.req
		dry.DryRun = true
		if res := ReplaceSeat(dry); res.ExitCode != 0 || res.Outcome != "would_resume_verification" || res.Target.Resource != "tmux:v1:pane:%31" {
			t.Fatalf("discovered intent dry-run = %+v, want would_resume_verification", res)
		}
		// Apply adopts & finishes without creating a second window!
		if res := ReplaceSeat(f.req); res.ExitCode != 0 || res.Outcome != "replaced" || res.Target.Resource != "tmux:v1:pane:%31" {
			t.Fatalf("discovered intent apply = %+v, want replaced", res)
		}
		if len(f.created) != 1 {
			t.Fatalf("created a duplicate window on recovery: %v", f.created)
		}
	})

	// Regression (codex-lead review of 988cbbcb, finding 2): interruption after new-window
	// before pane markers complete (or when validateJoinSession fails) must NOT report
	// would_rollback_clean; it must preserve ambiguous state with seat_replace_unfinished.
	t.Run("partial_unmarked_window_and_unverified_session_fail_closed", func(t *testing.T) {
		f := newPathBSeatFixture(t, false)
		crashReq := f.req
		crashReq.CrashHook = func(stage string) error {
			if stage == "seat_pathb_window_unmarked" {
				return errors.New("crash after new-window before markers")
			}
			return nil
		}
		if res := ReplaceSeat(crashReq); res.ExitCode != 6 {
			t.Fatalf("seat_pathb_window_unmarked crash = %+v, want exit 6", res)
		}
		dry := f.req
		dry.DryRun = true
		if res := ReplaceSeat(dry); res.ExitCode != 6 || res.Reason != "seat_replace_unfinished" {
			t.Fatalf("partial unmarked window dry-run = %+v, want seat_replace_unfinished", res)
		}
		if res := ReplaceSeat(f.req); res.ExitCode != 6 || res.Reason != "seat_replace_unfinished" {
			t.Fatalf("partial unmarked window apply = %+v, want seat_replace_unfinished", res)
		}
		if _, present, err := loadOptionalJournal(f.req.Root); err != nil || !present {
			t.Fatalf("journal was unexpectedly cleared on partial window: present=%t err=%v", present, err)
		}

		// Even with zero extra panes, a session that cannot be read does not prove zero effect.
		f2 := newPathBSeatFixture(t, false)
		crashStaged := f2.req
		crashStaged.CrashHook = func(stage string) error {
			if stage == "seat_pathb_staged" {
				return errors.New("crash before new-window")
			}
			return nil
		}
		_ = ReplaceSeat(crashStaged)
		f2.mu.Lock()
		f2.sessionUp = false
		f2.mu.Unlock()
		dryUnverified := f2.req
		dryUnverified.DryRun = true
		if res := ReplaceSeat(dryUnverified); res.ExitCode != 6 || res.Reason != "seat_replace_unfinished" {
			t.Fatalf("unverified session intent dry-run = %+v, want seat_replace_unfinished", res)
		}
	})

	// Review finding on #2997: the rerun only said to inspect the ticket when the
	// pane of an acknowledged replacement was gone, and no command ended the state.
	// The same state had no command when AMQ stopped before it recorded the pane.
	t.Run("acknowledged_replacement_without_its_pane_is_finished_and_replaced", func(t *testing.T) {
		for _, stopped := range []string{"seat_pathb_mutated", "seat_pathb_window_created"} {
			f := newPathBSeatFixture(t, false)
			crashReq := f.req
			crashReq.CrashHook = func(stage string) error {
				if stage == stopped {
					return errors.New("crash before the replacement is published")
				}
				return nil
			}
			if res := ReplaceSeat(crashReq); res.ExitCode != 6 {
				t.Fatalf("%s crash = %+v, want exit 6", stopped, res)
			}
			f.ackWG.Wait()
			delete(f.panes, f.created[0])
			ticket, err := LoadExecutionTicket(f.req.Root, "coder")
			if err != nil {
				t.Fatal(err)
			}
			dead := HolderIdentity{PID: 2147483647, ProcessStart: "dead-start", BootID: f.holder.BootID, PIDNamespace: f.holder.PIDNamespace}
			ticket.ProviderProcess, ticket.TmuxPane.PaneProcess, ticket.TmuxPane.Exec = &dead, dead, dead
			if stopped == "seat_pathb_mutated" {
				ticket.TmuxPane = nil
			}
			if err := writeExecutionTicketForTest(f.req.Root, ticket, false); err != nil {
				t.Fatal(err)
			}
			res := ReplaceSeat(f.req)
			if res.ExitCode != 6 || res.Reason != "seat_replace_exited_after_ack" || !strings.Contains(seatRemedy(res), "amq launch seat replace --session collab --handle coder") || journalPresent(f.req.Root) {
				t.Fatalf("%s: rerun = %+v remedy=%s, want the finished replacement and its command", stopped, res, seatRemedy(res))
			}
			if res := ReplaceSeat(f.req); res.ExitCode != 0 || res.Outcome != "replaced" {
				t.Fatalf("%s: named command = %+v remedy=%s, want replaced", stopped, res, seatRemedy(res))
			}
		}
	})

	t.Run("post_publish_retry_allows_active_replacement_wake_and_enforces_cas", func(t *testing.T) {
		f := newPathBSeatFixture(t, false)
		crashReq := f.req
		crashReq.CrashHook = func(stage string) error {
			if stage == "seat_pathb_binding_published" {
				return errors.New("crash after WriteBinding before ClearJournal")
			}
			return nil
		}
		if res := ReplaceSeat(crashReq); res.ExitCode != 6 {
			t.Fatalf("seat_pathb_binding_published crash = %+v, want exit 6", res)
		}

		// Stale --if-generation (old baseline) must refuse generation_mismatch.
		staleDry := f.req
		staleDry.DryRun = true
		staleDry.Generation = testLaunchNonce
		if res := ReplaceSeat(staleDry); res.ExitCode != 6 || res.Reason != "generation_mismatch" {
			t.Fatalf("post-publish stale CAS = %+v, want generation_mismatch", res)
		}

		// Active replacement wake must NOT block post-publish convergence.
		retryDry := f.req
		retryDry.DryRun = true
		retryDry.CheckTargetVacant = func(*fsq.DeliveryRoot, string) (string, error) {
			return "wake_active_or_unverified", errors.New("replacement wake already live")
		}
		if res := ReplaceSeat(retryDry); res.ExitCode != 0 || res.Outcome != "would_finish_published" {
			t.Fatalf("post-publish dry-run = %+v, want would_finish_published", res)
		}
		retryApply := f.req
		retryApply.CheckTargetVacant = retryDry.CheckTargetVacant
		if res := ReplaceSeat(retryApply); res.ExitCode != 0 || res.Outcome != "replaced" {
			t.Fatalf("post-publish apply = %+v, want replaced", res)
		}
		if _, present, err := loadOptionalJournal(f.req.Root); err != nil || present {
			t.Fatalf("journal still present after post-publish retry: present=%t err=%v", present, err)
		}
	})

	t.Run("vanished_pending_replacement_settles_absent_and_failed_replacement_can_be_abandoned", func(t *testing.T) {
		// Review finding: a replacement that keeps the conversation was never
		// settled or abandoned, and a pane that only the tmux configuration of
		// the user retains was never closed.
		for _, tc := range []struct {
			name                     string
			recover, abandoned, keep bool
		}{
			{name: "default-settle-absent"},
			{name: "abandon-failed", recover: true, abandoned: true},
			{name: "keep-settle-absent", keep: true},
			{name: "keep-abandon-failed-in-pane-retained-by-user", abandoned: true, keep: true},
		} {
			abandoned := tc.abandoned
			t.Run(tc.name, func(t *testing.T) {
				f := newPathBSeatFixture(t, tc.recover)
				if tc.keep {
					f.req.Adapters[ClaudeProvider] = keepConversationTestMintTicket(t, f.req.Root, "coder")
					f.req.ConfirmTrust = func(Plan, string) (bool, error) { return true, nil }
					f.req.KeepConversation = true
				}
				priorConv, err := LoadConversation(f.req.Root, "coder")
				if err != nil {
					t.Fatal(err)
				}
				f.onNewWindow = func(pane, _, _ string) {
					f.mu.Lock()
					if abandoned {
						f.panes[pane].dead = true
						f.panes[pane].deadTime = "1700000000"
					} else {
						delete(f.panes, pane)
					}
					f.mu.Unlock()
				}
				if res := ReplaceSeat(f.req); res.ExitCode != 6 || res.Reason != "seat_replace_exited_unconfirmed" {
					t.Fatalf("replacement initial = %+v, want seat_replace_exited_unconfirmed", res)
				}

				ticket, err := LoadExecutionTicket(f.req.Root, "coder")
				if err != nil {
					t.Fatal(err)
				}
				if ticket.State != ExecutionPending {
					t.Fatalf("replacement ticket = %+v, want pending before provider exec", ticket)
				}
				if abandoned {
					// Regression: a retained dead pane
					// reaches shared Path B settlement after a real acknowledge/revert.
					lease, err := AcquireLease(f.req.Root, ticket.LaunchNonce)
					if err != nil {
						t.Fatal(err)
					}
					if err := lease.LockHandles("coder"); err != nil {
						t.Fatal(err)
					}
					if _, err := CompareAndSwapExecutionTicket(f.req.Root, lease, "coder", ExecutionPending, ExecutionSpawnAttempted, "spawn_attempted"); err != nil {
						t.Fatal(err)
					}
					if _, err := acknowledgeProviderExec(f.req.Root, lease, "coder"); err != nil {
						t.Fatal(err)
					}
					if err := lease.Release(); err != nil {
						t.Fatal(err)
					}
					if err := RevertExecution(f.req.Root, "coder", ticket.LaunchNonce); err != nil {
						t.Fatal(err)
					}
					ticket, err = LoadExecutionTicket(f.req.Root, "coder")
					if err != nil {
						t.Fatal(err)
					}
					ticket.ExecutionProcess = stoppedExecutionProcessForTest(&ticket)
					if err := writeExecutionTicketForTest(f.req.Root, ticket, true); err != nil {
						t.Fatal(err)
					}
				}

				if abandoned {
					plain := f.req
					plain.DryRun = true
					if res := ReplaceSeat(plain); res.ExitCode != 6 || res.Reason != "seat_replace_unfinished" {
						t.Fatalf("plain failed replacement = %+v, want explicit abandonment", res)
					}
				}
				dry := f.req
				dry.DryRun = true
				dry.AbandonFailed = abandoned
				wantDry := "would_settle_absent"
				if abandoned {
					// The command line refuses --keep-conversation here.
					dry.KeepConversation = false
					wantDry = "would_abandon_failed"
				}
				if res := ReplaceSeat(dry); res.ExitCode != 0 || res.Outcome != wantDry {
					t.Fatalf("replacement dry-run = %+v, want %s", res, wantDry)
				}

				applyReq := f.req
				applyReq.AbandonFailed, applyReq.KeepConversation = abandoned, dry.KeepConversation
				res := ReplaceSeat(applyReq)
				const restart = "to start coder again, run amq launch --session collab --launcher tmux --on-live keep"
				if abandoned {
					if res.ExitCode != 0 || res.Outcome != "abandoned_failed" || res.Warning != restart {
						t.Fatalf("--abandon-failed = %+v remedy=%s, want abandoned_failed", res, seatRemedy(res))
					}
				} else if res.ExitCode != 6 || res.Reason != "seat_replace_settled_absent" || !strings.HasSuffix(seatRemedy(res), "; "+restart) {
					t.Fatalf("default settle = %+v remedy=%s, want seat_replace_settled_absent", res, seatRemedy(res))
				}
				if _, present, err := loadOptionalJournal(f.req.Root); err != nil || present {
					t.Fatalf("journal still present after Path B settle: present=%t err=%v", present, err)
				}
				gotConv, err := LoadConversation(f.req.Root, "coder")
				if err != nil || !reflect.DeepEqual(gotConv, priorConv) {
					t.Fatalf("restored conv = %+v, want %+v", gotConv, priorConv)
				}
				if _, err := LoadExecutionTicket(f.req.Root, "coder"); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("failed ticket still exists: %v", err)
				}
				settledBinding, err := LoadBinding(f.req.Root)
				if err != nil || !slices.Equal(boundHandlesSorted(settledBinding), []string{"lead"}) || settledBinding.LaunchNonce != testLaunchNonce || !validUUID(settledBinding.Revision) {
					t.Fatalf("settled binding = %+v, err=%v", settledBinding, err)
				}
			})
		}
	})

	t.Run("crash_after_settling_journal_plain_rerun_resumes_abandon", func(t *testing.T) {
		f := newPathBSeatFixture(t, true)
		f.onNewWindow = func(pane, _, _ string) {
			f.mu.Lock()
			delete(f.panes, pane)
			f.mu.Unlock()
		}
		if res := ReplaceSeat(f.req); res.ExitCode != 6 {
			t.Fatalf("replacement = %+v", res)
		}
		failProviderExecForTest(t, f.req.Root, "coder")
		crash := f.req
		crash.AbandonFailed = true
		crash.CrashHook = func(stage string) error {
			if stage == "seat_settling_journal_written" {
				return errors.New("crash after Abandon journal")
			}
			return nil
		}
		if res := ReplaceSeat(crash); res.ExitCode != 6 || res.Reason != "crash_injected" {
			t.Fatalf("settling crash = %+v", res)
		}
		if res := ReplaceSeat(f.req); res.ExitCode != 0 || res.Outcome != "abandoned_failed" {
			t.Fatalf("plain Abandon resume = %+v", res)
		}
		if _, present, err := loadOptionalJournal(f.req.Root); err != nil || present {
			t.Fatalf("resumed Abandon journal: present=%v err=%v", present, err)
		}
	})

	t.Run("vanished_progressed_replacement_preserves_evidence", func(t *testing.T) {
		f := newPathBSeatFixture(t, false)
		f.onNewWindow = func(pane, _, _ string) {
			f.mu.Lock()
			delete(f.panes, pane)
			f.mu.Unlock()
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
			t.Fatalf("progressed Path B --abandon-failed = %+v, want seat_replace_progressed_evidence", res)
		}
		if res := ReplaceSeat(f.req); res.ExitCode != 6 || res.Reason != "seat_replace_unfinished" {
			t.Fatalf("progressed Path B default = %+v, want seat_replace_unfinished", res)
		}
		// Ensure journal and progressed ticket were preserved untouched!
		if _, present, err := loadOptionalJournal(f.req.Root); err != nil || !present {
			t.Fatalf("journal was unexpectedly cleared: present=%t err=%v", present, err)
		}
		preserved, err := LoadExecutionTicket(f.req.Root, "coder")
		if err != nil || preserved.State != ExecutionSpawnAttempted {
			t.Fatalf("progressed ticket modified: %+v, err=%v", preserved, err)
		}
	})
}

func TestSeatOpJournalPathBValidation(t *testing.T) {
	f := newPathBSeatFixture(t, false)
	_, _, digest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
	if err != nil {
		t.Fatal(err)
	}
	targetRev := "019c5a10-75d8-7eef-8db7-5ee77f70e999"
	seatNonce := "019c5a10-75d8-7eef-8db7-5ee77f70e888"
	j, err := newPathBSeatOpJournal(f.req, f.binding, nil, nil, seatNonce, targetRev, "tmux:v1:pane:%11", digest)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Validate(); err != nil {
		t.Fatalf("valid intent journal failed validation: %v", err)
	}

	// Mutated without CandidateBinding must fail closed.
	badMut := j
	badOp := *j.SeatOp
	badOp.Phase = SeatOpPhaseMutated
	badOp.NewResource = "tmux:v1:pane:%31"
	badMut.Phase = JournalCreated
	badMut.SeatOp = &badOp
	if err := badMut.Validate(); err == nil {
		t.Fatal("mutated SeatOp without CandidateBinding unexpectedly validated")
	}

	// Valid mutated with CandidateBinding passes validation.
	cand := buildPathBCandidateBinding(f.binding, "coder", targetRev, "%31")
	badOp.CandidateBinding = &cand
	badMut.SeatOp = &badOp
	if err := badMut.Validate(); err != nil {
		t.Fatalf("valid mutated journal failed validation: %v", err)
	}
	_ = filepath.Join(f.req.ProjectRoot)
}

// Regression (codex-lead review of 031a12e4): if a marked replacement window
// moves to another tmux session on the same server before Phase: "mutated" is
// persisted, server-wide intent inventory must preserve the intent and refuse
// with seat_leaf_moved on both preview and apply instead of rolling back.
func TestReplaceSeatPathBIntentReplacementMovedToAnotherSessionRefusesRollback(t *testing.T) {
	f := newPathBSeatFixture(t, false)
	f.onNewWindow = nil
	// Unrelated user pane in another session should not interfere with classification.
	f.panes["%99"] = &tmuxSeatView{
		session: "$2", window: "@99", pane: "%99",
		serverPID: f.holder.PID, panePID: f.siblingPID, epoch: "1",
	}

	req := f.req
	req.CrashHook = func(stage string) error {
		if stage == "seat_pathb_window_created" {
			return errors.New("interrupt before mutated journal write")
		}
		return nil
	}
	if got := ReplaceSeat(req); got.Reason != "crash_injected" || len(f.created) != 1 {
		t.Fatalf("setup = %+v, created=%v", got, f.created)
	}
	movedPane := f.created[0]
	f.mu.Lock()
	f.panes[movedPane].session = "$2"
	f.mu.Unlock()

	preview := f.req
	preview.DryRun = true
	gotPrev := ReplaceSeat(preview)
	if gotPrev.ExitCode != 6 || gotPrev.Reason != "seat_leaf_moved" || gotPrev.Outcome == "would_rollback_clean" {
		t.Fatalf("moved replacement preview = %+v, want seat_leaf_moved exit 6", gotPrev)
	}

	gotApply := ReplaceSeat(f.req)
	if gotApply.ExitCode != 6 || gotApply.Reason != "seat_leaf_moved" {
		t.Fatalf("moved replacement apply = %+v, want seat_leaf_moved exit 6", gotApply)
	}
	if _, hasJ, err := loadOptionalJournal(f.req.Root); err != nil || !hasJ {
		t.Fatalf("expected intent journal preserved when replacement moved to another session, has=%v err=%v", hasJ, err)
	}
}

// Regression (codex-lead review of faad21a6, finding 1): after new-window is
// dispatched, an unmarked replacement pane moved to another session must not
// roll back cleanly; pre-dispatch crashes still roll back cleanly even when
// unrelated user panes exist in another session.
func TestReplaceSeatPathBDispatchedUnmarkedWindowMovedToAnotherSessionRefusesRollback(t *testing.T) {
	// Pre-dispatch crash with unrelated user pane in $2 still allows clean rollback.
	fPre := newPathBSeatFixture(t, false)
	fPre.panes["%99"] = &tmuxSeatView{
		session: "$2", window: "@99", pane: "%99",
		serverPID: fPre.holder.PID, panePID: fPre.siblingPID, epoch: "1",
	}
	preReq := fPre.req
	preReq.CrashHook = func(stage string) error {
		if stage == "seat_pathb_staged" {
			return errors.New("crash before dispatch")
		}
		return nil
	}
	if got := ReplaceSeat(preReq); got.Reason != "crash_injected" {
		t.Fatalf("pre-dispatch setup = %+v", got)
	}
	prePrev := fPre.req
	prePrev.DryRun = true
	if got := ReplaceSeat(prePrev); got.ExitCode != 0 || got.Outcome != "would_rollback_clean" {
		t.Fatalf("pre-dispatch preview with unrelated $2 pane = %+v, want would_rollback_clean", got)
	}

	// Dispatched crash after new-window before markers, then moved to $2: must refuse rollback.
	f := newPathBSeatFixture(t, false)
	f.onNewWindow = nil
	req := f.req
	req.CrashHook = func(stage string) error {
		if stage == "seat_pathb_window_unmarked" {
			return errors.New("crash after new-window before markers")
		}
		return nil
	}
	if got := ReplaceSeat(req); got.Reason != "seat_replace_indeterminate" || len(f.created) != 1 {
		t.Fatalf("dispatched setup = %+v, created=%v", got, f.created)
	}
	movedPane := f.created[0]
	f.mu.Lock()
	f.panes[movedPane].session = "$2"
	f.mu.Unlock()

	preview := f.req
	preview.DryRun = true
	if got := ReplaceSeat(preview); got.ExitCode != 6 || got.Reason != "seat_replace_unfinished" {
		t.Fatalf("dispatched moved-unmarked preview = %+v, want seat_replace_unfinished exit 6", got)
	}
	if got := ReplaceSeat(f.req); got.ExitCode != 6 || got.Reason != "seat_replace_unfinished" {
		t.Fatalf("dispatched moved-unmarked apply = %+v, want seat_replace_unfinished exit 6", got)
	}
	if _, hasJ, err := loadOptionalJournal(f.req.Root); err != nil || !hasJ {
		t.Fatalf("expected dispatched intent journal preserved, has=%v err=%v", hasJ, err)
	}

	// Review finding on #3029: no command ended this state. The living pane is
	// never settled away; its refusal closes it, and the settlement then works.
	const settle = "amq launch seat replace --session collab --handle coder --abandon-failed"
	abandon := f.req
	abandon.AbandonFailed = true
	if got := ReplaceSeat(abandon); got.Reason != "seat_replace_unfinished" || !strings.Contains(seatRemedy(got), " kill-pane -t "+movedPane+" && "+settle) || !journalPresent(f.req.Root) {
		t.Fatalf("--abandon-failed with a living pane = %+v remedy=%s, want the command that closes it", got, seatRemedy(got))
	}
	delete(f.panes, movedPane)
	if got := ReplaceSeat(f.req); got.Reason != "seat_replace_unfinished" || !strings.Contains(seatRemedy(got), "run "+settle) {
		t.Fatalf("rerun without the pane = %+v remedy=%s, want --abandon-failed", got, seatRemedy(got))
	}
	abandon.CrashHook = func(stage string) error {
		if stage == "seat_settling_journal_written" {
			return errors.New("crash during the settlement")
		}
		return nil
	}
	if got := ReplaceSeat(abandon); got.Reason != "crash_injected" {
		t.Fatalf("interrupted settlement = %+v remedy=%s", got, seatRemedy(got))
	}
	if got := ReplaceSeat(f.req); got.ExitCode != 0 || got.Outcome != "abandoned_failed" || journalPresent(f.req.Root) {
		t.Fatalf("settlement = %+v remedy=%s, want abandoned_failed", got, seatRemedy(got))
	}
}

// Review finding on #3035: after the tmux session of the team or its server
// ended, the rerun and --abandon-failed refused and named each other. The pane
// ended with them. A state that does not prove the end stays a refusal.
func TestReplaceSeatPathBSettlesAfterItsSessionOrServerEnded(t *testing.T) {
	noServer := func(context.Context, ...string) (string, error) {
		return "no server running", tmuxTestExitError(1)
	}
	for name, tc := range map[string]struct {
		change  func(*testing.T, *pathBSeatFixture)
		settles bool
	}{
		"session_ended": {func(_ *testing.T, f *pathBSeatFixture) {
			clear(f.panes)
			f.panes["%99"] = &tmuxSeatView{session: "$2", window: "@99", pane: "%99", serverPID: f.holder.PID, panePID: f.siblingPID, epoch: "1"}
			f.backend.run = func(ctx context.Context, args ...string) (string, error) {
				if slices.Contains(args, "has-session") {
					return "can't find session", tmuxTestExitError(1)
				}
				return f.runTmux(ctx, args...)
			}
		}, true},
		"server_ended": {func(_ *testing.T, f *pathBSeatFixture) { f.backend.run = noServer }, true},
		"new_server_uses_the_pane_numbers": {func(_ *testing.T, f *pathBSeatFixture) {
			clear(f.panes)
			for _, pane := range []string{"%10", "%11", "%31"} {
				f.panes[pane] = &tmuxSeatView{session: "$1", window: "@1", pane: pane, serverPID: f.siblingPID, panePID: f.siblingPID, epoch: "2"}
			}
		}, true},
		"server_does_not_answer_and_its_end_is_not_proved": {func(t *testing.T, f *pathBSeatFixture) {
			f.backend.run = noServer
			inspect := inspectProcess
			t.Cleanup(func() { inspectProcess = inspect })
			inspectProcess = func(pid int) processInfo {
				info := inspect(pid)
				if pid == f.holder.PID {
					info.StartToken = "unknown"
				}
				return info
			}
		}, false},
		"pane_list_unreadable": {func(_ *testing.T, f *pathBSeatFixture) {
			f.backend.run = func(ctx context.Context, args ...string) (string, error) {
				if slices.Contains(args, "list-panes") {
					return "server exited unexpectedly", tmuxTestExitError(1)
				}
				return f.runTmux(ctx, args...)
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPathBSeatFixture(t, false)
			f.onNewWindow = nil
			crash := f.req
			crash.CrashHook = func(stage string) error {
				if stage == "seat_pathb_window_unmarked" {
					return errors.New("crash after new-window before markers")
				}
				return nil
			}
			if got := ReplaceSeat(crash); got.Reason != "seat_replace_indeterminate" || len(f.created) != 1 {
				t.Fatalf("setup = %+v, created=%v", got, f.created)
			}
			tc.change(t, f)
			abandon := f.req
			abandon.AbandonFailed = true
			if !tc.settles {
				if got := ReplaceSeat(abandon); got.ExitCode != 6 || !journalPresent(f.req.Root) {
					t.Fatalf("--abandon-failed = %+v remedy=%s, want a refusal", got, seatRemedy(got))
				}
				return
			}
			got := ReplaceSeat(f.req)
			if got.Reason != "seat_replace_unfinished" || !strings.Contains(seatRemedy(got), "has no pane; run amq launch seat replace --session collab --handle coder --abandon-failed") {
				t.Fatalf("rerun = %+v remedy=%s, want --abandon-failed", got, seatRemedy(got))
			}
			abandon.CrashHook = func(stage string) error {
				if stage == "seat_settling_journal_written" {
					return errors.New("crash during the settlement")
				}
				return nil
			}
			if got := ReplaceSeat(abandon); got.Reason != "crash_injected" {
				t.Fatalf("interrupted settlement = %+v remedy=%s", got, seatRemedy(got))
			}
			if got := ReplaceSeat(f.req); got.ExitCode != 0 || got.Outcome != "abandoned_failed" || journalPresent(f.req.Root) {
				t.Fatalf("settlement = %+v remedy=%s, want abandoned_failed", got, seatRemedy(got))
			}
		})
	}
}

// Review finding on #3035: tmux lists a pane for each session of a group
// (tmux new-session -t TEAM). The rerun named the pane of a healthy agent for
// closing, and the replacement itself was refused as moved.
func TestReplaceSeatPathBInGroupedSession(t *testing.T) {
	f := newPathBSeatFixture(t, false)
	f.look = "$2"
	if got := ReplaceSeat(f.req); got.ExitCode != 0 || got.Outcome != "replaced" {
		t.Fatalf("replacement = %+v remedy=%s, want replaced", got, seatRemedy(got))
	}

	f = newPathBSeatFixture(t, false)
	f.look, f.onNewWindow = "$2", nil
	crash := f.req
	crash.CrashHook = func(stage string) error {
		if stage == "seat_pathb_window_unmarked" {
			return errors.New("crash after new-window before markers")
		}
		return nil
	}
	if got := ReplaceSeat(crash); got.Reason != "seat_replace_indeterminate" || len(f.created) != 1 {
		t.Fatalf("setup = %+v, created=%v", got, f.created)
	}
	if got := ReplaceSeat(f.req); strings.Count(seatRemedy(got), "kill-pane -t "+f.created[0]) != 1 || strings.Contains(seatRemedy(got), "%10") {
		t.Fatalf("rerun with a living pane = %+v remedy=%s, want only the command that closes it", got, seatRemedy(got))
	}

	// Review finding on #3035: the rerun named the pane for closing while the
	// command that opened it still ran.
	lease, err := AcquireLease(f.req.Root, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := ReplaceSeat(f.req); got.Reason != "lease_unavailable" || !strings.Contains(seatRemedy(got), "wait until it ends") || strings.Contains(seatRemedy(got), "%") {
		t.Fatalf("rerun beside another command = %+v remedy=%s, want to wait", got, seatRemedy(got))
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}

	delete(f.panes, f.created[0])
	abandon := f.req
	abandon.AbandonFailed = true
	if got := ReplaceSeat(abandon); got.ExitCode != 0 || got.Outcome != "abandoned_failed" {
		t.Fatalf("settlement = %+v remedy=%s, want abandoned_failed", got, seatRemedy(got))
	}
}

// Regression (codex-lead review of faad21a6, finding 2): if the acknowledged
// replacement pane moves to another session before publication under the
// publish lease, publication must refuse with seat_leaf_moved without updating
// the ticket, conversation, or binding, and must preserve the journal.
func TestReplaceSeatPathBMovedAtPublicationRefusesAndPreservesBinding(t *testing.T) {
	f := newPathBSeatFixture(t, false)
	req := f.req
	req.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		if state == SeatReplacement {
			f.mu.Lock()
			if len(f.created) == 1 {
				f.panes[f.created[0]].session = "$2"
			}
			f.mu.Unlock()
		}
		return "wake-ok", nil
	}

	got := ReplaceSeat(req)
	f.ackWG.Wait()
	if got.ExitCode != 6 || got.Reason != "seat_leaf_moved" {
		t.Fatalf("moved at publication = %+v, want seat_leaf_moved exit 6", got)
	}
	b, err := LoadBinding(f.req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(b, f.binding) {
		t.Fatalf("binding changed after moved-at-publication refusal: got %+v, want %+v", b, f.binding)
	}
	ticket, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil {
		t.Fatal(err)
	}
	if ticket.SeatLayoutNonce != "" || ticket.SeatResource != "" {
		t.Fatalf("ticket mutated despite moved-at-publication refusal: SeatLayoutNonce=%q SeatResource=%q", ticket.SeatLayoutNonce, ticket.SeatResource)
	}
	if _, hasJ, err := loadOptionalJournal(f.req.Root); err != nil || !hasJ {
		t.Fatalf("expected journal preserved on moved-at-publication refusal, has=%v err=%v", hasJ, err)
	}
}

func TestReplaceSeatPathBModelSwapRestoresStagedPreDispatchRefusal(t *testing.T) {
	f := newPathBSeatFixture(t, false)
	path := filepath.Join(t.TempDir(), "launch.json")
	data := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","old"]}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.req.DeclarationPath, f.req.Model = path, "new-model"
	f.req.ReloadConfig = func() (ProjectConfig, error) { return ParseProjectConfig(path, data) }
	f.req.Config = mustParseProjectConfig(t, path)
	f.req.CrashHook = func(stage string) error {
		if stage == "seat_pathb_staged" {
			ticket, err := LoadExecutionTicket(f.req.Root, "coder")
			if err != nil || ticket.State != ExecutionPending || ticket.RecoveryAttempt != nil {
				t.Fatalf("staged ticket = %+v, %v", ticket, err)
			}
			return errors.New("stop before dispatch")
		}
		return nil
	}
	res := ReplaceSeat(f.req)
	if res.ExitCode != 6 || res.Reason != "crash_injected" {
		t.Fatalf("pre-dispatch staged refusal = %+v", res)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("pre-dispatch Path B declaration = %s, %v", got, err)
	}
}

func TestReplaceSeatPathBModelSwapPersistsAcrossAckAndUncertainty(t *testing.T) {
	for _, tt := range []struct {
		name       string
		keep, fail bool
	}{
		{name: "model_only"},
		{name: "keep_conversation_acknowledged", keep: true},
		{name: "uncertain_dispatch_preserved", keep: true, fail: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newPathBSeatFixture(t, false)
			f.req.Adapters[ClaudeProvider] = keepConversationTestMintTicket(t, f.req.Root, "coder")
			path := filepath.Join(t.TempDir(), "launch.json")
			data := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","old"],"resume_policy":"resume"}]}`)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			f.req.DeclarationPath, f.req.Model, f.req.KeepConversation = path, "new-model", tt.keep
			f.req.ReloadConfig = func() (ProjectConfig, error) {
				data, err := os.ReadFile(path)
				if err != nil {
					return ProjectConfig{}, err
				}
				return ParseProjectConfig(path, data)
			}
			f.req.Config = mustParseProjectConfig(t, path)
			prior, err := LoadConversation(f.req.Root, "coder")
			if err != nil {
				t.Fatal(err)
			}
			if tt.fail {
				f.onNewWindow = func(pane, _, _ string) { f.mu.Lock(); delete(f.panes, pane); f.mu.Unlock() }
			} else {
				f.onNewWindow = func(pane, handle, nonce string) {
					ticket, err := LoadExecutionTicket(f.req.Root, handle)
					if err != nil || !slices.Contains(ticket.TargetArgv, "new-model") {
						t.Errorf("model launch = %+v, %v", ticket, err)
						return
					}
					f.ackWG.Add(1)
					go func() {
						defer f.ackWG.Done()
						f.ackPathBReplacement(handle, pane, nonce)
					}()
				}
			}
			res := ReplaceSeat(f.req)
			if tt.fail {
				if res.Reason != "seat_replace_exited_unconfirmed" || !res.DeclarationReplaced || res.SeatGeneration == "" {
					t.Fatalf("uncertain model replacement = %+v", res)
				}
			} else if res.ExitCode != 0 || !res.DeclarationReplaced || res.SeatGeneration == "" {
				t.Fatalf("model replacement = %+v remedy=%s", res, seatRemedy(res))
			}
			got, _ := os.ReadFile(path)
			if !bytes.Contains(got, []byte(`"new-model"`)) || !bytes.Contains(got, []byte(`"lead"`)) {
				t.Fatalf("model declaration = %s", got)
			}
			ticket, err := LoadExecutionTicket(f.req.Root, "coder")
			if err != nil || !slices.Contains(ticket.TargetArgv, "new-model") {
				t.Fatalf("target argv = %+v, %v", ticket, err)
			}
			if tt.keep && ticket.ConversationID != prior.Identity.ID {
				t.Fatalf("conversation = %q want %q", ticket.ConversationID, prior.Identity.ID)
			}
		})
	}
}
