package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Regression: PR #2232 review — audience metadata is informational, but text
// output must not emit terminal controls or contradictory role/session scopes.
func TestStandingOrdersNormalizeAudience(t *testing.T) {
	m := requestMessage("order", "decision", OrdersThread, reservedHuman, nil, "", requestNow)
	m.Labels = []string{StandingOrderLabel}
	m.Context = map[string]any{
		OrderAudienceRoleKey:    "  reviewer\n\u202e  ",
		OrderAudienceSessionKey: "session2",
	}
	s := Snapshot{Messages: map[string]Message{m.Key: m}}
	orders := s.standingOrders()
	if len(orders) != 1 || orders[0].AudienceRole != "reviewer��" || orders[0].AudienceSession != "" || orders[0].Audience != "Role: reviewer��" {
		t.Fatalf("normalized order = %+v", orders)
	}
	var text strings.Builder
	writeOrders(&text, Model{Orders: orders})
	if strings.ContainsAny(text.String(), "\u202e") || strings.Contains(text.String(), "session2") {
		t.Fatalf("unsafe or contradictory audience text: %q", text.String())
	}
}

func TestStandingOrdersForSeatFiltersAudienceAndWithdrawals(t *testing.T) {
	created := requestNow.Format(time.RFC3339Nano)
	entries := []thread.Entry{
		{ID: "all", From: reservedHuman, Kind: "decision", Created: created, Labels: []string{StandingOrderLabel}, Body: "all seats"},
		{ID: "role", From: reservedHuman, Kind: "decision", Created: created, Labels: []string{StandingOrderLabel}, Body: "reviewers", Context: map[string]any{OrderAudienceRoleKey: "reviewer"}},
		{ID: "session", From: reservedHuman, Kind: "decision", Created: created, Labels: []string{StandingOrderLabel}, Body: "collab", Context: map[string]any{OrderAudienceSessionKey: "collab"}},
		{ID: "withdrawn", From: reservedHuman, Kind: "decision", Created: created, Labels: []string{StandingOrderLabel}, Body: "old"},
		{ID: "withdraw", From: reservedHuman, Kind: "decision", Created: created, Labels: []string{WithdrawOrderLabel}, Refs: []string{"withdrawn"}},
		{ID: "replacement", From: reservedHuman, Kind: "decision", Created: created, Labels: []string{StandingOrderLabel}, Refs: []string{"withdrawn"}, Body: "new", Context: map[string]any{OrderAudienceRoleKey: "reviewer"}},
	}
	orders := StandingOrdersForSeat(entries, "collab", "reviewer")
	if len(orders) != 4 {
		t.Fatalf("active orders = %+v, want all, role and session", orders)
	}
	for _, order := range orders {
		if order.ID == "withdrawn" {
			t.Fatalf("withdrawn order reached a seat: %+v", orders)
		}
	}
	orders = StandingOrdersForSeat(entries, "other", "builder")
	if len(orders) != 1 || orders[0].ID != "all" {
		t.Fatalf("orders outside audiences = %+v, want only all", orders)
	}
}

func TestChangeOrderRequestShape(t *testing.T) {
	q, ok := decodeAnswer([]byte(`{"action":"change-order","item":"order#1","text":"replacement"}`))
	if !ok || q.Action != "change-order" || q.Item != "order#1" || q.Text != "replacement" {
		t.Fatalf("change request = %+v, valid=%t", q, ok)
	}
	for _, body := range []string{
		`{"action":"change-order","item":"order#1"}`,
		`{"action":"change-order","text":"replacement"}`,
		`{"action":"change-order","item":"order#1","text":"replacement","audience_role":"reviewer"}`,
	} {
		if _, ok := decodeAnswer([]byte(body)); ok {
			t.Errorf("invalid change request accepted: %s", body)
		}
	}
}

func TestOrderAudienceValidation(t *testing.T) {
	for _, invalid := range []string{" reviewer", "reviewer ", "reviewer\n", "review\u202er", strings.Repeat("r", 129)} {
		if validOrderAudience(invalid) {
			t.Errorf("validOrderAudience(%q) = true", invalid)
		}
	}
	if !validOrderAudience("reviewer") || !validOrderAudience("") {
		t.Fatal("ordinary or omitted audience refused")
	}
}
