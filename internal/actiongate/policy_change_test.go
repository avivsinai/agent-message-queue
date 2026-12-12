package actiongate

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

func TestDeniedPendingToolNeedsFreshApproval(t *testing.T) {
	s := newTestStore(t)
	call := classified("policy-tool-1")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	found, ok, err := s.PendingTool(call.toolIdentity(), testTime)
	if err != nil || !ok || found.ID != first.RequestID {
		t.Fatalf("pending tool = %+v, %t, %v", found, ok, err)
	}
	if err := s.DenyTool(first.RequestID, call.ToolCallID, "policy changed during owner approval", testTime.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	record, err := s.View(first.RequestID, testTime.Add(time.Second))
	if err != nil || record.Status != Denied || record.EvidenceChannel != "" {
		t.Fatalf("denied record = %+v, %v", record, err)
	}
	if _, ok, err := s.PendingTool(call.toolIdentity(), testTime.Add(time.Second)); err != nil || ok {
		t.Fatalf("denied tool remained pending: %t, %v", ok, err)
	}
	retry := classified("policy-tool-2")
	next, err := s.Prepare(retry, testTime.Add(2*time.Second))
	if err != nil || next.Decision != gate.Ask || next.RequestID == first.RequestID {
		t.Fatalf("next call = %+v, %v", next, err)
	}
}
