package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestTeamCreatePayloadIsStrictAndCanonical(t *testing.T) {
	first := `{"schema_version":1,"name":"demo","repository":"example","mission":"Refine the handoff.","coders":[{"model":"haiku"}]}`
	second := `{"coders":[{"model":"haiku"}],"mission":"Refine the handoff.","repository":"example","name":"demo","schema_version":1}`
	for _, raw := range []string{first, second} {
		parsed, err := DecodeTeamCreatePayload(raw)
		if err != nil || parsed.Name != "demo" || parsed.Repository != "example" || parsed.Mission != "Refine the handoff." || len(parsed.Coders) != 1 || parsed.Coders[0].Model != "haiku" {
			t.Fatalf("payload = %#v, %v", parsed, err)
		}
	}
	for _, raw := range []string{
		`{"schema_version":1,"name":"demo","name":"other","repository":"example","mission":"Do the work.","coders":[]}`,
		`{"schema_version":1,"name":"demo","repository":"example","mission":"Do the work.","coders":[],"project_root":"/tmp/project"}`,
		`{"schema_version":1,"name":"demo","repository":"example","mission":" ","coders":[]}`,
		`{"schema_version":1,"name":"demo","repository":"example","mission":"Do the work.","coders":[{"model":"haiku","executable":"other"}]}`,
		`{"schema_version":1,"name":"demo","repository":"example","mission":"Do the work.","coders":null}`,
		`{"schema_version":1,"name":"collab","repository":"example","mission":"Do the work.","coders":[]}`,
		`{"schema_version":1,"name":"agents","repository":"example","mission":"Do the work.","coders":[]}`,
		`{"schema_version":1,"name":"meta","repository":"example","mission":"Do the work.","coders":[]}`,
		`{"schema_version":1,"name":"bridge","repository":"example","mission":"Do the work.","coders":[]}`,
		`{"schema_version":1,"name":"extensions","repository":"example","mission":"Do the work.","coders":[]}`,
		`{"schema_version":1,"name":"../demo","repository":"example","mission":"Do the work.","coders":[]}`,
		`{"schema_version":1,"name":"demo","repository":"example","mission":"Do the work.","coders":[{"model":null}]}`,
		`{"schema_version":1,"name":"demo","repository":"example","mission":"Do the work.","coders":[],"seats":[]}`,
		`{"schema_version":1,"name":"demo","repository":"example","mission":"Do the work.","coders":[],"launcher":"tmux"}`,
	} {
		if _, err := DecodeTeamCreatePayload(raw); err == nil {
			t.Fatalf("unsafe payload accepted: %s", raw)
		}
	}
	if _, err := DecodeTeamCreatePayload(fmt.Sprintf(`{"schema_version":1,"name":"demo","repository":"example","mission":%q,"coders":[]}`, strings.Repeat("a", newTeamMissionCharacters+1))); err == nil {
		t.Fatal("overlong payload text was accepted")
	}
	if _, err := DecodeTeamCreatePayload(fmt.Sprintf(`{"schema_version":1,"name":"demo","repository":"example","mission":%q,"coders":[]}`, strings.Repeat("é", newTeamMissionCharacters))); err != nil {
		t.Fatalf("4000 non-ASCII characters were rejected: %v", err)
	}
}

func TestTeamCreateSchemaOneFingerprintGolden(t *testing.T) {
	q := AnswerRequest{Action: ActionTeamCreate, ActionID: "A-01234567-0123456789ab",
		Payload: `{"schema_version":1,"name":"demo","repository":"example","mission":"Refine the handoff.","coders":[{"model":"haiku"}]}`}
	got, err := teamCreateFingerprint(q)
	const want = "76e023efa3a804b87ab4ffdbcb77214c694cff3a6c5f3441f46b677cc809e682"
	if err != nil || got != want {
		t.Fatalf("schema-1 fingerprint = %q, %v; want %s", got, err, want)
	}
}

