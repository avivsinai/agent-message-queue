package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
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

func TestOwnerAddsAndWithdrawsStandingOrder(t *testing.T) {
	const (
		base     = "/base"
		id       = "2026-01-01T00-00-00.000Z_pid1_00000001"
		legacyID = "2026-01-01T00-00-00.000Z_pid1_00000002"
		body     = "Use the stable release for deployments."
	)
	rawKey := base + "#" + id
	legacyKey := base + "#" + legacyID
	storeRoot := t.TempDir()
	identity, err := fsq.StableTreeIdentity(storeRoot)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(storeRoot, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	model := state.Project(board.DefaultConfig(), time.Now(), "test")
	publicMessageKey := model.PublicMessageKey
	state.Messages = map[string]board.Message{
		rawKey:    {Key: rawKey, ID: id, Body: body},
		legacyKey: {Key: legacyKey, ID: legacyID, Body: "Keep legacy orders project-wide."},
	}
	model.Orders = []board.StandingOrder{
		{Key: publicMessageKey(legacyKey), ID: legacyID, Sender: "user", Created: "2026-01-01T00:00:00Z", Body: "Keep legacy orders project-wide.", Audience: "All seats in this project"},
		{Key: publicMessageKey(rawKey), ID: id, Sender: "user", Created: "2026-01-01T00:00:00Z", Body: body, AudienceRole: "reviewer", Audience: "Role: reviewer"},
	}
	model.Roster = []board.RosterSession{{Agents: []board.RosterAgent{{RosterEntry: board.RosterEntry{Handle: "worker", ValidHandle: true}}}}}
	view, err := board.SelectView(t.Context(), "orders", state, &model, false)
	if err != nil {
		t.Fatal(err)
	}
	var text, html strings.Builder
	if err := view.WriteText(&text, model); err != nil {
		t.Fatal(err)
	}
	if err := board.WriteHTML(&html, model, ""); err != nil {
		t.Fatal(err)
	}
	jsonFace, err := json.Marshal(view.JSONFields(model))
	if err != nil {
		t.Fatal(err)
	}
	for _, face := range []string{text.String(), html.String(), string(jsonFace)} {
		if !strings.Contains(face, body) || !strings.Contains(face, "reviewer") {
			t.Fatalf("scoped standing order missing from rendered view: %s", face)
		}
	}
	if len(model.Orders) != 2 || model.Orders[1].Key == rawKey || strings.Contains(model.Orders[1].Key, base) || !strings.HasSuffix(model.Orders[1].Key, "#"+id) || model.Orders[1].Sender != "user" || model.Orders[1].Created == "" || model.Orders[1].AudienceRole != "reviewer" || model.Orders[1].AudienceSession != "" {
		t.Fatal(model.Orders)
	}
	if strings.Contains(string(jsonFace), base) {
		t.Fatal("standing-order JSON published its queue root")
	}
	addPlan, err := planStandingOrderMessage(base, state, model, board.AnswerRequest{Action: "add-order", Text: "Keep legacy orders project-wide."})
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
	model.Orders[0].Key = legacyKey
	plan, err := planStandingOrderMessage(base, state, model, board.AnswerRequest{Action: "withdraw-order", Item: legacyKey})
	if err != nil {
		t.Fatal(err)
	}
	refs := slices.Index(plan.argv, "--refs")
	if plan.orderID != legacyID || !slices.Contains(plan.argv, board.WithdrawOrderLabel) || refs < 0 || refs+1 >= len(plan.argv) || plan.argv[refs+1] != legacyID {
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
