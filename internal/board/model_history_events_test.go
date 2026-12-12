package board

import (
	"testing"
	"time"
)

func TestParseModelEventsPreservesTypedEvidence(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 600, time.UTC)
	sha := "0123456789abcdef0123456789abcdef01234567"
	delivered, err := parseModelEvent(Message{
		ID: "d-one", Session: "alpha", From: "alpha-1", Created: at.Format(time.RFC3339Nano),
		Labels:  []string{"task:t-one", "task:t-one"},
		Context: map[string]any{"event": "delivered", "task": "t-one", "sha": sha, "size": "S", "fix-of": "t-one"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if delivered.kind != modelEventDelivered || delivered.task != "t-one" || delivered.fixOf != "t-one" || delivered.sha != sha ||
		delivered.size == nil || *delivered.size != "S" || delivered.seat.Session != "alpha" || delivered.seat.Handle != "alpha-1" || !delivered.at.Equal(at) {
		t.Fatalf("delivery evidence = %#v", delivered)
	}
	reviewed, err := parseModelEvent(Message{
		ID: "r-one", Session: "alpha", From: "alpha-lead", Created: at.Add(time.Minute).Format(time.RFC3339Nano),
		Context: map[string]any{
			"event": "reviewed", "task": "t-one", "verdict": "fix", "round": 2, "false_done": true,
			"findings": []any{map[string]any{"sev": "high", "miss": "X1", "in_brief": true}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if reviewed.kind != modelEventReviewed || reviewed.round != 2 || !reviewed.falseDone || len(reviewed.findings) != 1 ||
		reviewed.findings[0].miss != "X1" || reviewed.findings[0].severity != "high" || !reviewed.findings[0].inBrief {
		t.Fatalf("review evidence = %#v", reviewed)
	}
	audited, err := parseModelEvent(Message{ID: "a-one", Created: at.Format(time.RFC3339Nano), Context: map[string]any{
		"event": "audited", "task": "t-one", "sha": sha,
	}})
	if err != nil || audited.kind != modelEventAudited || audited.sha != sha {
		t.Fatalf("audit evidence = %#v, %v", audited, err)
	}
}

func TestExactTaskEvidenceRejectsConflictingTaskLabel(t *testing.T) {
	message := Message{Labels: []string{"task:t-one", "task:t-two"}, Context: map[string]any{"task": "t-one"}}
	if exactTaskEvidence(message, "t-one") {
		t.Fatal("conflicting second task label established exact evidence")
	}
}

func TestParseModelEventLegacyFallbackAndExplicitReferences(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"
	legacy, err := parseModelEvent(Message{
		ID: "legacy-one", Created: "2026-01-02T03:04:05Z", Kind: "handoff",
		Session: "alpha", From: "alpha-1", Labels: []string{"task:t-one"},
		Context: map[string]any{"sha": sha, "size": "L"},
	})
	if err != nil || legacy.kind != modelEventDelivered || legacy.task != "t-one" || legacy.fixOf != "" || *legacy.size != "L" {
		t.Fatalf("legacy delivery = %#v, %v", legacy, err)
	}
	escape, err := parseModelEvent(Message{
		ID: "escape-one", Created: "2026-01-02T03:05:05Z",
		Labels: []string{"task:t-old"}, Context: map[string]any{"fix-of": "t-old"},
	})
	if err != nil || escape.kind != modelEventFixOf || escape.fixOf != "t-old" {
		t.Fatalf("escape reference = %#v, %v", escape, err)
	}
	legacyEscape, err := parseModelEvent(Message{
		ID: "legacy-escape", Created: "2026-01-02T03:06:05Z", Kind: "handoff",
		Session: "alpha", From: "alpha-1", Labels: []string{"task:t-revision", "task:fix-of:t-old"},
		Context: map[string]any{"sha": "short"},
	})
	if err != nil || legacyEscape.kind != modelEventFixOf || legacyEscape.task != "t-old" || legacyEscape.sha != "" {
		t.Fatalf("legacy incomplete delivery lost its explicit escape: %#v, %v", legacyEscape, err)
	}
}

func TestParseModelEventRejectsIncompleteOrConflictingTypedEvidence(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"
	for name, context := range map[string]map[string]any{
		"short sha":      {"event": "delivered", "task": "t-one", "sha": "head1"},
		"unknown size":   {"event": "delivered", "task": "t-one", "sha": sha, "size": "XL"},
		"missing round":  {"event": "reviewed", "task": "t-one", "verdict": "pass", "false_done": false, "findings": []any{}},
		"empty findings": {"event": "reviewed", "task": "t-one", "verdict": "pass", "round": 1, "false_done": false, "findings": nil},
		"bad evidence":   {"event": "reviewed", "task": "t-one", "verdict": "pass", "round": 1.5, "false_done": false, "findings": []any{}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseModelEvent(Message{ID: "bad-one", Created: "2026-01-02T03:04:05Z", Context: context}); err == nil {
				t.Fatal("incomplete typed event was accepted")
			}
		})
	}
	if _, err := parseModelEvent(Message{
		ID: "bad-keys", Created: "2026-01-02T03:04:05Z", ContextError: "task",
		Context: map[string]any{"event": "delivered", "task": "t-one", "sha": sha},
	}); err == nil {
		t.Fatal("duplicate context keys were treated as model evidence")
	}
	if _, err := parseModelEvent(Message{
		ID: "bad-labels", Created: "2026-01-02T03:04:05Z", Labels: []string{"task:t-other"},
		Context: map[string]any{"event": "delivered", "task": "t-one", "sha": sha},
	}); err == nil {
		t.Fatal("conflicting task references selected an identity")
	}
}

func TestModelEventParserDoesNotReadMessageText(t *testing.T) {
	body := "task:t-hidden event=delivered sha=0123456789abcdef0123456789abcdef01234567"
	if modelEventCandidate(Message{Body: body, Kind: "question"}) {
		t.Fatal("message prose created model-event evidence")
	}
}