func TestTeamCreateSchemaTwoPayload(t *testing.T) {
	raw := `{"schema_version":2,"name":"demo","repository":"example","mission":"Read and report.","seats":[{"type":"lead","harness":"claude","model":"claude-opus-5-5"},{"type":"coder","harness":"pi","model":"openai/gpt-5.5:high"}],"launcher":"tmux"}`
	request, err := DecodeTeamCreatePayload(raw)
	if err != nil || request.SchemaVersion != 2 || request.Launcher != "tmux" || len(request.Seats) != 2 || request.Seats[1].Harness != "pi" {
		t.Fatalf("schema-2 request = %+v, %v", request, err)
	}
	agy, err := DecodeTeamCreatePayload(`{"schema_version":2,"name":"demo","repository":"example","mission":"Read and report.","seats":[{"type":"lead","harness":"agy","model":"gemini-3-pro"},{"type":"coder","harness":"agy","model":"gemini-3-flash"}],"launcher":"tmux"}`)
	if err != nil || len(agy.Seats) != 2 || agy.Seats[0].Harness != "agy" || agy.Seats[1].Harness != "agy" {
		t.Fatalf("agy schema-2 request = %+v, %v", agy, err)
	}
	encoded, err := json.Marshal(request)
	if err != nil || strings.Contains(string(encoded), `"coders"`) {
		t.Fatalf("schema-2 encoding = %s, %v", encoded, err)
	}
	for _, invalid := range []string{
		`{"schema_version":2,"name":"demo","repository":"example","mission":"Read.","coders":[{"model":"sonnet"}],"seats":[{"type":"lead","harness":"claude","model":"claude-opus-5-5"}],"launcher":"tmux"}`,
		`{"schema_version":2,"name":"demo","repository":"example","mission":"Read.","seats":[{"type":"coder","harness":"claude","model":"claude-opus-5-5"}],"launcher":"tmux"}`,
		`{"schema_version":2,"name":"demo","repository":"example","mission":"Read.","seats":[{"type":"lead","harness":"future","model":"model-1"}],"launcher":"tmux"}`,
		`{"schema_version":2,"name":"demo","repository":"example","mission":"Read.","seats":[{"type":"lead","harness":"claude","model":" claude-opus-5-5"}],"launcher":"tmux"}`,
		`{"schema_version":2,"name":"demo","repository":"example","mission":"Read.","seats":[{"type":"lead","harness":"claude","model":"claude-opus-5-5","role":"coder"}],"launcher":"tmux"}`,
		`{"schema_version":2,"name":"demo","repository":"example","mission":"Read.","seats":[{"type":"lead","harness":"claude","model":"claude-opus-5-5"}]}`,
	} {
		if _, err := DecodeTeamCreatePayload(invalid); err == nil {
			t.Fatalf("unsafe schema-2 payload accepted: %s", invalid)
		}
	}
}

func TestTeamCreateJournalReplaysCanonicalRequestAndRejectsEdits(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	id := fmt.Sprintf("A-%08x-0123456789ab", time.Now().UTC().Unix()/60)
	q := AnswerRequest{Action: ActionTeamCreate, ActionID: id,
		Payload: `{"schema_version":1,"name":"demo","repository":"example","mission":"Refine the handoff.","coders":[{"model":"haiku"}]}`}
	encoded, err := json.Marshal(map[string]string{"action": q.Action, "action_id": q.ActionID, "payload": q.Payload})
	if err != nil {
		t.Fatal(err)
	}
	decoded, ok := decodeAnswer(encoded)
	if !ok || decoded.Payload != q.Payload {
		t.Fatalf("action envelope = %#v, %t", decoded, ok)
	}
	withGeneration, err := json.Marshal(map[string]string{"action": q.Action, "action_id": q.ActionID, "payload": q.Payload, "generation": "generation-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := decodeAnswer(withGeneration); ok {
		t.Fatal("team.create accepted a launch generation")
	}
	for _, extra := range []map[string]string{{"item": "native-action"}, {"option": "abort"}} {
		envelope := map[string]string{"action": q.Action, "action_id": q.ActionID, "payload": q.Payload}
		for key, value := range extra {
			envelope[key] = value
		}
		raw, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := decodeAnswer(raw); ok {
			t.Fatalf("team.create accepted an unpaired launch choice: %s", raw)
		}
	}
	if _, found, err := store.ReserveOwnerAction(decoded, "setup-preview"); err != nil || found {
		t.Fatalf("reserve = %t, %v", found, err)
	}

	equivalent := decoded
	equivalent.Payload = `{"coders":[{"model":"haiku"}],"mission":"Refine the handoff.","repository":"example","name":"demo","schema_version":1}`
	record, found, err := store.LookupOwnerAction(equivalent)
	if err != nil || !found {
		t.Fatalf("canonical retry = %#v, %t, %v", record, found, err)
	}
	equivalent.Item, equivalent.Option = "action-id", "abort"
	if _, found, err := store.LookupOwnerAction(equivalent); err != nil || !found {
		t.Fatalf("choice lookup changed original request: %t, %v", found, err)
	}

	for _, change := range []struct{ from, to string }{{`"haiku"`, `"sonnet"`}, {"Refine the handoff.", "Changed Mission."}} {
		edited := decoded
		edited.Payload = strings.Replace(decoded.Payload, change.from, change.to, 1)
		if edited.Payload == decoded.Payload {
			t.Fatalf("test edit did not change the payload: %+v", change)
		}
		if _, found, err := store.ReserveOwnerAction(edited, "setup-preview"); !found || !errors.Is(err, ErrOwnerActionConflict) {
			t.Fatalf("edited request did not conflict: %t, %v", found, err)
		}
	}
	if _, ok := decodeAnswer([]byte(`{"action":"send.handle","action_id":"A-01234567-0123456789ab","handle":"worker","kind":"todo","text":"Do the work.","payload":"{}"}`)); ok {
		t.Fatal("legacy send accepted an unrelated payload")
	}
	if _, ok := decodeAnswer([]byte(`{"action":"dispatch.assign","action_id":"A-01234567-0123456789ab","item":"proj-r1","handle":"agy","payload":"{}"}`)); ok {
		t.Fatal("dispatch accepted an unrelated team payload")
	}
}
