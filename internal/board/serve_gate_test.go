package board

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestToolApprovalReadAfterDecisionInvalidatesRetainedPage(t *testing.T) {
	now := time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
	id := "g-" + strings.Repeat("a", 32)
	status := "pending"
	retained := false
	// No team data is a strict team-cache hit. The gate write alone must
	// invalidate the retained page, without a queue or team-data change.
	model := Model{GeneratedAt: now, PublishedAt: now}
	live := &Live{
		WriteToken: "fixture-authority", Now: func() time.Time { return now }, Logf: t.Logf, Ctx: t.Context(),
		Load:       func() (FileConfig, []string) { return FileConfig{Board: DefaultConfig()}, nil },
		Build:      func(context.Context, FileConfig, bool) Model { return model },
		ReadyBytes: func(context.Context, Config, uint64, int64) bool { return retained },
		GateApprovals: func(_ context.Context, m *Model, at time.Time) error {
			set := emptyToolApprovals(at, "ready")
			set.Records = append(set.Records, ToolApproval{
				ID: id, Status: status, Actor: "worker", Session: "harness-1",
				Action: "merge", Target: "example", RequestedAt: now, ExpiresAt: now.Add(time.Hour), source: "queue",
			})
			attachToolApprovals(m, set)
			return nil
		},
		Gate: func(_ context.Context, q AnswerRequest) AnswerResult {
			status = "denied"
			return AnswerResult{ID: q.Item, ActionID: q.ActionID}
		},
	}
	live.ReadRequests()
	if !live.Refresh(t.Context(), false) {
		t.Fatal("initial page refresh did not finish")
	}
	handler := live.Handler("read", "board.example")
	retained = true
	read := func() string {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://board.example/read/", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("board read: %d", w.Code)
		}
		return w.Body.String()
	}
	if page := read(); !strings.Contains(page, `data-gate-action="gate.deny"`) {
		t.Fatal("pending request is not actionable")
	}
	body := fmt.Sprintf(`{"action":%q,"item":%q,"action_id":%q}`, ActionGateDeny, id, "A-01234567-abcdef012345")
	req := httptest.NewRequest(http.MethodPost, "http://board.example/read/actions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://board.example")
	req.Header.Set("X-AMQ-Write-Token", live.WriteToken)
	decided := httptest.NewRecorder()
	handler.ServeHTTP(decided, req)
	if decided.Code != http.StatusOK {
		t.Fatalf("decision: %d %s", decided.Code, decided.Body.String())
	}
	page := read()
	if strings.Contains(page, `data-gate-action="gate.deny"`) || !strings.Contains(page, "No approval was granted.") {
		t.Fatal("the retained page did not show the saved denial as read-only history")
	}
}
