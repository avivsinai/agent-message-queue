package format

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

// The door, decided, why and undo rules, at the JSON boundary: presence and
// emptiness are separate facts, keys differ only as spelled, and every
// refusal names its field.
func TestParseDecisionDoorBeadAndRecord(t *testing.T) {
	const base = `"options":[{"label":"On"},{"label":"Off"}],"blocking":true`
	for _, tc := range []struct{ name, field, patch string }{
		{"door two-way", "", `"door":"two-way"`},
		{"door one-way blocking", "", `"door":"one-way"`},
		{"record of the option taken", "", `"decided":"On"`},
		{"door null", "context.decision.door", `"door":null`},
		{"door empty", "context.decision.door", `"door":""`},
		{"door not a known value", "context.decision.door", `"door":"sideways"`},
		{"door not a string", "context.decision.door", `"door":true`},
		{"one-way door not blocking", "context.decision.blocking", `"door":"one-way","blocking":false`},
		{"decided null", "context.decision.decided", `"decided":null`},
		{"decided empty", "context.decision.decided", `"decided":""`},
		{"decided not among the labels", "context.decision.decided", `"decided":"Maybe"`},
		{"decided not a string", "context.decision.decided", `"decided":true`},
		{"decided with if_later", "context.decision.if_later", `"decided":"On","if_later":"we reopen next week"`},
		{"why with a recommendation", "", `"recommended":"On","why":"cheap and quick"`},
		{"why without recommended", "context.decision.why", `"why":"cheap and quick"`},
		{"why null", "context.decision.why", `"recommended":"On","why":null`},
		{"why empty", "context.decision.why", `"recommended":"On","why":""`},
		{"why blank", "context.decision.why", `"recommended":"On","why":"   "`},
		{"why over 300 code points", "context.decision.why", `"recommended":"On","why":"` + strings.Repeat("x", 301) + `"`},
		{"why with a control character", "context.decision.why", `"recommended":"On","why":"ok fine"`},
		{"undo on a record", "", `"decided":"On","undo":"flip the flag back"`},
		{"undo without decided", "context.decision.undo", `"undo":"flip the flag back"`},
		{"undo empty", "context.decision.undo", `"decided":"On","undo":" "`},
		{"undo null", "context.decision.undo", `"decided":"On","undo":null`},
		{"undo over 200 code points", "context.decision.undo", `"decided":"On","undo":"` + strings.Repeat("x", 201) + `"`},
		{"unknown field", "context.decision.reason", `"reason":"because"`},
		{"case variant key", "context.decision.Door", `"Door":"two-way"`},
		{"option label in another case", "context.decision.options[0].Label", `"options":[{"Label":"On"},{"label":"Off"}],"blocking":true`},
		{"option unknown key", "context.decision.options[0].colour", `"options":[{"label":"On","colour":"red"},{"label":"Off"}],"blocking":true`},
		{"option summary null", "context.decision.options[0].summary", `"options":[{"label":"On","summary":null},{"label":"Off"}],"blocking":true`},
		{"ordinary option summary over 200", "context.decision.options[0].summary", `"options":[{"label":"On","summary":"` + strings.Repeat("x", 201) + `"},{"label":"Off"}],"blocking":true`},
		{"settings consent summary over 200", "", `"options":[{"label":"On","summary":"` + DecisionSettingsConsentSummaryPrefix + strings.Repeat("x", 201) + `"},{"label":"Off"}],"blocking":true`},
		{"settings consent summary over 2300", "context.decision.options[0].summary", `"options":[{"label":"On","summary":"` + DecisionSettingsConsentSummaryPrefix + strings.Repeat("x", 2301) + `"},{"label":"Off"}],"blocking":true`},
		{"option pros element null", "context.decision.options[0].pros", `"options":[{"label":"On","pros":[null]},{"label":"Off"}],"blocking":true`},
		{"option pros not a list", "context.decision.options[0].pros", `"options":[{"label":"On","pros":"cheap"},{"label":"Off"}],"blocking":true`},
		{"option label null", "context.decision.options[0].label", `"options":[{"label":null},{"label":"Off"}],"blocking":true`},
		{"options a number", "context.decision.options", `"options":5`},
		{"options an object", "context.decision.options", `"options":{}`},
		{"options null", "context.decision.options", `"options":null`},
		{"recommended a list", "context.decision.recommended", `"recommended":["On"]`},
		{"recommended a number", "context.decision.recommended", `"recommended":5`},
		{"blocking a list", "context.decision.blocking", `"blocking":["x"]`},
		{"label with bidi strong isolate", "context.decision.options[0].label", `"options":[{"label":"On\u2066"},{"label":"Off"}],"blocking":true`},
		{"label with bidi pop direction", "context.decision.options[0].label", `"options":[{"label":"On\u200f"},{"label":"Off"}],"blocking":true`},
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

// Regression: released summaries may contain newlines. Only new writes refuse them.
func TestDecisionSummaryControlIsWriteOnly(t *testing.T) {
	raw := `{"decision":{"options":[{"label":"On","summary":"ok\nRecommended: Off"},{"label":"Off"}],"blocking":true}}`
	var context map[string]any
	if err := json.Unmarshal([]byte(raw), &context); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := ParseDecision(context); !ok || err != nil {
		t.Fatalf("old summary became unreadable: ok %t, %v", ok, err)
	}
	if err := ValidateDecisionForWrite(context); err == nil || !strings.Contains(err.Error(), "context.decision.options[0].summary") {
		t.Fatalf("new write error = %v", err)
	}
}

// Phone settings consent uses the same 2300-codepoint boundary at write and read.
func TestDecisionSettingsConsentSummaryWriteBoundary(t *testing.T) {
	for _, tc := range []struct {
		name    string
		points  int
		wantErr string
	}{
		{name: "consent 200", points: 200},
		{name: "consent 201", points: 201},
		{name: "consent 2300", points: 2300},
		{name: "consent 2301", points: 2301, wantErr: "context.decision.options[0].summary: longer than 2300 code points"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prefix := DecisionSettingsConsentSummaryPrefix
			summary := prefix + strings.Repeat("x", tc.points-utf8.RuneCountInString(prefix))
			context := map[string]any{"decision": map[string]any{
				"options": []any{
					map[string]any{"label": "On", "summary": summary},
					map[string]any{"label": "Off"},
				},
				"blocking": true,
			}}
			_, ok, err := ParseDecision(context)
			if tc.wantErr != "" {
				if err == nil {
					err = ValidateDecisionForWrite(context)
				}
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("write %d-codepoint consent: %v", tc.points, err)
				}
				return
			}
			if err != nil || !ok {
				t.Fatalf("read %d-codepoint consent: %t, %v", tc.points, ok, err)
			}
			if err := ValidateDecisionForWrite(context); err != nil {
				t.Fatalf("write %d-codepoint consent: %v", tc.points, err)
			}
		})
	}
}

