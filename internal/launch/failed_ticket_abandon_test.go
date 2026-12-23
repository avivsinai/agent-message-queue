//go:build darwin || linux

package launch

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Regression (post-merge audit of #2782): an acknowledged mint provider that
// fails exec must retain the existing plain-rerun and abandon-failed recovery.
func TestFailedProviderExecCanBeAbandoned(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	dir, err := closeStateDir(f.req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writeLastClose(dir, testLaunchNonce); err != nil {
		t.Fatal(err)
	}
	_ = dir.Close()
	_, _, digest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: digest}); err != nil {
		t.Fatal(err)
	}
	var nonce string
	f.onRespawn = func(pane, n string) string {
		v := f.panes[pane]
		v.generation = n
		v.dead = true
		v.deadTime = "99999"
		nonce = n
		return "dispatched"
	}
	if res := ReplaceSeat(f.req); res.ExitCode != 6 || res.Reason != "seat_replace_exited_unconfirmed" {
		t.Fatalf("initial replacement = %+v", res)
	}

	// Drive the real acknowledge and provider-exec revert transitions.
	lease, err := AcquireLease(f.req.Root, nonce)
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
	if err := RevertExecution(f.req.Root, "coder", nonce); err != nil {
		t.Fatal(err)
	}
	ticket, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil || ticket.State != ExecutionSpawnAttempted || ticket.Reason != "spawn_failed" {
		t.Fatalf("reverted ticket = %+v, %v", ticket, err)
	}
	ticket.ExecutionProcess = stoppedExecutionProcessForTest(&ticket)
	if err := writeExecutionTicketForTest(f.req.Root, ticket, true); err != nil {
		t.Fatal(err)
	}

	plain := ReplaceSeat(f.req)
	if plain.ExitCode != 6 || plain.Remedy == nil || !strings.Contains(*plain.Remedy, "--abandon-failed") {
		t.Fatalf("plain rerun does not name the recovery: %+v", plain)
	}
	retained, err := LoadExecutionTicket(f.req.Root, "coder")
	if err != nil || retained.LaunchNonce != nonce || !FailedSeatTicketAbandonable(retained, nonce) {
		t.Fatalf("plain rerun discarded failed evidence: %+v, %v", retained, err)
	}
	delete(f.panes, "%11")
	for _, dryRun := range []bool{true, false} {
		req := f.req
		req.DryRun = dryRun
		got := ReplaceSeat(req)
		if got.ExitCode != 6 || got.Reason != "seat_replace_unfinished" || journalPresent(f.req.Root) {
			t.Fatalf("plain vanished-pane rerun (dry-run %v) = %+v, journal=%v", dryRun, got, journalPresent(f.req.Root))
		}
	}
	abandon := f.req
	abandon.AbandonFailed = true
	abandon.DryRun = true
	if got := ReplaceSeat(abandon); got.ExitCode != 0 || got.Outcome != "would_abandon_failed" {
		t.Fatalf("abandon-failed after provider exec failure = %+v", got)
	}

	// Regression (post-merge audit of #2782): a plain settling replay refuses
	// progressed artifacts before closing the pane or rewriting the
	// conversation.
	f.panes["%11"] = &tmuxSeatView{
		session: "$1", window: "@1", pane: "%11", handle: "coder",
		layout: testLaunchNonce, generation: nonce, epoch: "1",
		serverPID: f.holder.PID, dead: true, deadTime: "99999",
	}
	crashReq := abandon
	crashReq.DryRun = false
	crashReq.CrashHook = func(stage string) error {
		if stage == "seat_settling_journal_written" {
			return errors.New("injected settling crash")
		}
		return nil
	}
	crashed := ReplaceSeat(crashReq)
	if crashed.ExitCode == 0 || crashed.Reason != "crash_injected" || !journalPresent(f.req.Root) {
		t.Fatalf("injected settling crash = %+v", crashed)
	}
	lease, err = AcquireLease(f.req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("coder"); err != nil {
		t.Fatal(err)
	}
	progressed, err := NewExecutionTicket(ExecutionTicketRequest{
		Handle: "coder", LaunchNonce: testLaunchNonce, Mode: AdapterModeMint,
		Provider: ClaudeProvider, ConversationID: retained.ConversationID,
		ProjectRoot: f.req.ProjectRoot, SessionRoot: f.req.Root.Base(), Cwd: f.req.ProjectRoot,
		ProviderExecutable: retained.ProviderExecutable, AMQExecutable: f.req.AMQPath,
		TargetArgv: []string{retained.ProviderExecutable}, Backend: LauncherTMux, Profile: f.binding.Profile,
		DeclaredInputs: declaredConversationInputs(nil, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(f.req.Root, lease, progressed); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	paneBefore := *f.panes["%11"]
	ticketPath := filepath.Join(f.req.Root.Base(), executionDirectory, "coder.json")
	conversationPath := filepath.Join(f.req.Root.Base(), conversationDir, "coder.json")
	ticketBefore, err := os.ReadFile(ticketPath)
	if err != nil {
		t.Fatal(err)
	}
	conversationBefore, err := os.ReadFile(conversationPath)
	if err != nil {
		t.Fatal(err)
	}
	plain = ReplaceSeat(f.req)
	if plain.ExitCode != 6 || plain.Reason != "seat_rollback_conflict" {
		t.Fatalf("progressed plain replay = %+v", plain)
	}
	if paneAfter := f.panes["%11"]; paneAfter == nil || *paneAfter != paneBefore {
		t.Fatalf("pane changed during refused replay: before=%+v after=%+v", paneBefore, paneAfter)
	}
	ticketAfter, err := os.ReadFile(ticketPath)
	if err != nil || !bytes.Equal(ticketBefore, ticketAfter) {
		t.Fatalf("ticket changed during refused replay: %v", err)
	}
	conversationAfter, err := os.ReadFile(conversationPath)
	if err != nil || !bytes.Equal(conversationBefore, conversationAfter) {
		t.Fatalf("conversation changed during refused replay: %v", err)
	}
}

// Review finding: an abandoned failed model replacement must leave its
// declaration and trust record on the same model.
func TestFailedModelReplacementAbandonKeepsDeclarationAndTrust(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	path := filepath.Join(t.TempDir(), "launch.json")
	data := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","old"]}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.req.Config = mustParseProjectConfig(t, path)
	f.req.DeclarationPath, f.req.Model = path, "new-model"
	f.req.ReloadConfig = func() (ProjectConfig, error) { return ParseProjectConfig(path, data) }
	f.onRespawn = func(pane, nonce string) string {
		v := f.panes[pane]
		v.generation, v.dead, v.deadTime = nonce, true, "99999"
		return "dispatched"
	}
	first := ReplaceSeat(f.req)
	if first.ExitCode != 6 || first.Reason != "seat_replace_exited_unconfirmed" || !first.DeclarationReplaced {
		t.Fatalf("failed model replacement = %+v", first)
	}
	failProviderExecForTest(t, f.req.Root, "coder")
	abandon := f.req
	abandon.AbandonFailed = true
	result := ReplaceSeat(abandon)
	if result.ExitCode != 0 || result.Outcome != "abandoned_failed" {
		t.Fatalf("abandoned model replacement = %+v remedy=%s", result, seatRemedy(result))
	}
	declaration, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseProjectConfig(path, declaration)
	if err != nil {
		t.Fatal(err)
	}
	agent, found := findDeclaredAgent(cfg, "coder")
	if !found || declaredModelValue(agent.Command) != "new-model" {
		t.Fatalf("abandonment changed the model declaration: %s", declaration)
	}
	if _, trusted, err := f.req.TrustStore.LoadForDigest(first.TrustDigest); err != nil || !trusted {
		t.Fatalf("declaration and trust differ after abandonment: trusted=%t err=%v", trusted, err)
	}
}

// Regression (dropping either tmux settling-resume admission call kept the
// suite green): each of the two tmux settling-resume artifact-admission calls
// is pinned independently. The dry-run row exercises only the pre-dry-run
// check; the preflight row progresses artifacts after the pre-lock check
// passes, so only the under-lock recheck can catch them.
func TestSettlingAbsentArtifactAdmissionCalls(t *testing.T) {
	for _, row := range []struct {
		name      string
		dryRun    bool
		preflight bool
	}{
		{name: "pre_dry_run_check", dryRun: true},
		{name: "under_lock_recheck", preflight: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
			dir, err := closeStateDir(f.req.Root)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := writeLastClose(dir, testLaunchNonce); err != nil {
				t.Fatal(err)
			}
			_ = dir.Close()
			_, _, digest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: digest}); err != nil {
				t.Fatal(err)
			}
			var nonce string
			f.onRespawn = func(pane, n string) string {
				v := f.panes[pane]
				v.generation, v.dead, v.deadTime = n, true, "99999"
				nonce = n
				return "dispatched"
			}
			if res := ReplaceSeat(f.req); res.ExitCode != 6 || res.Reason != "seat_replace_exited_unconfirmed" {
				t.Fatalf("initial replacement = %+v", res)
			}
			retained, err := LoadExecutionTicket(f.req.Root, "coder")
			if err != nil {
				t.Fatal(err)
			}
			// Crash after the settling journal is written.
			f.panes["%11"] = &tmuxSeatView{
				session: "$1", window: "@1", pane: "%11", handle: "coder",
				layout: testLaunchNonce, generation: nonce, epoch: "1",
				serverPID: f.holder.PID, dead: true, deadTime: "99999",
			}
			crashReq := f.req
			crashReq.AbandonFailed = true
			crashReq.CrashHook = func(stage string) error {
				if stage == "seat_settling_journal_written" {
					return errors.New("injected settling crash")
				}
				return nil
			}
			if crashed := ReplaceSeat(crashReq); crashed.ExitCode == 0 || crashed.Reason != "crash_injected" || !journalPresent(f.req.Root) {
				t.Fatalf("injected settling crash = %+v", crashed)
			}

			paneBefore := *f.panes["%11"]
			conversationPath := filepath.Join(f.req.Root.Base(), conversationDir, "coder.json")
			conversationBefore, err := os.ReadFile(conversationPath)
			if err != nil {
				t.Fatal(err)
			}

			replay := f.req // plain: no AbandonFailed, journal carries Abandon disposition.
			replay.DryRun = row.dryRun
			if row.preflight {
				// Progress artifacts under the lease, after the pre-lock check.
				replay.Preflight = func() error {
					progressed := progressedSettlingTicket(t, f.req, retained)
					data, err := json.MarshalIndent(progressed, "", "  ")
					if err != nil {
						return err
					}
					_, err = f.req.Root.WriteFileAtomic(executionDirectory, "coder.json", append(data, '\n'), 0o600)
					return err
				}
			} else {
				writeProgressedSettlingTicket(t, f.req, retained)
			}

			got := ReplaceSeat(replay)
			if got.ExitCode != 6 || got.Reason != "seat_rollback_conflict" {
				t.Fatalf("progressed replay = %+v, want seat_rollback_conflict", got)
			}
			if paneAfter := f.panes["%11"]; paneAfter == nil || *paneAfter != paneBefore {
				t.Fatalf("pane changed during refused replay")
			}
			conversationAfter, err := os.ReadFile(conversationPath)
			if err != nil || !bytes.Equal(conversationBefore, conversationAfter) {
				t.Fatalf("conversation changed during refused replay: %v", err)
			}
		})
	}
}

// progressedSettlingTicket builds a real progressed (pending, non-failed)
// ticket for the settling generation, making resume artifacts inadmissible.
func progressedSettlingTicket(t *testing.T, req SeatReplaceRequest, retained ExecutionTicket) ExecutionTicket {
	t.Helper()
	progressed, err := NewExecutionTicket(ExecutionTicketRequest{
		Handle: "coder", LaunchNonce: testLaunchNonce, Mode: AdapterModeMint,
		Provider: ClaudeProvider, ConversationID: retained.ConversationID,
		ProjectRoot: req.ProjectRoot, SessionRoot: req.Root.Base(), Cwd: req.ProjectRoot,
		ProviderExecutable: retained.ProviderExecutable, AMQExecutable: req.AMQPath,
		TargetArgv: []string{retained.ProviderExecutable}, Backend: LauncherTMux, Profile: retained.Profile,
		DeclaredInputs: declaredConversationInputs(nil, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	return progressed
}

// writeProgressedSettlingTicket persists the progressed ticket under a fresh
// lease.
func writeProgressedSettlingTicket(t *testing.T, req SeatReplaceRequest, retained ExecutionTicket) {
	t.Helper()
	progressed := progressedSettlingTicket(t, req, retained)
	lease, err := AcquireLease(req.Root, testLaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("coder"); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(req.Root, lease, progressed); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

func makePreAckCaptureFailure(t *testing.T, req SeatReplaceRequest, handle string) ExecutionTicket {
	t.Helper()
	ticket, err := LoadExecutionTicket(req.Root, handle)
	if err != nil {
		t.Fatal(err)
	}
	ticket.Mode = AdapterModeCapture
	ticket.Provider = CodexProvider
	ticket.ProviderVersion = codexCaptureMinimumVersion
	ticket.ConversationID = ""
	notify, err := codexNotifyOverride(PlanRequest{AMQExecutable: ticket.AMQExecutable, SessionRoot: ticket.SessionRoot, Handle: handle, LaunchNonce: ticket.LaunchNonce})
	if err != nil {
		t.Fatal(err)
	}
	argv, dynamic := codexIdentitySlots([]string{ticket.ProviderExecutable, "-c", notify})
	ticket.TargetArgv, ticket.DynamicArgv = argv, dynamic
	lease, err := AcquireLease(req.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(req.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if err := FailExecutionArgv(req.Root, handle, ticket.LaunchNonce, errors.New("missing Codex identity environment")); err != nil {
		t.Fatalf("FailExecutionArgv = %v", err)
	}
	failed, err := LoadExecutionTicket(req.Root, handle)
	if err != nil || failed.State != ExecutionPending || !FailedSeatTicketAbandonable(failed, ticket.LaunchNonce) {
		t.Fatalf("capture failure ticket = %+v, err=%v", failed, err)
	}
	return failed
}

func TestPreAckCaptureArgvFailureNeedsConsent(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	_, _, digest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: digest}); err != nil {
		t.Fatal(err)
	}
	f.onRespawn = func(pane, n string) string {
		v := f.panes[pane]
		v.generation, v.dead, v.deadTime = n, true, "99999"
		return "dispatched"
	}
	if res := ReplaceSeat(f.req); res.ExitCode != 6 || res.Reason != "seat_replace_exited_unconfirmed" {
		t.Fatalf("initial replacement = %+v", res)
	}
	failed := makePreAckCaptureFailure(t, f.req, "coder")
	beforeBinding, _ := LoadBinding(f.req.Root)
	beforeConv, _ := LoadConversation(f.req.Root, "coder")
	delete(f.panes, "%11")
	plain := ReplaceSeat(f.req)
	after, afterErr := LoadExecutionTicket(f.req.Root, "coder")
	afterConv, _ := LoadConversation(f.req.Root, "coder")
	afterBinding, _ := LoadBinding(f.req.Root)
	if plain.ExitCode != 6 || plain.Reason != "seat_replace_unfinished" {
		t.Errorf("plain rerun = %+v, want refusal", plain)
	}
	if after.State != ExecutionPending || !FailedSeatTicketAbandonable(after, failed.LaunchNonce) || afterErr != nil {
		t.Errorf("plain rerun discarded failure ticket: %+v, %v", after, afterErr)
	}
	if !reflect.DeepEqual(beforeConv, afterConv) || !reflect.DeepEqual(beforeBinding, afterBinding) {
		t.Errorf("plain rerun mutated conversation or binding")
	}
}

func TestPreAckCaptureArgvFailureCanBeAbandoned(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	_, _, digest, _, _, err := buildSeatReplaceFreshPlan(f.req, f.req.Config, f.req.AMQPath, testConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: digest}); err != nil {
		t.Fatal(err)
	}
	f.onRespawn = func(pane, n string) string {
		v := f.panes[pane]
		v.generation, v.dead, v.deadTime = n, true, "99999"
		return "dispatched"
	}
	if res := ReplaceSeat(f.req); res.ExitCode != 6 {
		t.Fatalf("initial replacement = %+v", res)
	}
	makePreAckCaptureFailure(t, f.req, "coder")
	abandon := f.req
	abandon.AbandonFailed = true
	abandon.DryRun = true
	got := ReplaceSeat(abandon)
	after, _ := LoadExecutionTicket(f.req.Root, "coder")
	t.Logf("abandon=%+v ticket_after=%+v", got, after)
	if got.ExitCode != 0 || got.Outcome != "would_abandon_failed" {
		t.Errorf("explicit abandonment refused for pre-ack capture failure")
	}
}

func TestPreAckCapturePathBNeedsConsent(t *testing.T) {
	f := newPathBSeatFixture(t, false)
	f.onNewWindow = func(pane, _, _ string) {
		f.panes[pane].dead = true
		f.panes[pane].deadTime = "1700000000"
	}
	if res := ReplaceSeat(f.req); res.ExitCode != 6 || res.Reason != "seat_replace_exited_unconfirmed" {
		t.Fatalf("initial path B = %+v", res)
	}
	failed := makePreAckCaptureFailure(t, f.req, "coder")
	for _, pane := range f.created {
		delete(f.panes, pane)
	}
	beforeConv, _ := LoadConversation(f.req.Root, "coder")
	beforeBinding, _ := LoadBinding(f.req.Root)
	plain := ReplaceSeat(f.req)
	after, afterErr := LoadExecutionTicket(f.req.Root, "coder")
	afterConv, _ := LoadConversation(f.req.Root, "coder")
	afterBinding, _ := LoadBinding(f.req.Root)
	if plain.ExitCode != 6 || plain.Reason != "seat_replace_unfinished" {
		t.Errorf("path B plain = %+v, want refusal", plain)
	}
	if afterErr != nil || after.State != ExecutionPending || !FailedSeatTicketAbandonable(after, failed.LaunchNonce) {
		t.Errorf("path B discarded failure ticket: %+v, %v", after, afterErr)
	}
	if !reflect.DeepEqual(beforeConv, afterConv) || !reflect.DeepEqual(beforeBinding, afterBinding) {
		t.Errorf("path B mutated conversation or binding")
	}
}

func journalPresent(root *fsq.DeliveryRoot) bool {
	_, present, err := loadOptionalJournal(root)
	return err == nil && present
}

// stoppedExecutionProcessForTest models the wrapper exiting after its test-side
// acknowledgement while retaining the rest of its recorded process identity.
func stoppedExecutionProcessForTest(ticket *ExecutionTicket) *HolderIdentity {
	if ticket.ExecutionProcess == nil {
		return nil
	}
	stopped := *ticket.ExecutionProcess
	stopped.ProcessStart = "test-wrapper-exited"
	return &stopped
}

func writeExecutionTicketForTest(root *fsq.DeliveryRoot, ticket ExecutionTicket, preserveProgress bool) error {
	lease, err := AcquireLease(root, ticket.LaunchNonce)
	if err != nil {
		return err
	}
	if err := lease.LockHandles(ticket.Handle); err != nil {
		_ = lease.Release()
		return err
	}
	if err := writeExecutionTicket(root, lease, ticket, preserveProgress); err != nil {
		_ = lease.Release()
		return err
	}
	return lease.Release()
}

func failProviderExecForTest(t *testing.T, root *fsq.DeliveryRoot, handle string, seatNonce ...string) {
	t.Helper()
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil || ticket.State != ExecutionPending && ticket.State != ExecutionAcknowledged {
		t.Fatalf("execution ticket = %+v, %v", ticket, err)
	}
	lease, err := AcquireLease(root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	if ticket.State == ExecutionPending {
		if _, err := CompareAndSwapExecutionTicket(root, lease, handle, ExecutionPending, ExecutionSpawnAttempted, "spawn_attempted"); err != nil {
			t.Fatal(err)
		}
		if _, err := acknowledgeProviderExec(root, lease, handle); err != nil {
			t.Fatal(err)
		}
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if err := RevertExecution(root, handle, ticket.LaunchNonce); err != nil {
		t.Fatal(err)
	}
	ticket, err = LoadExecutionTicket(root, handle)
	if err != nil {
		t.Fatal(err)
	}
	ticket.ExecutionProcess = stoppedExecutionProcessForTest(&ticket)
	if err := writeExecutionTicketForTest(root, ticket, true); err != nil {
		t.Fatal(err)
	}
	if len(seatNonce) > 0 && ticket.LaunchNonce != seatNonce[0] {
		lease, err := AcquireLease(root, seatNonce[0])
		if err != nil {
			t.Fatal(err)
		}
		if err := lease.LockHandles(handle); err != nil {
			t.Fatal(err)
		}
		ticket, err = LoadExecutionTicket(root, handle)
		if err != nil {
			t.Fatal(err)
		}
		ticket.LaunchNonce = seatNonce[0]
		if err := WriteExecutionTicket(root, lease, ticket); err != nil {
			t.Fatal(err)
		}
		conv, err := LoadConversation(root, handle)
		if err != nil {
			t.Fatal(err)
		}
		conv.LaunchNonce = seatNonce[0]
		if err := WriteConversation(root, lease, conv); err != nil {
			t.Fatal(err)
		}
		if err := lease.Release(); err != nil {
			t.Fatal(err)
		}
	}
}
