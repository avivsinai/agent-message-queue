package board

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
)

func TestToolApprovalQueueMembershipRequiresFullFleetTuple(t *testing.T) {
	store := openToolApprovalStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	auth, _ := prepareToolApproval(t, store, 1, now)
	records, err := store.List(now)
	if err != nil || len(records) != 1 {
		t.Fatalf("store = %v, %d records", err, len(records))
	}
	record := records[0]
	amq := &AMQContext{
		BaseRoot:      record.BaseRoot,
		Sessions:      []SessionInfo{{Path: record.BaseRoot}},
		Conversations: []Conversation{{Session: record.QueueSession, Handle: record.Actor, Provider: record.Harness, ID: record.HarnessSession, State: "ready"}},
	}
	roster := []RosterSession{{Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: record.QueueSession, Handle: record.Actor, ValidHandle: true}}}}}
	roots, err := toolApprovalQueueRoots(amq, roster)
	if err != nil || len(roots) != 1 {
		t.Fatalf("queue sources = %+v, %v", roots, err)
	}
	visible, outside := AdmittedQueueToolApprovals(records, roots[0])
	if len(visible) != 1 || visible[0].ID != auth.RequestID || outside != 0 {
		t.Fatalf("valid membership = %+v, outside=%d", visible, outside)
	}
	cases := map[string]func(*actiongate.Request){
		"missing base":    func(r *actiongate.Request) { r.BaseRoot = "" },
		"wrong root":      func(r *actiongate.Request) { r.BaseRoot = "/a/different/root" },
		"wrong session":   func(r *actiongate.Request) { r.QueueSession = "other" },
		"missing actor":   func(r *actiongate.Request) { r.Actor = "" },
		"native actor":    func(r *actiongate.Request) { r.Actor = actiongate.NativeActor },
		"missing harness": func(r *actiongate.Request) { r.Harness = "" },
		"wrong harness":   func(r *actiongate.Request) { r.Harness = "other-harness" },
		"missing harness session": func(r *actiongate.Request) {
			r.HarnessSession = ""
		},
		"wrong harness session": func(r *actiongate.Request) {
			r.HarnessSession = "other-session"
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			record := record
			mutate(&record)
			visible, outside = AdmittedQueueToolApprovals([]actiongate.Request{record}, roots[0])
			if len(visible) != 0 || outside != 1 {
				t.Fatalf("foreign record = %+v, outside=%d", visible, outside)
			}
		})
	}
	amq.Conversations[0].State = "uncertain"
	roots, err = toolApprovalQueueRoots(amq, roster)
	if err == nil {
		visible, _ = AdmittedQueueToolApprovals(records, roots[0])
		if len(visible) != 0 {
			t.Fatal("unverified conversation exposed an approval")
		}
	}
}

func TestToolApprovalQueueRootsSeparateChildSessionScope(t *testing.T) {
	store := openScopedToolApprovalStore(t, "child")
	now := time.Now().UTC()
	auth, _ := prepareToolApproval(t, store, 1, now)
	record, err := store.View(auth.RequestID, now)
	if err != nil {
		t.Fatal(err)
	}
	amq := &AMQContext{BaseRoot: record.BaseRoot, Sessions: []SessionInfo{{Name: "child", Path: filepath.Join(record.BaseRoot, "child")}}}
	roots, err := toolApprovalQueueRoots(amq, nil)
	if err != nil || len(roots) != 1 || roots[0].Scope.QueueSession != "child" {
		t.Fatalf("child scope = %+v, %v", roots, err)
	}
}