func TestDecisionEffectValidationIsWriteOnly(t *testing.T) {
	for _, effect := range []string{"", DecisionEffectAllow, DecisionEffectDeny, "ALLOW"} {
		raw := `{"decision":{"options":[{"label":"On","effect":"` + effect + `"},{"label":"Off"}],"blocking":true}}`
		var context map[string]any
		if err := json.Unmarshal([]byte(raw), &context); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := ParseDecision(context); !ok || err != nil {
			t.Fatalf("read effect %q: ok %t, %v", effect, ok, err)
		}
		if err := ValidateDecisionForWrite(context); err == nil || err.Error() != "context.decision.options[0].effect: unknown field" {
			t.Fatalf("write effect %q: %v", effect, err)
		}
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

// Option labels refuse the Unicode bidi override and isolate controls, so
// the visible choice is the exact value; labels compare exactly, with no
// normalization.
func TestParseDecisionRefusesBidiLabel(t *testing.T) {
	for _, r := range []rune{0x202a, 0x202e, 0x2066, 0x2069} {
		var context map[string]any
		raw := `{"decision":{"options":[{"label":"a` + string(r) + `b"},{"label":"Ok"}]}}`
		if err := json.Unmarshal([]byte(raw), &context); err != nil {
			t.Fatal(err)
		}
		_, _, err := ParseDecision(context)
		if err == nil || !strings.Contains(err.Error(), "bidi") {
			t.Fatalf("label with U+%04X: err = %v, want a bidi refusal", r, err)
		}
	}
}

// ParseContextStrict refuses a JSON object that spells one key twice; the
// plain map decode would silently keep the last.
func TestParseContextStrictRefusesDuplicateKeys(t *testing.T) {
	if _, err := ParseContextStrict([]byte(`{"decision":{"options":[{"label":"A"},{"label":"B"}],"door":"two-way","door":"one-way"}}`)); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("err = %v, want a duplicate-key refusal", err)
	}
	if _, err := ParseContextStrict([]byte(`{"decision":{"options":[{"label":"A"},{"label":"B"}]}}`)); err != nil {
		t.Fatalf("valid context refused: %v", err)
	}
	var context map[string]any
	if err := json.Unmarshal([]byte(`{"decision":{"door":"two-way","Door":"two-way"}}`), &context); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ParseDecision(context); err == nil || !strings.Contains(err.Error(), "Door") {
		t.Fatalf("err = %v, want a refusal naming the case variant", err)
	}
}

// context.task_ref names the task a question or a record is about, beside
// the decision. It is opaque data: the contract bounds its shape, never its
// grammar, and a reader matches it by exact equality.
func TestParseTaskRef(t *testing.T) {
	for _, tc := range []struct{ name, ref, field string }{
		{"task id with the project prefix", "myproj-abcd.2", ""},
		{"issue id with a hash", "#123", ""},
		{"uppercase tracker id", "PROJ-42", ""},
		{"bare number", "42", ""},
		{"absent", "", ""},
		{"null", "\x00null", "context.task_ref"},
		{"not a string", "17", "context.task_ref"},
		{"empty", "\x00empty", "context.task_ref"},
		{"with a space", "not a task", "context.task_ref"},
		{"with a control character", "a\u2028b", "context.task_ref"},
		{"with a bidi control", "a\u202ab", "context.task_ref"},
		{"with a non-ascii space", "a\u00a0b", "context.task_ref"},
		{"with an em space", "a\u2003b", "context.task_ref"},
		{"with the arabic letter mark", "a\u061cb", "context.task_ref"},
		{"65 code points", strings.Repeat("a", 65), "context.task_ref"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var context map[string]any
			raw := "{}"
			switch tc.ref {
			case "":
			case "\x00null":
				raw = `{"task_ref":null}`
			case "\x00empty":
				raw = `{"task_ref":""}`
			case "17":
				raw = `{"task_ref":17}`
			default:
				raw = `{"task_ref":` + quoteJSON(tc.ref) + `}`
			}
			if err := json.Unmarshal([]byte(raw), &context); err != nil {
				t.Fatal(err)
			}
			ref, ok, err := ParseTaskRef(context)
			if tc.field == "" && tc.ref == "" {
				if ok || ref != "" {
					t.Fatalf("absent task_ref read as %q", ref)
				}
				return
			}
			if !ok {
				t.Fatal("task_ref key not found")
			}
			if tc.field == "" {
				if err != nil || ref != tc.ref {
					t.Fatalf("task_ref = %q err = %v, want %q", ref, err, tc.ref)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("err = %v, want one naming %s", err, tc.field)
			}
		})
	}
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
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

func TestCheckEnvelope(t *testing.T) {
	record := Decision{Options: []DecisionOption{{Label: "A"}, {Label: "B"}}, Decided: "A", Door: DoorTwoWay}
	question := Decision{Options: []DecisionOption{{Label: "A"}, {Label: "B"}}, Door: DoorTwoWay}
	for _, tc := range []struct {
		name     string
		decision Decision
		envelope DecisionEnvelope
		want     string
	}{
		{"record in a low passive decision", record, DecisionEnvelope{Kind: KindDecision, Priority: PriorityLow, Notify: NotifyPassive}, ""},
		{"record with door one-way", func() Decision { d := record; d.Door = DoorOneWay; return d }(), DecisionEnvelope{Kind: KindDecision, Priority: PriorityLow, Notify: NotifyPassive}, "context.decision.door"},
		{"record without the explicit two-way door", func() Decision { d := record; d.Door = ""; return d }(), DecisionEnvelope{Kind: KindDecision, Priority: PriorityLow, Notify: NotifyPassive}, "context.decision.door"},
		{"record that blocks", func() Decision { d := record; d.Blocking = true; return d }(), DecisionEnvelope{Kind: KindDecision, Priority: PriorityLow, Notify: NotifyPassive}, "context.decision.blocking"},
		{"record of another kind", record, DecisionEnvelope{Kind: KindStatus, Priority: PriorityLow, Notify: NotifyPassive}, "--kind"},
		{"record at normal priority", record, DecisionEnvelope{Kind: KindDecision, Priority: PriorityNormal, Notify: NotifyPassive}, "--priority"},
		{"record with no priority", record, DecisionEnvelope{Kind: KindDecision, Notify: NotifyPassive}, "--priority"},
		{"record with a wake notice", record, DecisionEnvelope{Kind: KindDecision, Priority: PriorityLow, Notify: NotifyWake}, "--notify"},
		{"record with no notify", record, DecisionEnvelope{Kind: KindDecision, Priority: PriorityLow}, "--notify"},
		{"record with an unknown notify", record, DecisionEnvelope{Kind: KindDecision, Priority: PriorityLow, Notify: "quiet"}, "--notify"},
		{"record with a timer", record, DecisionEnvelope{Kind: KindDecision, Priority: PriorityLow, Notify: NotifyPassive, Timers: true}, "--follow-up or --news-within"},
		{"one-way question on an obligation", func() Decision { d := question; d.Door = DoorOneWay; d.Blocking = true; return d }(), DecisionEnvelope{Kind: KindQuestion, Opens: true}, ""},
		{"one-way door on a message that opens no obligation", func() Decision { d := question; d.Door = DoorOneWay; return d }(), DecisionEnvelope{Kind: KindStatus}, "context.decision.door"},
		{"one-way door not blocking", func() Decision { d := question; d.Door = DoorOneWay; return d }(), DecisionEnvelope{Kind: KindQuestion, Opens: true}, "context.decision.blocking"},
		{"two-way question without the record rules", question, DecisionEnvelope{Kind: KindQuestion}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.decision.CheckEnvelope(tc.envelope)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("valid envelope refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one naming %s", err, tc.want)
			}
		})
	}
}

