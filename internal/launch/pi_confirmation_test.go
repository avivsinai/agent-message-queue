package launch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

func TestRenamedPiResumesOnlyTheSessionReportedByItsProcess(t *testing.T) {
	for _, tc := range []struct {
		name     string
		pid      int
		reported string
		ready    bool
	}{
		{"matching", os.Getpid(), "requested", true},
		{"different session", os.Getpid(), "other-session", false},
		{"no heartbeat", 0, "", false},
		{"unrelated process", os.Getppid(), "requested", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := reconcileFixture(t, &reconcileBackend{name: "managed", inspect: InspectAbsent})
			const name = "work-agent"
			dir := t.TempDir()
			t.Setenv("HOME", dir)
			if err := os.Mkdir(filepath.Join(dir, ".amq"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ".amq", "harnesses.json"), []byte(`{"aliases":{"work-agent":"pi"}}`), 0600); err != nil {
				t.Fatal(err)
			}
			exe := filepath.Join(dir, name)
			if err := os.WriteFile(exe, []byte("exit 1"), 0700); err != nil {
				t.Fatal(err)
			}
			const handle = "builder"
			if err := fsq.EnsureAgentDirs(req.Root.Base(), handle); err != nil {
				t.Fatal(err)
			}
			req.Config.Agents = []ProjectAgentConfig{{Handle: handle, Adapter: exe, Command: []string{exe}, ResumePolicy: ResumeEnabled}}
			req.Adapters = map[string]HarnessAdapter{exe: NewPiAdapter(exe)}
			first, err := Reconcile(req)
			if err != nil || first.AggregateCode != 0 || first.Plan == nil {
				t.Fatalf("first launch: %+v %v", first, err)
			}
			id := first.Plan.Agents[0].ConversationID
			ticket := dispatchTestPi(t, req, handle)
			pending, err := LoadConversation(req.Root, handle)
			if err != nil || pending.State != CapturePending || pending.PiSession == nil || pending.PiSession.Requested != id || ticket.ProviderProcess == nil {
				t.Fatalf("dispatched conversation %+v, %v", pending, err)
			}
			blocked, err := Reconcile(req)
			if err != nil || blocked.AggregateCode != 6 || !strings.Contains(blocked.Agents[0].Reason, "none reported") {
				t.Fatalf("unconfirmed relaunch %+v: %v", blocked, err)
			}
			at := pending.PiSession.DispatchedAt.Add(time.Millisecond)
			reported := tc.reported
			if reported == "requested" {
				reported = id
			}
			done, err := ConfirmPiSession(req.Root, handle, ticket.LaunchNonce, *ticket.ProviderProcess, harness.PiSessionReport{PID: tc.pid, SessionID: reported, At: at}, at.Add(PiConfirmationWindow))
			if err != nil || !done {
				t.Fatalf("confirm %v: %v", done, err)
			}
			record, err := LoadConversation(req.Root, handle)
			if err != nil {
				t.Fatal(err)
			}
			next, err := Reconcile(req)
			if err != nil {
				t.Fatal(err)
			}
			if tc.ready {
				if record.State != CaptureReady || record.Identity.ID != id || next.AggregateCode != 0 || next.Agents[0].ConversationDisposition != DispositionResumed || next.Plan.Agents[0].ConversationID != id {
					t.Fatalf("resume %+v: %+v", record, next)
				}
				checkConfirmedPiResume(t, req, handle, id)
			} else {
				want := "none reported"
				if tc.reported == "other-session" {
					want = tc.reported
				}
				if record.State != CaptureStale || next.AggregateCode != 6 || !strings.Contains(next.Agents[0].Reason, want) || !strings.Contains(next.Agents[0].Reason, id) {
					t.Fatalf("refusal %+v: %+v", record, next)
				}
			}
		})
	}
}

func checkConfirmedPiResume(t *testing.T, req ReconcileRequest, handle, id string) {
	t.Helper()
	before, err := LoadConversation(req.Root, handle)
	if err != nil {
		t.Fatal(err)
	}
	ticket := dispatchTestPi(t, req, handle)
	after, err := LoadConversation(req.Root, handle)
	if err != nil || after.State != CaptureReady || after.LaunchNonce != before.LaunchNonce || after.Identity != before.Identity {
		t.Fatalf("resume demoted confirmed Pi conversation: %+v, %v", after, err)
	}
	at := time.Now().UTC()
	_, err = ConfirmPiSession(req.Root, handle, ticket.LaunchNonce, *ticket.ProviderProcess, harness.PiSessionReport{}, at.Add(PiConfirmationWindow))
	if err != nil {
		t.Fatal(err)
	}
	after, err = LoadConversation(req.Root, handle)
	if err != nil || after.State != CaptureReady {
		t.Fatalf("missing report on resume: %+v, %v", after, err)
	}
	next, err := Reconcile(req)
	if err != nil || next.AggregateCode != 0 {
		t.Fatalf("resume after absent report: %+v, %v", next, err)
	}
	ticket = dispatchTestPi(t, req, handle)
	at = time.Now().UTC()
	_, err = ConfirmPiSession(req.Root, handle, ticket.LaunchNonce, *ticket.ProviderProcess, harness.PiSessionReport{PID: os.Getpid(), SessionID: "other-session", At: at}, at)
	if err != nil {
		t.Fatal(err)
	}
	after, err = LoadConversation(req.Root, handle)
	if err != nil || after.State != CaptureStale || after.PiSession == nil || after.PiSession.Requested != id || after.PiSession.Reported != "other-session" {
		t.Fatalf("contradiction after confirmed resume: %+v, %v", after, err)
	}
}

func dispatchTestPi(t *testing.T, req ReconcileRequest, handle string) ExecutionTicket {
	t.Helper()
	ticket, err := LoadExecutionTicket(req.Root, handle)
	if err != nil {
		t.Fatal(err)
	}
	ticket, err = PrepareExecution(req.Root, handle, ticket.LaunchNonce, ExecutionEnvelope{
		Cwd: ticket.Cwd, AMQExecutable: ticket.AMQExecutable, ProviderExecutable: ticket.ProviderExecutable,
		TargetArgv: ticket.TargetArgv, Environment: []string{sessionguard.PiSessionEnv + "=" + ticket.ConversationID}, Execution: ticket.Execution,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}
