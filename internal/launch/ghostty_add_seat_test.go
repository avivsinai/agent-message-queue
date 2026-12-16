package launch

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestGhosttyAddRevisionBindsBaselineAndAttempt(t *testing.T) {
	created := time.Date(2026, 12, 16, 20, 0, 0, 0, time.UTC)
	first := ghosttyAddRevision("sha256:plan", "baseline-a", created)
	if first != ghosttyAddRevision("sha256:plan", "baseline-a", created) {
		t.Fatal("same add journal changed revision")
	}
	if first == ghosttyAddRevision("sha256:plan", "baseline-b", created) || first == ghosttyAddRevision("sha256:plan", "baseline-a", created.Add(time.Second)) {
		t.Fatal("baseline or add attempt did not change revision")
	}
}

func TestGhosttyReconcileAddsDeclaredSeat(t *testing.T) {
	_, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
	writeGhosttyMissingSeatBinding(t, request, binding)
	if err := fsq.EnsureAgentDirs(request.Root.Base(), "demo-2"); err != nil {
		t.Fatal(err)
	}
	request.Config.Agents = []ProjectAgentConfig{
		{Handle: "claude", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled},
		{Handle: "codex", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled},
		{Handle: "demo-2", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled},
	}
	request.OnLive = map[string]string{"claude": OnLiveKeep, "codex": OnLiveKeep, "demo-2": OnLiveKeep}
	request.CallerContext = map[string]string{"amq_operation": "seat-add"}
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeCreated {
		t.Fatalf("Ghostty add Reconcile = %+v, %v", result, err)
	}
	updated, err := LoadBinding(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.Resources.Resources) != len(binding.Resources.Resources)+1 || updated.LaunchNonce != binding.LaunchNonce || updated.Revision == "" {
		t.Fatalf("updated binding = %+v", updated)
	}
	if _, err := LoadJournal(request.Root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("add journal remains: %v", err)
	}
	splits := 0
	for _, call := range fake.ops() {
		if call[0] == "split" {
			splits++
		}
	}
	if splits != 2 {
		t.Fatalf("initial layout plus add splits = %d, want 2", splits)
	}
}

func TestGhosttyReconcileAddRetryDoesNotRedispatchUnacknowledgedSplit(t *testing.T) {
	_, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
	writeGhosttyMissingSeatBinding(t, request, binding)
	if err := fsq.EnsureAgentDirs(request.Root.Base(), "demo-2"); err != nil {
		t.Fatal(err)
	}
	request.Config.Agents = []ProjectAgentConfig{
		{Handle: "claude", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled},
		{Handle: "codex", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled},
		{Handle: "demo-2", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled},
	}
	request.OnLive = map[string]string{"claude": OnLiveKeep, "codex": OnLiveKeep, "demo-2": OnLiveKeep}
	request.CallerContext = map[string]string{"amq_operation": "seat-add"}
	request.CrashHook = func(stage string) error {
		if stage == "add_candidate_written" {
			return errors.New("injected crash after split")
		}
		return nil
	}
	first, err := Reconcile(request)
	if err != nil || first.AggregateCode != 6 {
		t.Fatalf("add did not stop at the split crash point: %+v, %v", first, err)
	}
	request.CrashHook = nil
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 6 {
		t.Fatalf("ambiguous split retry = %+v, %v", result, err)
	}
	splits, inputs := 0, 0
	for _, call := range fake.ops() {
		if call[0] == "split" {
			splits++
		}
		if call[0] == "input-text" && len(call) > 2 && strings.Contains(call[2], "demo-2") {
			inputs++
		}
	}
	if splits != 2 || inputs != 0 {
		t.Fatalf("retry splits=%d new-seat inputs=%d", splits, inputs)
	}
}

func TestGhosttyAddDeclaredSeatSplitsOnceAndAppendsResource(t *testing.T) {
	backend, fake := newFakeGhosttyBackend(t)
	project := t.TempDir()
	root := tmuxTestRoot(t, "claude", "codex", "demo-2")
	fakeAMQ := writeGhosttySleepAMQ(t)
	const oldNonce = "019c5a10-75d8-7eef-8db7-5ee77f70e7a5"
	created, err := backend.Create(CreateRequest{ProjectRoot: project, Session: "demo", Plan: ghosttyTestPlan(project, oldNonce), AMQPath: fakeAMQ, Root: root})
	if err != nil {
		t.Fatal(err)
	}
	before := fake.ops()
	const newNonce = "019c5a10-75d8-7eef-8db7-5ee77f70e7b5"
	agent := AgentPlan{Handle: "demo-2", Argv: []string{"/bin/sleep", "60"}, Cwd: project, AdapterMode: AdapterModeMint, ResumePolicy: ResumeFresh, LaunchNonce: newNonce, ConversationID: "019c5a10-75d8-7eef-8db7-5ee77f70e7b6"}
	backend.verifyAdd = func(_ *fsq.DeliveryRoot, ticket ExecutionTicket) error {
		if ticket.Handle != agent.Handle || ticket.State != ExecutionPending {
			t.Fatalf("verify ticket = %+v", ticket)
		}
		return nil
	}
	var candidate BindingRecord
	joined, err := backend.Create(CreateRequest{ProjectRoot: project, Session: "demo", Plan: Plan{Version: PlanVersion, Agents: []AgentPlan{agent}}, AMQPath: fakeAMQ, Root: root,
		JoinBinding: &created.Binding, JoinRevision: newNonce, PersistCandidate: func(binding BindingRecord) error { candidate = binding; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if joined.Binding.LaunchNonce != oldNonce || joined.Binding.Revision != newNonce || len(joined.Binding.Resources.Resources) != len(created.Binding.Resources.Resources)+1 {
		t.Fatalf("joined binding = %+v", joined.Binding)
	}
	added := joined.Binding.Resources.Resources[len(joined.Binding.Resources.Resources)-1]
	if added.Agent != agent.Handle || !strings.HasPrefix(added.OpaqueID, ghosttyTerminalPrefix) {
		t.Fatalf("added resource = %+v", added)
	}
	if candidate.Revision != newNonce {
		t.Fatalf("candidate=%+v", candidate)
	}
	after := fake.ops()
	splits, inputs, enters := 0, 0, 0
	for _, call := range after[len(before):] {
		switch call[0] {
		case "split":
			splits++
		case "input-text":
			inputs++
		case "send-key-enter":
			enters++
		}
		if (call[0] == "input-text" || call[0] == "send-key-enter") && !slices.Contains(call, strings.TrimPrefix(added.OpaqueID, ghosttyTerminalPrefix)) {
			t.Fatalf("dispatch touched a sibling: %v", call)
		}
	}
	if splits != 1 || inputs != 1 || enters != 1 {
		t.Fatalf("splits=%d inputs=%d enters=%d calls=%v", splits, inputs, enters, after[len(before):])
	}
}
