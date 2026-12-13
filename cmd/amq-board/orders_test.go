package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestStandingOrderChangeWritesReplacementFirst(t *testing.T) {
	state := board.Snapshot{Messages: map[string]board.Message{"/base#old": {Key: "/base#old", ID: "old"}}}
	model := board.Model{
		Orders: []board.StandingOrder{{Key: "/base#old", ID: "old", Body: "old", AudienceRole: "reviewer"}},
		Roster: []board.RosterSession{{Session: "session2", Agents: []board.RosterAgent{{RosterEntry: board.RosterEntry{Session: "session2", Handle: "worker", Role: "reviewer", ValidHandle: true}}}}},
	}
	plan, err := planStandingOrderMessage("/base", state, model, board.AnswerRequest{Action: "change-order", Item: "/base#old", Text: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.orderID != "old" || !slices.Contains(plan.argv, board.StandingOrderLabel) || len(plan.additional) == 0 || !slices.Contains(plan.additional[0].argv, board.WithdrawOrderLabel) {
		t.Fatalf("change plan does not write the replacement first: %+v", plan)
	}
	var noticeFound bool
	for _, notice := range plan.additional {
		if notice.notice && notice.session == "session2" && notice.recipient == "worker" {
			noticeFound = true
		}
	}
	if !noticeFound {
		t.Fatalf("session notice missing from change plan: %+v", plan.additional)
	}
}

type ownerSendFunc func([]string) ([]byte, error)

func (f ownerSendFunc) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	return f(argv)
}

func (f ownerSendFunc) RunLimited(_ context.Context, _ string, argv []string, _ int) ([]byte, error) {
	return f(argv)
}

func (f ownerSendFunc) WithInput(io.Reader) board.Runner { return f }

func TestOwnerDeliveryReportsFailedNotices(t *testing.T) {
	deliveries := []ownerMessage{
		{thread: board.OrdersThread, recipient: "user"},
		{thread: board.OrdersThread, recipient: "user"},
		{thread: board.OrdersThread, recipient: "worker,zghost", notice: true},
	}
	runners := []ownerMessageRunner{
		ownerSendFunc(func([]string) ([]byte, error) {
			return []byte(`{"id":"replacement","thread":"standing-orders","to":["user"],"outbox":{"written":true}}`), nil
		}),
		ownerSendFunc(func([]string) ([]byte, error) {
			return []byte(`{"id":"withdrawal","thread":"standing-orders","to":["user"],"outbox":{"written":true}}`), nil
		}),
		ownerSendFunc(func([]string) ([]byte, error) {
			return []byte(`{"id":"notice","thread":"standing-orders","to":["worker","zghost"],"outbox":{"written":false},"delivery":{"delivered":[]}}`), errors.New("notice failed")
		}),
	}
	result := deliverOwnerMessages(context.Background(), ".", deliveries, runners)
	if result.ID != "replacement" || !strings.Contains(result.Reason, "worker") || !strings.Contains(result.Reason, "zghost") {
		t.Fatalf("partial delivery result = %+v", result)
	}
}

// CI 48943339231: keep the real CLI route checks serial after a parallel
// standing-order write failed with a route-change refusal.
func TestOwnerAddsAndWithdrawsStandingOrder(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, true, "", func(f *answerFixture) {
		f.sourceRoster = []board.RosterEntry{{Handle: "worker", ValidHandle: true, Counted: true}}
	})
	const body = "Use the stable release for deployments."
	publish := func() board.Snapshot {
		t.Helper()
		ctx := t.Context()
		s, err := f.store.ReadContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		history, msgs, blobs, receipts := source.ReadHistory(ctx, f.env, f.store.BaseRoot, nil, nil)
		if history.Status != board.StatusOK {
			t.Fatal(history.Detail)
		}
		if err := f.store.Commit(ctx, board.Acquisition{ProjectID: s.ProjectID, Input: s.Input, Messages: msgs, Evidence: blobs, AnswerReceipts: receipts}); err != nil {
			t.Fatal(err)
		}
		s, err = f.store.ReadContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	write := func(id, body string, context map[string]any) {
		t.Helper()
		message := format.Message{Header: format.Header{Schema: 1, ID: id, From: "user", To: []string{"user"}, Thread: board.OrdersThread, Kind: "decision", Labels: []string{board.StandingOrderLabel}, Context: context, Created: "2026-01-01T00:00:00Z"}, Body: body + "\n"}
		data, err := message.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(f.store.BaseRoot, "user"), id+".md"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const id = "2026-01-01T00-00-00.000Z_pid1_00000001"
	write(id, body, map[string]any{board.OrderAudienceRoleKey: "reviewer"})
	key := f.store.BaseRoot + "#" + id
	s := publish()
	m := s.Project(board.DefaultConfig(), time.Now(), "test")
	view, err := board.SelectView(t.Context(), "orders", s, &m, false)
	if err != nil {
		t.Fatal(err)
	}
	var text, html strings.Builder
	if err := view.WriteText(&text, m); err != nil {
		t.Fatal(err)
	}
	if err := board.WriteHTML(&html, m, ""); err != nil {
		t.Fatal(err)
	}
	jsonFace, err := json.Marshal(view.JSONFields(m))
	if err != nil {
		t.Fatal(err)
	}
	for _, face := range []string{text.String(), html.String(), string(jsonFace)} {
		if !strings.Contains(face, body) || !strings.Contains(face, "reviewer") {
			t.Fatalf("scoped standing order missing from rendered view: %s", face)
		}
	}
	if len(m.Orders) != 1 || m.Orders[0].Key == key || strings.Contains(m.Orders[0].Key, f.store.BaseRoot) || !strings.HasSuffix(m.Orders[0].Key, "#"+id) || m.Orders[0].Sender != "user" || m.Orders[0].Created == "" || m.Orders[0].AudienceRole != "reviewer" || m.Orders[0].AudienceSession != "" {
		t.Fatal(m.Orders)
	}
	if strings.Contains(string(jsonFace), f.store.BaseRoot) {
		t.Fatal("standing-order JSON published its queue root")
	}
	const legacyID = "2026-01-01T00-00-00.000Z_pid1_00000002"
	write(legacyID, "Keep legacy orders project-wide.", nil)
	s = publish()
	m = s.Project(board.DefaultConfig(), time.Now(), "test")
	if len(m.Orders) != 2 || m.Orders[0].Audience != "All seats in this project" || m.Orders[0].ID != legacyID {
		t.Fatalf("legacy/default order scope: %+v", m.Orders)
	}
	addPlan, err := planStandingOrderMessage(f.store.BaseRoot, s, m, board.AnswerRequest{Action: "add-order", Text: "Keep legacy orders project-wide."})
	if err != nil {
		t.Fatal(err)
	}
	var delivered bool
	for _, notice := range addPlan.additional {
		if notice.notice && notice.recipient == "worker" {
			delivered = true
		}
	}
	if !delivered {
		t.Fatalf("order notice was not planned: %+v", addPlan.additional)
	}
	rawKey := f.store.BaseRoot + "#" + legacyID
	m.Orders[0].Key = rawKey
	plan, err := planStandingOrderMessage(f.store.BaseRoot, s, m, board.AnswerRequest{Action: "withdraw-order", Item: rawKey})
	if err != nil {
		t.Fatal(err)
	}
	if plan.orderID != legacyID || !slices.Contains(plan.argv, board.WithdrawOrderLabel) {
		t.Fatalf("withdrawal plan: %+v", plan)
	}
	var withdrawalNotice bool
	for _, notice := range plan.additional {
		if notice.notice && notice.recipient == "worker" && strings.Contains(notice.body, "Standing order withdrawn.") {
			withdrawalNotice = true
		}
	}
	if !withdrawalNotice {
		t.Fatalf("withdrawal notice plan: %+v", plan.additional)
	}
}
