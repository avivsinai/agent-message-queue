package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
)

func writeTeamStartupTicket(t *testing.T, root, handle string, state internallaunch.ExecutionState, exited bool) string {
	t.Helper()
	project := t.TempDir()
	if err := writeTeamStartupTicketRecord(project, root, handle, state, exited); err != nil {
		t.Fatal(err)
	}
	return project
}

func writeTeamStartupTicketRecord(project, root, handle string, state internallaunch.ExecutionState, exited bool) error {
	return writeTeamStartupTicketRecordProcess(project, root, handle, state, exited, true)
}

func writeTeamStartupTicketRecordProcess(project, root, handle string, state internallaunch.ExecutionState, exited, recordProcess bool) (returnErr error) {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	reason := ""
	if state == internallaunch.ExecutionAcknowledged {
		reason = "acknowledged"
	}
	ticket, err := internallaunch.NewExecutionTicket(internallaunch.ExecutionTicketRequest{
		Handle: handle, LaunchNonce: "018f1f29-7b58-7cc3-98f1-9a74b7d01733", Mode: internallaunch.AdapterModeMint,
		Provider: internallaunch.ClaudeProvider, ProjectRoot: project, SessionRoot: root, Cwd: project,
		ProviderExecutable: executable, AMQExecutable: executable, TargetArgv: []string{"claude"}, State: state, Reason: reason,
	})
	if err != nil {
		return err
	}
	holder, err := internallaunch.HolderOf(os.Getpid())
	if err != nil {
		return err
	}
	if exited {
		holder.PID = 1
	}
	if recordProcess {
		ticket.ExecutionProcess = &holder
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return err
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return err
	}
	defer func() { _ = deliveryRoot.Close() }()
	lease, err := internallaunch.AcquireDeclarationLease(deliveryRoot, ticket.LaunchNonce)
	if err != nil {
		return err
	}
	defer func() {
		if err := lease.Release(); returnErr == nil {
			returnErr = err
		}
	}()
	if err := lease.LockHandles(handle); err != nil {
		return err
	}
	return internallaunch.WriteExecutionTicket(deliveryRoot, lease, ticket)
}

func teamStartupPlan(t *testing.T, handles ...string) teamCreatePlan {
	t.Helper()
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	plan := teamCreatePlan{SessionRoot: root, SessionRootID: identity}
	plan.Request.Name = "alpha"
	for _, handle := range handles {
		plan.Fleet.Agents = append(plan.Fleet.Agents, internallaunch.ProjectAgentConfig{Handle: handle})
	}
	return plan
}

func TestProbeTeamStartup(t *testing.T) {
	t.Run("all seats ready", func(t *testing.T) {
		plan := teamStartupPlan(t, "alpha-lead", "alpha-1")
		for _, agent := range plan.Fleet.Agents {
			writeTeamStartupTicket(t, plan.SessionRoot, agent.Handle, internallaunch.ExecutionAcknowledged, false)
		}
		report := probeTeamStartup(t.Context(), board.Env{}, plan, func(context.Context, board.Env, string, []string, io.Reader) ([]byte, error) {
			return []byte(`{}`), nil
		})
		if report.state != teamSeatReady {
			t.Fatalf("report = %+v", report)
		}
	})
	t.Run("wake read error stays starting", func(t *testing.T) {
		plan := teamStartupPlan(t, "alpha-lead")
		writeTeamStartupTicket(t, plan.SessionRoot, "alpha-lead", internallaunch.ExecutionAcknowledged, false)
		report := probeTeamStartup(t.Context(), board.Env{}, plan, func(context.Context, board.Env, string, []string, io.Reader) ([]byte, error) {
			return nil, errors.New("read failed")
		})
		if report.state != teamSeatStarting || !strings.Contains(report.reason, "unavailable") {
			t.Fatalf("report = %+v", report)
		}
	})
	t.Run("provider pending after apply does not block", func(t *testing.T) {
		plan := teamStartupPlan(t, "alpha-lead")
		writeTeamStartupTicket(t, plan.SessionRoot, "alpha-lead", internallaunch.ExecutionPending, false)
		report := probeTeamStartup(t.Context(), board.Env{}, plan, func(context.Context, board.Env, string, []string, io.Reader) ([]byte, error) {
			return []byte(`{}`), nil
		})
		if report.state != teamSeatReady {
			t.Fatalf("report = %+v", report)
		}
	})
	t.Run("missing ticket fails", func(t *testing.T) {
		plan := teamStartupPlan(t, "alpha-lead")
		report := probeTeamStartup(t.Context(), board.Env{}, plan, nil)
		if report.state != teamSeatExited || !strings.Contains(report.reason, "no launch record") || !strings.Contains(report.reason, "amq launch seat replace --session alpha --handle alpha-lead") {
			t.Fatalf("report = %+v", report)
		}
	})
	t.Run("exited seat reports exit", func(t *testing.T) {
		plan := teamStartupPlan(t, "alpha-lead")
		writeTeamStartupTicket(t, plan.SessionRoot, "alpha-lead", internallaunch.ExecutionAcknowledged, true)
		report := probeTeamStartup(t.Context(), board.Env{}, plan, nil)
		if report.state != teamSeatExited || !strings.Contains(report.reason, "alpha-lead exited during startup") || !strings.Contains(report.reason, "amq launch seat replace --session alpha --handle alpha-lead") {
			t.Fatalf("report = %+v", report)
		}
	})
	for _, test := range []struct {
		name, harness, kind string
		state               teamStartupState
	}{
		{name: "Claude trust pending", harness: "claude", state: teamSeatTrustWait},
		{name: "Claude native startup does not block", harness: "claude", kind: "native", state: teamSeatReady},
		{name: "Codex hold does not block", harness: "codex", state: teamSeatReady},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan := teamStartupPlan(t, "alpha-lead")
			writeTeamStartupTicket(t, plan.SessionRoot, "alpha-lead", internallaunch.ExecutionAcknowledged, false)
			hold := `{"startup_hold":{"harness":` + strconv.Quote(test.harness) + `,"kind":` + strconv.Quote(test.kind) + `}}`
			report := probeTeamStartup(t.Context(), board.Env{}, plan, func(context.Context, board.Env, string, []string, io.Reader) ([]byte, error) {
				return []byte(hold), nil
			})
			if report.state != test.state {
				t.Fatalf("report = %+v, want state %v", report, test.state)
			}
		})
	}
}

