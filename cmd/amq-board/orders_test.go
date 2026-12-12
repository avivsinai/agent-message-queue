package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/thread"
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
	for _, legacyRaw := range []bool{false, true} {
		t.Run(map[bool]string{false: "public key", true: "legacy raw key"}[legacyRaw], func(t *testing.T) {
			f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, true, "", func(f *answerFixture) { f.useAMQRead = true })
			const body = "Use the stable release for deployments."
			post := func(payload map[string]string) string {
				t.Helper()
				data, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				w := f.serve(f.request(string(data)))
				var result board.AnswerResult
				if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.ID == "" {
					t.Fatalf("owner action: %d %s", w.Code, w.Body.String())
				}
				return result.ID
			}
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
			id := post(map[string]string{"action": "add-order", "text": body, "audience_role": "reviewer"})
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
			sessionID := post(map[string]string{"action": "add-order", "text": "Use the session build queue.", "audience_session": "session2"})
			legacyID := post(map[string]string{"action": "add-order", "text": "Keep legacy orders project-wide."})
			s = publish()
			m = s.Project(board.DefaultConfig(), time.Now(), "test")
			if len(m.Orders) != 3 || m.Orders[0].Audience != "All seats in this project" || m.Orders[0].ID != legacyID {
				t.Fatalf("legacy/default order scope: %+v", m.Orders)
			}
			var scoped bool
			for _, order := range m.Orders {
				if order.ID == sessionID && order.AudienceSession == "session2" && order.Audience == "Session: session2" {
					scoped = true
				}
			}
			if !scoped {
				t.Fatalf("session-scoped order: %+v", m.Orders)
			}
			entries, err := thread.Collect(f.store.BaseRoot, board.OrdersThread, []string{"worker"}, true, nil)
			if err != nil {
				t.Fatal(err)
			}
			var delivered bool
			for _, entry := range entries {
				if entry.Kind == "status" && entry.Body == "Keep legacy orders project-wide.\n" {
					delivered = true
				}
			}
			if !delivered {
				t.Fatalf("order notice was not delivered: %+v", entries)
			}
			item := m.Orders[0].Key
			if legacyRaw {
				item = f.store.BaseRoot + "#" + legacyID
			}
			withdrawn := post(map[string]string{"action": "withdraw-order", "item": item})
			s = publish()
			withdraw := s.Messages[f.store.BaseRoot+"#"+withdrawn]
			if withdraw.Kind != "decision" || withdraw.From != "user" || !slices.Contains(withdraw.Labels, board.WithdrawOrderLabel) || !slices.Contains(withdraw.Refs, legacyID) {
				t.Fatalf("withdrawal: %+v", withdraw)
			}
			if got := s.Project(board.DefaultConfig(), time.Now(), "test").Orders; len(got) != 2 {
				t.Fatalf("active orders: %+v", got)
			}
			entries, err = thread.Collect(f.store.BaseRoot, board.OrdersThread, []string{"worker"}, true, nil)
			if err != nil {
				t.Fatal(err)
			}
			var withdrawalDelivered bool
			for _, entry := range entries {
				if entry.Kind == "status" && slices.Contains(entry.Refs, legacyID) {
					withdrawalDelivered = true
				}
			}
			if !withdrawalDelivered {
				t.Fatalf("withdrawal notice was not delivered: %+v", entries)
			}
		})
	}
}
