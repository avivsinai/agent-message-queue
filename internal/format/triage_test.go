package format

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestParseTriage(t *testing.T) {
	var context map[string]any
	raw := `{"triage":{"look_for":"Is the price the first thing you read?","effort":"minutes","links":[{"label":"Preview","url":"http://localhost:5173/product"},{"label":"Local API","url":"http://[::1]:8080"},{"label":"Details","url":"https://example.com/details"}]}}`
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
			{Label: "Local API", URL: "http://[::1]:8080"},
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

func TestParseTriageLinkHostASCII(t *testing.T) {
	for _, tc := range []struct {
		name, url, want string
	}{
		{name: "normal ASCII", url: "https://example.com/details"},
		{name: "punycode", url: "https://xn--80ak6aa92e.com/details"},
		{name: "Unicode lookalike", url: "https://exаmple.com/details", want: "link host must be ASCII"},
		{name: "percent-encoded Unicode", url: "https://%D0%B5xample.com/", want: "link host must be ASCII"},
		{name: "fullwidth dot", url: "https://example．com/", want: "link host must be ASCII"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var context map[string]any
			raw := `{"triage":{"links":[{"label":"Preview","url":"` + tc.url + `"}]}}`
			if err := json.Unmarshal([]byte(raw), &context); err != nil {
				t.Fatal(err)
			}
			_, present, err := ParseTriage(context)
			if !present {
				t.Fatal("triage key not found")
			}
			if tc.want == "" && err != nil {
				t.Fatalf("valid host refused: %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

func TestParseTriageRefusesInvalidBlock(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		// Bidi controls reorder owner-facing text.
		{"look for has a bidi control", `{"triage":{"look_for":"first\u202esecond"}}`, "context.triage.look_for"},
		{"unknown effort", `{"triage":{"effort":"soon"}}`, "want glance, minutes or deep"},
		{"javascript link", `{"triage":{"links":[{"label":"Preview","url":"javascript:alert(1)"}]}}`, "context.triage.links[0].url"},
		{"url with a bidi control", `{"triage":{"links":[{"label":"Preview","url":"https://example.com/\u202e"}]}}`, "context.triage.links[0].url"},
		// Userinfo can mislead and can retain a password.
		{"url with a password", `{"triage":{"links":[{"label":"Preview","url":"https://user:TOKEN@example.com/x"}]}}`, "must not carry a user name or password"},
		{"https without a hostname", `{"triage":{"links":[{"label":"Preview","url":"https://:443"}]}}`, "want an absolute URL with a host"},
		{"plain http outside loopback", `{"triage":{"links":[{"label":"Preview","url":"http://example.com"}]}}`, "plain http is allowed only for loopback"},
		{"url over 2048 bytes", `{"triage":{"links":[{"label":"Preview","url":"https://example.com/` + strings.Repeat("x", 2048) + `"}]}}`, "longer than 2048 bytes"},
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

// A parse refusal names its field without echoing credentials or query values.
func TestParseTriageURLRefusalDoesNotEchoSecrets(t *testing.T) {
	var context map[string]any
	raw := `{"triage":{"links":[{"label":"Preview","url":"https://user:TOKEN@example.com/%zz?query=QUERYSECRET"}]}}`
	if err := json.Unmarshal([]byte(raw), &context); err != nil {
		t.Fatal(err)
	}
	_, present, err := ParseTriage(context)
	if !present {
		t.Fatal("triage key not found")
	}
	if err == nil || !strings.Contains(err.Error(), "context.triage.links[0].url") {
		t.Fatalf("err = %v, want a refusal naming the URL field", err)
	}
	for _, secret := range []string{"TOKEN", "QUERYSECRET"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("err echoes %s: %v", secret, err)
		}
	}
}
