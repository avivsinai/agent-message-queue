package launch

import (
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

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
	var deltas []JoinDelta
	joined, err := backend.Create(CreateRequest{ProjectRoot: project, Session: "demo", Plan: Plan{Version: PlanVersion, Agents: []AgentPlan{agent}}, AMQPath: fakeAMQ, Root: root,
		JoinBinding: &created.Binding, PersistCandidate: func(binding BindingRecord) error { candidate = binding; return nil },
		JoinProgress: func(delta JoinDelta) error { deltas = append(deltas, delta); return nil }})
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
	if len(deltas) != 1 || deltas[0].Handle != agent.Handle || candidate.Revision != newNonce {
		t.Fatalf("deltas=%+v candidate=%+v", deltas, candidate)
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