// Two bad keys: the refusal names the first in sorted order, every run,
// not whichever one the map walk lands on.
func TestCheckContractObjectNamesKeysInSortedOrder(t *testing.T) {
	object := map[string]any{}
	contract := map[string]string{}
	for _, k := range []string{"aa", "bb", "cc", "dd", "ee", "ff", "gg", "hh"} {
		object[k] = "x"
		contract[k] = "text"
	}
	// Every contract check passes; two unknown keys leave only the unknown
	// walk, which names whichever key its iteration order lands on.
	object["zz"] = "x"
	object["mm"] = "x"
	first := ""
	for i := 0; i < 60; i++ {
		err := checkContractObject("context.decision", contract, object)
		if err == nil {
			t.Fatal("want a refusal for the unknown fields")
		}
		if first == "" {
			first = err.Error()
		} else if err.Error() != first {
			t.Fatalf("order drifted: %q then %q", first, err.Error())
		}
	}
	if !strings.Contains(first, "context.decision.mm") {
		t.Fatalf("first refusal = %q, want the first key in sorted order (mm)", first)
	}
}

func TestFoldJSONKeyUsesEncodingJSONIdentity(t *testing.T) {
	for _, group := range [][]string{
		{"K", "k", "K"},
		{"S", "s", "ſ"},
		{"Model", "model", "MODEL"},
	} {
		want := foldJSONKey(group[0])
		for _, key := range group[1:] {
			if got := foldJSONKey(key); got != want {
				t.Errorf("foldJSONKey(%q) = %q; want the same identity as %q (%q)", key, got, group[0], want)
			}
		}
	}
}