func TestProbeTeamStartupProductionWakeJSON(t *testing.T) {
	buildAMQTestBinary()
	for _, test := range []struct {
		name, harness, kind string
		state               teamStartupState
	}{
		{name: "Claude trust pending", harness: "claude", state: teamSeatTrustWait},
		{name: "Codex hold completes", harness: "codex", state: teamSeatReady},
	} {
		t.Run(test.name, func(t *testing.T) {
			clearBoardOwnerIdentity(t)
			t.Setenv("HOME", t.TempDir())
			root := t.TempDir()
			initCmd := exec.Command(amqTestExe, "init", "--root", root, "--agents", "alpha-lead")
			initCmd.Dir = t.TempDir()
			if raw, err := initCmd.CombinedOutput(); err != nil {
				t.Fatalf("amq init: %v: %s", err, raw)
			}
			identity, err := fsq.StableTreeIdentity(root)
			if err != nil {
				t.Fatal(err)
			}
			plan := teamCreatePlan{SessionRoot: root, SessionRootID: identity}
			plan.Request.Name = "alpha"
			plan.Fleet.Agents = []internallaunch.ProjectAgentConfig{{Handle: "alpha-lead"}}
			writeTeamStartupTicket(t, root, "alpha-lead", internallaunch.ExecutionAcknowledged, false)
			marker, err := json.Marshal(map[string]any{"schema": 1, "event": "Startup", "harness": test.harness, "kind": test.kind, "cwd": t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(fsq.AgentBase(root, "alpha-lead"), dialogguard.FileName), marker, 0o600); err != nil {
				t.Fatal(err)
			}
			checkCmd := exec.Command(amqTestExe, "wake", "check", "--root", root, "--me", "alpha-lead", "--json", "--json-schema", "2")
			checkCmd.Dir = t.TempDir()
			raw, err := checkCmd.Output()
			if err != nil {
				t.Fatalf("amq wake check: %v: %s", err, raw)
			}
			var wire struct {
				StartupHold *struct{ Kind *string } `json:"startup_hold"`
			}
			if err := json.Unmarshal(raw, &wire); err != nil || wire.StartupHold == nil || wire.StartupHold.Kind == nil || *wire.StartupHold.Kind != test.kind {
				t.Fatalf("production startup hold = %+v, err=%v, raw=%s", wire.StartupHold, err, raw)
			}
			report := probeTeamStartup(t.Context(), board.Env{}, plan, func(context.Context, board.Env, string, []string, io.Reader) ([]byte, error) {
				return raw, nil
			})
			if report.state != test.state {
				t.Fatalf("report = %+v, want state %v, raw=%s", report, test.state, raw)
			}
		})
	}
}

func TestTeamRequestStartupNoticeAndCompletion(t *testing.T) {
	f := newTeamRequestAnswerFixture(t)
	want := "Claude seat alpha-lead waits at its folder trust prompt. Answer that prompt in the seat's terminal."
	f.ops.startup = func(context.Context, board.Env, teamCreatePlan, ownerCommandFunc) teamStartupReport {
		return teamStartupReport{state: teamSeatTrustWait, reason: want}
	}
	result := f.submit(f.sign(t))
	if result.OK || result.Outcome != "starting" || result.Reason != want {
		t.Fatalf("trust result = %+v", result)
	}
	saved, found, err := f.store.ReadOwnerAction(f.answer.ActionID)
	if err != nil || !found || saved.Terminal || saved.State != teamStarting || saved.TeamRequest.StartupNoticeID == "" || saved.TeamRequest.NoticeID != "" {
		t.Fatalf("saved trust state = %+v, %t, %v", saved, found, err)
	}
	if body, err := os.ReadFile(filepath.Join(f.evidence, "notice-body-1")); err != nil || string(body) != want+"\n" {
		t.Fatalf("trust notice body = %q, %v", body, err)
	}
	f.q.Option = board.TeamRequestCheckAgain
	result = f.submit(f.sign(t))
	if result.Outcome != "starting" {
		t.Fatalf("repeated trust result = %+v", result)
	}
	if count, err := os.ReadFile(filepath.Join(f.evidence, "notice-count")); err != nil || string(count) != "1" {
		t.Fatalf("repeated trust notice count = %q, %v", count, err)
	}
	f.ops.startup = readyTeamStartup
	result = f.submit(f.sign(t))
	if !result.OK || result.Outcome != "created" {
		t.Fatalf("ready result = %+v", result)
	}
	saved, _, _ = f.store.ReadOwnerAction(f.answer.ActionID)
	if saved.State != teamComplete || saved.TeamRequest.NoticeID == "" {
		t.Fatalf("completed request = %+v", saved)
	}
	if count, err := os.ReadFile(filepath.Join(f.evidence, "notice-count")); err != nil || string(count) != "2" {
		t.Fatalf("final notice count = %q, %v", count, err)
	}
	if count, err := os.ReadFile(filepath.Join(f.evidence, "send-count")); err != nil || string(count) != "1" {
		t.Fatalf("mission resend count = %q, %v", count, err)
	}
}

func newTeamStartupOutcomeFixture(t *testing.T) (teamRequestAnswerFixture, board.OwnerActionRecord, teamCreatePlan) {
	t.Helper()
	f := newTeamRequestAnswerFixture(t)
	plan, err := decodeTeamCreatePlan(f.record.Payload, f.request, f.store)
	if err != nil {
		t.Fatal(err)
	}
	plan, _, err = createTeamSession(t.Context(), f.store, f.env, plan, f.ops)
	if err != nil {
		t.Fatal(err)
	}
	plan.SubjectDigest = "sha256:" + strings.Repeat("4", 64)
	plan.LaunchGeneration = "generation-1"
	plan.Mission = board.AnswerResult{ActionID: f.answer.ActionID, Session: f.request.Name, ID: "message-one", Thread: "p2p/alpha-lead__user", Recipient: "alpha-lead"}
	payload, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.CommitOwnerAction(f.answer, board.OwnerActionPending, teamMissionSent, plan.Mission, payload, false); err != nil {
		t.Fatal(err)
	}
	record, found, err := f.store.ReadOwnerAction(f.answer.ActionID)
	if err != nil || !found {
		t.Fatalf("read Mission fixture: %t, %v", found, err)
	}
	return f, record, plan
}

func TestTeamRequestStartupWaitsForProcess(t *testing.T) {
	// Review finding: a pending launch ticket without a process must not complete a team request.
	f, record, plan := newTeamStartupOutcomeFixture(t)
	f.ops.startup = nil
	f.ops.exec = func(context.Context, board.Env, string, []string, io.Reader) ([]byte, error) {
		return []byte(`{}`), nil
	}
	if err := writeTeamStartupTicketRecordProcess(plan.Repository.ProjectRoot, plan.SessionRoot, "alpha-lead", internallaunch.ExecutionPending, false, false); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(plan.SessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(plan.SessionRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := internallaunch.LoadExecutionTicket(root, "alpha-lead")
	_ = root.Close()
	if err != nil {
		t.Fatal(err)
	}
	if process, _ := ticket.SeatProcessState(); process != internallaunch.LeaseMissing {
		t.Fatalf("process state = %q, want %q", process, internallaunch.LeaseMissing)
	}
	if report := probeTeamStartup(t.Context(), f.env, plan, f.ops.exec); report.state == teamSeatReady {
		t.Fatalf("probe completed without process evidence: %+v", report)
	}
	result := runTeamMission(t.Context(), f.store, f.env, record, f.answer, plan, f.ops)
	if result.OK || result.Outcome != "starting" {
		t.Fatalf("missing process result = %+v", result)
	}
	saved, found, err := f.store.ReadOwnerAction(f.answer.ActionID)
	if err != nil || !found {
		t.Fatalf("read starting request: found=%t err=%v", found, err)
	}
	if saved.Terminal || saved.State != teamStarting {
		t.Fatalf("missing process request state = %+v", saved)
	}
	view, err := f.store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model := view.ProjectFresh(board.DefaultConfig(), f.env.Now(), "test", f.store.Freshness())
	if err := view.FillModel(t.Context(), &model, true); err != nil {
		t.Fatal(err)
	}
	const replaceCommand = "amq launch seat replace --session alpha --handle alpha-lead"
	if len(model.Inbox.Items) != 1 || !strings.Contains(model.Inbox.Items[0].Summary, replaceCommand) {
		t.Fatalf("starting card lacks seat replacement command: %+v", model.Inbox.Items)
	}

	if err := writeTeamStartupTicketRecord(plan.Repository.ProjectRoot, plan.SessionRoot, "alpha-lead", internallaunch.ExecutionAcknowledged, false); err != nil {
		t.Fatal(err)
	}
	plan, err = decodeTeamCreatePlan(saved.Payload, f.request, f.store)
	if err != nil {
		t.Fatal(err)
	}
	result = runTeamMission(t.Context(), f.store, f.env, saved, f.answer, plan, f.ops)
	if !result.OK || result.Outcome != "done" {
		t.Fatalf("started process result = %+v", result)
	}
	saved, found, err = f.store.ReadOwnerAction(f.answer.ActionID)
	if err != nil || !found {
		t.Fatalf("read completed request: found=%t err=%v", found, err)
	}
	if !saved.Terminal || saved.State != teamComplete {
		t.Fatalf("started process request state = %+v", saved)
	}
}

func TestTeamRequestStartupOutcomes(t *testing.T) {
	for _, test := range []struct {
		name, outcome, reason string
		state                 teamStartupState
	}{
		{name: "read error", outcome: "starting", reason: "probe read failed", state: teamSeatStarting},
		{name: "exit", outcome: "start_failed", reason: "Seat alpha-lead exited during startup. Replace it with amq launch seat replace --session alpha --handle alpha-lead.", state: teamSeatExited},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, record, plan := newTeamStartupOutcomeFixture(t)
			calls := 0
			f.ops.startup = func(context.Context, board.Env, teamCreatePlan, ownerCommandFunc) teamStartupReport {
				calls++
				return teamStartupReport{state: test.state, reason: test.reason}
			}
			ctx := t.Context()
			if test.state == teamSeatStarting {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 1100*time.Millisecond)
				defer cancel()
			}
			result := runTeamMission(ctx, f.store, f.env, record, f.answer, plan, f.ops)
			if result.OK || result.Outcome != test.outcome || !strings.Contains(result.Reason, test.reason) || calls != 1 {
				t.Fatalf("result = %+v, probe calls = %d", result, calls)
			}
			saved, found, err := f.store.ReadOwnerAction(f.answer.ActionID)
			if err != nil || !found {
				t.Fatalf("saved state = %+v, %t, %v", saved, found, err)
			}
			if test.state == teamSeatStarting {
				if saved.Terminal || saved.State != teamStarting || !strings.Contains(result.Reason, "Check again") {
					t.Fatalf("starting state = %+v, result=%+v", saved, result)
				}
				return
			}
			if !saved.Terminal || saved.State != teamRefused {
				t.Fatalf("failed state = %+v", saved)
			}
			result = finishTeamRequestResult(t.Context(), f.store, f.env, f.answer, result)
			if count, err := os.ReadFile(filepath.Join(f.evidence, "notice-count")); err != nil || string(count) != "1" {
				t.Fatalf("failure notice count = %q, %v", count, err)
			}
			if body, err := os.ReadFile(filepath.Join(f.evidence, "notice-body-1")); err != nil || !strings.Contains(string(body), test.reason) {
				t.Fatalf("failure notice body = %q, %v", body, err)
			}
		})
	}
}

func TestTeamStartupDirectRetryCommand(t *testing.T) {
	f, record, plan := newTeamStartupOutcomeFixture(t)
	record.TeamRequest = nil
	f.ops.startup = func(context.Context, board.Env, teamCreatePlan, ownerCommandFunc) teamStartupReport {
		return teamStartupReport{state: teamSeatStarting, reason: "still starting"}
	}
	result := runTeamMission(t.Context(), f.store, f.env, record, f.answer, plan, f.ops)
	want := "amq team new --action-id " + f.answer.ActionID
	if !strings.Contains(result.Reason, want) || strings.Contains(result.Reason, "Check again") {
		t.Fatalf("direct retry reason = %q", result.Reason)
	}
}
