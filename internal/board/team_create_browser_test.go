package board

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestTeamCreateBrowserPayloadDecoding(t *testing.T) {
	request := TeamCreateRequest{SchemaVersion: 2, Name: "mixed", Repository: "alpha", Mission: "Read.", Launcher: "tmux",
		Seats: []TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"}, {Type: "coder", Harness: "codex", Model: "gpt-5.5"}}}
	rawRequest, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	preview, ok := decodeAnswer([]byte(`{"action":"team.create.preview","payload":` + strconvQuote(string(rawRequest)) + `}`))
	if !ok || preview.Action != ActionTeamCreatePreview || preview.ActionID != "" {
		t.Fatalf("preview decode = %+v, %t", preview, ok)
	}
	start := TeamCreateBrowserStart{Version: 1, ActionID: "A-12345678-0123456789ab", PreviewedAt: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC).Format(time.RFC3339Nano),
		ConfirmationDigest: strings.Repeat("a", 64), Request: string(rawRequest)}
	rawStart, err := json.Marshal(start)
	if err != nil {
		t.Fatal(err)
	}
	answer, ok := decodeAnswer([]byte(`{"action":"team.create","action_id":"` + start.ActionID + `","payload":` + strconvQuote(string(rawStart)) + `}`))
	if !ok || !IsTeamCreateBrowserStartPayload(answer.Payload) {
		t.Fatalf("Start decode = %+v, %t", answer, ok)
	}
	for _, test := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{name: "unknown field", mutate: func(fields map[string]any) { fields["extra"] = true }},
		{name: "wrong version", mutate: func(fields map[string]any) { fields["version"] = 2 }},
		{name: "empty digest", mutate: func(fields map[string]any) { fields["confirmation_digest"] = "" }},
		{name: "schema 1 request", mutate: func(fields map[string]any) {
			legacy := request
			legacy.SchemaVersion = 1
			legacy.Seats = nil
			legacy.Coders = []TeamCreateCoder{{Model: "standard"}}
			raw, marshalErr := json.Marshal(legacy)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			fields["request"] = string(raw)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var fields map[string]any
			if err := json.Unmarshal(rawStart, &fields); err != nil {
				t.Fatal(err)
			}
			test.mutate(fields)
			raw, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			if IsTeamCreateBrowserStartPayload(string(raw)) {
				t.Fatalf("invalid Start accepted: %s", raw)
			}
		})
	}
	mismatchedAction := `{"action":"team.create","action_id":"A-12345678-aaaaaaaaaaaa","payload":` + strconvQuote(string(rawStart)) + `}`
	if _, ok := decodeAnswer([]byte(mismatchedAction)); ok {
		t.Fatal("Start action ID mismatch accepted")
	}
	duplicate := `{"version":1,"action_id":"` + start.ActionID + `","previewed_at":"` + start.PreviewedAt + `","confirmation_digest":"` + start.ConfirmationDigest + `","confirmation_digest":"` + start.ConfirmationDigest + `","request":` + strconvQuote(string(rawRequest)) + `}`
	if IsTeamCreateBrowserStartPayload(duplicate) {
		t.Fatal("duplicate confirmation digest accepted")
	}
	trailing := string(rawStart) + `{}`
	if IsTeamCreateBrowserStartPayload(trailing) {
		t.Fatal("trailing JSON accepted")
	}
}

func strconvQuote(value string) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}
