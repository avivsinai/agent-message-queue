package format

import (
	"encoding/json"
	"strings"
	"testing"
)

// A decision question may name its door, and both a question and a record
// may name their task in context.bead, beside the decision. The board folds
// a task's own row into the message that names it, so bead is validated by
// shape only.
func TestParseDecisionDoorBeadAndRecord(t *testing.T) {
	const base = `"options":[{"label":"On"},{"label":"Off"}],"blocking":true`
	for _, tc := range []struct{ name, field, patch string }{
		{"door two-way", "", `"door":"two-way"`},
		{"door one-way blocking", "", `"door":"one-way"`},
		{"record of the option taken", "", `"decided":"On"`},
		{"door not a known value", "context.decision.door", `"door":"sideways"`},
		{"door not a string", "context.decision.door", `"door":true`},
		{"one-way door not blocking", "context.decision.blocking", `"door":"one-way","blocking":false`},
		{"decided not among the labels", "context.decision.decided", `"decided":"Maybe"`},
		{"decided not a string", "context.decision.decided", `"decided":true`},
		{"why with a recommendation", "", `"recommended":"On","why":"cheap and quick"`},
		{"why without recommended", "context.decision.why", `"why":"cheap and quick"`},
		{"why empty", "context.decision.why", `"recommended":"On","why":""`},
		{"why over 300 characters", "context.decision.why", `"recommended":"On","why":"` + strings.Repeat("x", 301) + `"`},
		{"why with a control character", "context.decision.why", `"recommended":"On","why":"ok\u2028fine"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"decision":{` + base + `,` + tc.patch + `}}`
			var context map[string]any
			if err := json.Unmarshal([]byte(raw), &context); err != nil {
				t.Fatal(err)
			}
			_, ok, err := ParseDecision(context)
			if !ok {
				t.Fatal("decision key not found")
			}
			if tc.field == "" {
				if err != nil {
					t.Fatalf("valid decision refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("err = %v, want one naming %s", err, tc.field)
			}
		})
	}
}

// A decision record with decided on a one-way door is refused at read: an
// agent cannot decide a one-way door, and the writer refuses it before
// delivery.
func TestParseDecisionRefusesDecidedOneWayDoor(t *testing.T) {
	var context map[string]any
	raw := `{"decision":{"options":[{"label":"Go"},{"label":"Not yet"}],"door":"one-way","blocking":true,"decided":"Go"}}`
	if err := json.Unmarshal([]byte(raw), &context); err != nil {
		t.Fatal(err)
	}
	_, _, err := ParseDecision(context)
	if err == nil || !strings.Contains(err.Error(), "context.decision.decided") {
		t.Fatalf("err = %v, want one naming context.decision.decided", err)
	}
}

// context.bead names the task a question or a record is about, beside the
// decision; it is validated by shape only.
func TestParseBead(t *testing.T) {
	for _, tc := range []struct{ name, bead, field string }{
		{"task id with the project prefix", "agent-message-queue-x36b.2", ""},
		{"short task id", "amq-1.2.3", ""},
		{"absent", "", ""},
		{"not a string", "17", "context.bead"},
		{"bare id without the project prefix", "x36b.2", "context.bead"},
		{"with spaces", "not a task", "context.bead"},
		{"with a control character", "a\u2028b-1", "context.bead"},
		{"longer than 64 characters", "agent-message-queue-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "context.bead"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var context map[string]any
			raw := "{}"
			if tc.bead != "" {
				raw = `{"bead":` + func() string {
					if tc.bead == "17" {
						return "17"
					}
					return `"` + tc.bead + `"`
				}() + `}`
			}
			if err := json.Unmarshal([]byte(raw), &context); err != nil {
				t.Fatal(err)
			}
			bead, ok, err := ParseBead(context)
			if tc.field == "" && tc.bead == "" {
				if ok || bead != "" {
					t.Fatalf("absent bead read as %q", bead)
				}
				return
			}
			if !ok {
				t.Fatal("bead key not found")
			}
			if tc.field == "" {
				if err != nil || bead != tc.bead {
					t.Fatalf("bead = %q err = %v, want %q", bead, err, tc.bead)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("err = %v, want one naming %s", err, tc.field)
			}
		})
	}
}

// IsDecisionRecord marks the messages that record a taken option: they are
// records, not requests.
func TestIsDecisionRecord(t *testing.T) {
	record := map[string]any{"decision": map[string]any{"options": []any{map[string]any{"label": "On"}, map[string]any{"label": "Off"}}, "decided": "On"}}
	question := map[string]any{"decision": map[string]any{"options": []any{map[string]any{"label": "On"}, map[string]any{"label": "Off"}}}}
	if !IsDecisionRecord(record) {
		t.Error("a decision with decided is a record")
	}
	if IsDecisionRecord(question) {
		t.Error("a question is not a record")
	}
	if IsDecisionRecord(map[string]any{}) {
		t.Error("no decision key is not a record")
	}
}
