package board

import (
	"strings"
	"testing"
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
