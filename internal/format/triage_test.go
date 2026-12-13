package format

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestParseTriage(t *testing.T) {
	var context map[string]any
	raw := `{"triage":{"look_for":"Is the price the first thing you read?","effort":"minutes","links":[{"label":"Preview","url":"http://localhost:5173/product"},{"label":"Local API","url":"http://127.0.0.1:8080"},{"label":"Details","url":"https://example.com/details"}]}}`
	if err := json.Unmarshal([]byte(raw), &context); err != nil {
		t.Fatal(err)
	}
	got, present, err := ParseTriage(context)
	if err != nil {
		t.Fatalf("valid triage refused: %v", err)
	}
	if !present {
		t.Fatal("triage key not found")
	}
	want := Triage{
		LookFor: "Is the price the first thing you read?",
		Effort:  "minutes",
		Links: []Link{
			{Label: "Preview", URL: "http://localhost:5173/product"},
			{Label: "Local API", URL: "http://127.0.0.1:8080"},
			{Label: "Details", URL: "https://example.com/details"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("triage = %#v, want %#v", got, want)
	}
	if _, present, err := ParseTriage(map[string]any{}); err != nil || present {
		t.Fatalf("absent triage: present = %v, err = %v", present, err)
	}
}

func TestParseTriageRefusesInvalidBlock(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"not an object", `{"triage":[]}`, "context.triage: want an object"},
		{"unknown key", `{"triage":{"blocks":2}}`, "context.triage.blocks: unknown field"},
		{"look for over 120 code points", `{"triage":{"look_for":"` + strings.Repeat("x", 121) + `"}}`, "context.triage.look_for"},
		{"look for has a newline", `{"triage":{"look_for":"first\nsecond"}}`, "context.triage.look_for"},
		// Builder review F2: bidi controls reorder owner-facing text.
		{"look for has a bidi control", `{"triage":{"look_for":"first\u202esecond"}}`, "context.triage.look_for"},
		{"unknown effort", `{"triage":{"effort":"soon"}}`, "want glance, minutes or deep"},
		{"too many links", `{"triage":{"links":[{"label":"1","url":"https://example.com"},{"label":"2","url":"https://example.com"},{"label":"3","url":"https://example.com"},{"label":"4","url":"https://example.com"}]}}`, "context.triage.links"},
		{"link label over 40 code points", `{"triage":{"links":[{"label":"` + strings.Repeat("x", 41) + `","url":"https://example.com"}]}}`, "context.triage.links[0].label"},
		{"link without a label", `{"triage":{"links":[{"url":"https://example.com"}]}}`, "context.triage.links[0].label: required"},
		{"javascript link", `{"triage":{"links":[{"label":"Preview","url":"javascript:alert(1)"}]}}`, "context.triage.links[0].url"},
		// Builder review F2: a URL is owner-facing text too.
		{"url with a bidi control", `{"triage":{"links":[{"label":"Preview","url":"https://example.com/\u202e"}]}}`, "context.triage.links[0].url"},
		// Builder review F1: userinfo can mislead and can retain a password.
		{"url with a misleading user name", `{"triage":{"links":[{"label":"Preview","url":"https://github.com@evil.example/x"}]}}`, "must not carry a user name or password"},
		{"url with a password", `{"triage":{"links":[{"label":"Preview","url":"https://user:TOKEN@example.com/x"}]}}`, "must not carry a user name or password"},
		{"https without a hostname", `{"triage":{"links":[{"label":"Preview","url":"https://:443"}]}}`, "want an absolute URL with a host"},
		{"plain http outside loopback", `{"triage":{"links":[{"label":"Preview","url":"http://example.com"}]}}`, "plain http is allowed only for localhost or 127.0.0.1"},
		{"loopback suffix is not loopback", `{"triage":{"links":[{"label":"Preview","url":"http://localhost.example.com"}]}}`, "context.triage.links[0].url"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var context map[string]any
			if err := json.Unmarshal([]byte(tc.raw), &context); err != nil {
				t.Fatal(err)
			}
			_, present, err := ParseTriage(context)
			if !present {
				t.Fatal("triage key not found")
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}
		})
	}
}
