package board

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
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

func TestParseModelEventAcceptsBriefChangedReference(t *testing.T) {
	for _, test := range []struct {
		name  string
		value any
	}{
		{name: "message id", value: "change-message"},
		{name: "legacy true", value: true},
		{name: "legacy false", value: false},
		{name: "empty reference", value: ""},
		{name: "non-string reference", value: 17},
		{name: "null reference", value: nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := parseModelEvent(Message{ID: "review-one", From: "alpha-lead", Created: "2026-01-02T03:04:05Z", Context: map[string]any{
				"event": "reviewed", "task": "t-one", "verdict": "fix", "round": 1, "false_done": false, "findings": []any{}, "brief_changed": test.value,
			}})
			if err != nil {
				t.Fatalf("review stayed unreadable: %v", err)
			}
		})
	}
}

// Review finding: a false-done mark never reaches verified-review handling.
func TestParseModelEventIgnoresInapplicableBriefChangedReference(t *testing.T) {
	for _, test := range []struct {
		name      string
		context   map[string]any
		verdict   string
		falseDone bool
		findings  int
	}{
		{name: "pass verdict", context: map[string]any{"event": "reviewed", "task": "t-one", "verdict": "pass", "round": 1, "false_done": false, "findings": []any{}, "brief_changed": "change-message"}, verdict: "pass"},
		{name: "findings present", context: map[string]any{"event": "reviewed", "task": "t-one", "verdict": "fix", "round": 1, "false_done": false, "findings": []any{map[string]any{"sev": "high", "miss": "X1", "in_brief": true}}, "brief_changed": "change-message"}, verdict: "fix", findings: 1},
		{name: "false done", context: map[string]any{"event": "reviewed", "task": "t-one", "verdict": "fix", "round": 1, "false_done": true, "findings": []any{}, "brief_changed": "change-message"}, verdict: "fix", falseDone: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			event, err := parseModelEvent(Message{ID: "review-one", Kind: "review_response", From: "alpha-lead", Created: "2026-01-02T03:04:05Z", Context: test.context})
			if err != nil {
				t.Fatalf("review was dropped: %v", err)
			}
			if event.verdict != test.verdict || event.falseDone != test.falseDone || len(event.findings) != test.findings || event.briefChanged != "" {
				t.Fatalf("review evidence = %#v", event)
			}
		})
	}
}

func TestOlderModelEventDecoderIgnoresBriefChangedReference(t *testing.T) {
	// This is the reviewed subset of the wire struct before the reference existed.
	var wire struct {
		Event     string                   `json:"event"`
		Task      string                   `json:"task"`
		Verdict   string                   `json:"verdict"`
		Round     *int                     `json:"round"`
		FalseDone *bool                    `json:"false_done"`
		Findings  *[]modelEventFindingJSON `json:"findings"`
	}
	raw := []byte("---json\n" + `{"schema":1,"id":"review-one","from":"alpha-lead","to":["alpha-1"],"created":"2026-01-02T03:04:05Z","context":{"event":"reviewed","task":"t-one","verdict":"fix","round":1,"false_done":false,"findings":[{"sev":"high","miss":"X1","in_brief":true}],"brief_changed":"change-message"}}` + "\n---\nbody\n")
	message, err := format.ParseMessage(raw)
	if err != nil {
		t.Fatalf("read message: %v", err)
	}
	data, err := json.Marshal(message.Header.Context)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatalf("older decoder refused the added member: %v", err)
	}
	if wire.Event != "reviewed" || wire.Task != "t-one" || wire.Verdict != "fix" || wire.Round == nil || *wire.Round != 1 || wire.FalseDone == nil || *wire.FalseDone || wire.Findings == nil || len(*wire.Findings) != 1 {
		t.Fatalf("older decoder changed known fields: %#v", wire)
	}
	finding := (*wire.Findings)[0]
	if finding.Severity != "high" || finding.Miss != "X1" || finding.InBrief == nil || !*finding.InBrief {
		t.Fatalf("older decoder changed the finding: %#v", finding)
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
			if _, err := parseModelEvent(Message{ID: "bad-one", Kind: "review_response", From: "alpha-lead", Created: "2026-01-02T03:04:05Z", Context: context}); err == nil {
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
