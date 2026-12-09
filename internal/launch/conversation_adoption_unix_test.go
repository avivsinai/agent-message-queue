//go:build darwin || linux

package launch

import (
	"reflect"
	"strings"
	"testing"
)

func TestNativeSeatReplacementIgnoresUnrelatedDeclarationConflict(t *testing.T) {
	fixture := newSeatReplaceFixture(t, []string{"claude", "coder"}, "claude")
	fixture.req.Config.Agents[1].AdoptConversation = "55555555-5555-4555-8555-555555555555"
	plan, target, _, _, reason, err := buildSeatReplaceFreshPlan(fixture.req, fixture.req.Config, fixture.req.AMQPath, "66666666-6666-4666-8666-666666666666")
	if err != nil || reason != "" || target.plan.Handle != "claude" || len(plan.Agents) != len(fixture.req.Config.Agents) {
		t.Fatalf("fresh replacement with unrelated declaration = plan %#v, target %#v, reason = %q, err = %v", plan, target, reason, err)
	}
	if len(fixture.closedPanes) != 0 || len(fixture.respawned) != 0 {
		t.Fatalf("fresh planning mutated terminals: closed=%v respawned=%v", fixture.closedPanes, fixture.respawned)
	}
}

func TestFreshSeatReplacementRefusesAdoptedConversation(t *testing.T) {
	fixture := newSeatReplaceFixture(t, []string{"claude"}, "claude")
	fixture.req.Config.Agents[0].AdoptConversation = testConversationID
	record, err := LoadConversation(fixture.req.Root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	record.Identity.ID = testConversationID
	record.ExecutionEvidence.ConversationID = testConversationID
	writeReconcileConversation(t, ReconcileRequest{Root: fixture.req.Root}, record)
	_, _, _, _, reason, err := buildSeatReplaceFreshPlan(fixture.req, fixture.req.Config, fixture.req.AMQPath, "66666666-6666-4666-8666-666666666666")
	if err == nil || reason != "adoption_fresh_conflict" {
		t.Fatalf("fresh adopted seat replacement reason = %q, err = %v", reason, err)
	}
	result := ReplaceSeat(fixture.req)
	if result.ExitCode != 6 || result.Reason != "adoption_fresh_conflict" {
		t.Fatalf("full fresh replacement result = %+v", result)
	}
	if len(fixture.respawned) != 0 {
		t.Fatalf("refused replacement started provider processes: %v", fixture.respawned)
	}
	after, err := LoadConversation(fixture.req.Root, "claude")
	if err != nil || !reflect.DeepEqual(after, record) {
		t.Fatalf("refused replacement changed saved conversation: before=%#v after=%#v err=%v", record, after, err)
	}
}

func TestNativeSeatReplacementPreservesStaleDeclarationRemedy(t *testing.T) {
	fixture := newSeatReplaceFixture(t, []string{"claude", "coder"}, "claude")
	const nativeID = "11111111-1111-4111-8111-111111111111"
	const otherID = "33333333-3333-4333-8333-333333333333"
	fixture.req.Config.Agents[0].AdoptConversation = nativeID
	record, err := LoadConversation(fixture.req.Root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	record.Identity.ID = otherID
	record.ExecutionEvidence.ConversationID = otherID
	writeReconcileConversation(t, ReconcileRequest{Root: fixture.req.Root}, record)
	fixture.req.Adapters = map[string]HarnessAdapter{
		ClaudeProvider: reconcileAdapter{name: ClaudeProvider, mode: AdapterModeMint, available: true},
	}
	nonce := "44444444-4444-4444-8444-444444444444"
	_, _, _, _, reason, err := buildSeatReplaceFreshPlan(fixture.req, fixture.req.Config, fixture.req.AMQPath, nonce)
	if reason != "adoption_fresh_conflict" || err == nil ||
		!strings.Contains(err.Error(), "seat claude already has its own conversation; remove adopt_conversation for claude from .amq/launch.json") {
		t.Fatalf("seat replacement reason = %s, error = %v", reason, err)
	}
	if len(fixture.closedPanes) != 0 || len(fixture.respawned) != 0 {
		t.Fatalf("failed fresh plan mutated terminals: closed=%v respawned=%v", fixture.closedPanes, fixture.respawned)
	}
}
