package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// CI 48943339231: keep the real CLI route checks serial after a parallel
// standing-order write failed with a route-change refusal.
func TestOwnerDeliversAndChangesStandingOrder(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, true, "", func(f *answerFixture) {
		f.run("session", "create", "session2")
		f.useAMQRead = true
		f.sourceRoster = []board.RosterEntry{
			{Session: "", Handle: "worker", Role: "reviewer", ValidHandle: true, Counted: true},
			{Session: "session2", Handle: "worker", Role: "reviewer", ValidHandle: true, Counted: true},
		}
	})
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
	notices := func(root string) []thread.Entry {
		t.Helper()
		entries, err := thread.Collect(root, board.OrdersThread, []string{"worker"}, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(entries, func(entry thread.Entry) bool { return entry.Kind != "status" })
	}

	roleID := post(map[string]string{"action": "add-order", "text": "Review every diff.", "audience_role": "reviewer"})
	baseNotices := notices(f.store.BaseRoot)
	sessionNotices := notices(f.store.BaseRoot + "/session2")
	if len(baseNotices) != 1 || len(sessionNotices) != 1 || baseNotices[0].Body != "Review every diff.\n" || sessionNotices[0].Body != "Review every diff.\n" {
		t.Fatalf("role delivery: base=%+v session=%+v", baseNotices, sessionNotices)
	}

	sessionID := post(map[string]string{"action": "add-order", "text": "Use the session queue.", "audience_session": "session2"})
	s := publish()
	model := s.Project(board.DefaultConfig(), time.Now(), "test")
	f.model = model
	f.live.Refresh(t.Context(), false)
	pageRequest := f.request("")
	pageRequest.Method = http.MethodGet
	pageRequest.URL.Path = "/read/"
	page := f.serve(pageRequest)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "data-change-order") || !strings.Contains(page.Body.String(), "Change order") {
		t.Fatalf("live orders page has no change action: HTTP %d", page.Code)
	}
	var sessionKey, roleKey string
	for _, order := range model.Orders {
		if order.ID == sessionID {
			sessionKey = order.Key
		}
		if order.ID == roleID {
			roleKey = order.Key
		}
	}
	if sessionKey == "" {
		t.Fatalf("session order missing: %+v", model.Orders)
	}
	post(map[string]string{"action": "change-order", "item": sessionKey, "text": "Use the reviewed queue."})
	s = publish()
	model = s.Project(board.DefaultConfig(), time.Now(), "test")
	var replacement *board.StandingOrder
	for i := range model.Orders {
		if model.Orders[i].Body == "Use the reviewed queue.\n" {
			replacement = &model.Orders[i]
		}
		if model.Orders[i].ID == sessionID {
			t.Fatalf("changed order stayed active: %+v", model.Orders[i])
		}
	}
	if replacement == nil || replacement.AudienceSession != "session2" {
		t.Fatalf("replacement = %+v", replacement)
	}
	record := s.Messages[f.store.BaseRoot+"#"+replacement.ID]
	if !slices.Contains(record.Refs, sessionID) || !slices.Contains(record.Labels, board.StandingOrderLabel) {
		t.Fatalf("replacement is not linked to its predecessor: %+v", record)
	}
	sessionNotices = notices(f.store.BaseRoot + "/session2")
	var withdrew, added bool
	for _, notice := range sessionNotices {
		if strings.Contains(notice.Body, "Standing order withdrawn.") && slices.Contains(notice.Refs, sessionID) {
			withdrew = true
		}
		if notice.Body == "Use the reviewed queue.\n" && slices.Contains(notice.Refs, sessionID) {
			added = true
		}
	}
	if !withdrew || !added {
		t.Fatalf("change notices = %+v", sessionNotices)
	}

	post(map[string]string{"action": "withdraw-order", "item": roleKey})
	baseNotices = notices(f.store.BaseRoot)
	var withdrawalFound bool
	for _, notice := range baseNotices {
		if strings.Contains(notice.Body, "Standing order withdrawn.") && slices.Contains(notice.Refs, roleID) {
			withdrawalFound = true
		}
	}
	if !withdrawalFound {
		t.Fatalf("withdrawal notices = %+v", baseNotices)
	}
}

func TestOwnerAddsAndWithdrawsStandingOrder(t *testing.T) {
	for _, legacyRaw := range []bool{false, true} {
		t.Run(map[bool]string{false: "public key", true: "legacy raw key"}[legacyRaw], func(t *testing.T) {
			f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, true, "")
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
			item := m.Orders[0].Key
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
			if legacyRaw {
				item = key
			}
			withdrawn := post(map[string]string{"action": "withdraw-order", "item": item})
			s = publish()
			withdraw := s.Messages[f.store.BaseRoot+"#"+withdrawn]
			if withdraw.Kind != "decision" || withdraw.From != "user" || !slices.Contains(withdraw.Labels, board.WithdrawOrderLabel) || !slices.Contains(withdraw.Refs, id) {
				t.Fatalf("withdrawal: %+v", withdraw)
			}
			if got := s.Project(board.DefaultConfig(), time.Now(), "test").Orders; len(got) != 2 {
				t.Fatalf("active orders: %+v", got)
			}
		})
	}
}
