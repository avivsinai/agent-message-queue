package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

// writeOwnerReport puts one status for the owner in the fixture's mailbox and
// returns its board key. edit changes the message, raw its written bytes.
func (f *answerFixture) writeOwnerReport(t *testing.T, edit func(*format.Message), raw func(string) string) string {
	t.Helper()
	id, err := format.NewMessageID(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	message := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: "asker", To: []string{"user"}, Thread: "reports",
		Subject: "Build report", Created: time.Now().UTC().Format(time.RFC3339Nano), Kind: format.KindStatus}, Body: "Built."}
	if edit != nil {
		edit(&message)
	}
	data, err := message.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if raw != nil {
		data = []byte(raw(string(data)))
	}
	base := filepath.Dir(f.rootDir)
	if err := os.WriteFile(filepath.Join(base, "owner", "agents", "user", "inbox", "new", id+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return base + "#" + id
}

func (f *answerFixture) postMessages(t *testing.T, action string, keys ...string) (int, string) {
	t.Helper()
	public := []string{}
	for _, key := range keys {
		public = append(public, f.model.PublicMessageKey(key))
	}
	payload, err := json.Marshal(map[string]any{"keys": public})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{"action": action, "payload": string(payload)})
	if err != nil {
		t.Fatal(err)
	}
	response := f.serve(f.request(string(body)))
	return response.Code, response.Body.String()
}

// One press dismisses the messages that the row showed. A message with the
// same subject that came later stays, and Bring back clears the mark of the
// messages it names and nothing else.
func TestOwnerDismissesShownMessagesAndBringsOneBack(t *testing.T) {
	t.Parallel()
	var first, second, later string
	f := newAnswerFixture(t, buildAnswerCLI(t), "", func(f *answerFixture) {
		first, second, later = f.writeOwnerReport(t, nil, nil), f.writeOwnerReport(t, nil, nil), f.writeOwnerReport(t, nil, nil)
	})
	if _, err := f.store.Apply(t.Context(), board.OwnerAction{Kind: "cancel", Scope: "action", MessageKey: first}); err != nil {
		t.Fatal(err)
	}
	want := func(action string, keys []string, dismissed ...string) {
		t.Helper()
		if code, body := f.postMessages(t, action, keys...); code != http.StatusOK {
			t.Fatalf("%s: HTTP %d: %s", action, code, body)
		}
		state, err := f.store.ReadContext(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(state.Dismissed) != len(dismissed) || !state.ActionCancelled[first] || len(state.Messages[later].ID) == 0 {
			t.Fatalf("%s: dismissed = %v, cancelled = %v, want dismissed %v", action, state.Dismissed, state.ActionCancelled, dismissed)
		}
		for _, key := range dismissed {
			if !state.Dismissed[key] {
				t.Fatalf("%s: %s is not dismissed: %v", action, key, state.Dismissed)
			}
		}
	}
	want(board.ActionDismissMessages, []string{first, second}, first, second)
	want(board.ActionRestoreMessages, []string{first}, second)
}

// The server refuses every message that can still need the owner, whatever
// the page sends. One refused message in the list leaves the others open.
func TestDismissRefusesMessagesThatCanNeedTheOwner(t *testing.T) {
	t.Parallel()
	kind := func(kind string) func(*format.Message) {
		return func(m *format.Message) { m.Header.Kind = kind }
	}
	inAnHour := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	decision := map[string]any{"decision": map[string]any{"options": []any{map[string]any{"label": "Today"}, map[string]any{"label": "Later"}}}}
	cases := []struct {
		name string
		edit func(*format.Message)
		raw  func(string) string
		key  string
	}{
		{name: "question", edit: kind(format.KindQuestion)},
		{name: "review request", edit: kind(format.KindReviewRequest)},
		{name: "no kind", edit: kind("")},
		{name: "status with a decision", edit: func(m *format.Message) { m.Header.Context = decision }},
		{name: "status with an unclear context", edit: func(m *format.Message) { m.Header.Context = map[string]any{"one": 1, "two": 2} },
			raw: func(s string) string { return strings.Replace(s, `"two"`, `"one"`, 1) }},
		{name: "status that expects a reply", edit: func(m *format.Message) { m.Header.ReplyBy = inAnHour }},
		{name: "status that expects news", edit: func(m *format.Message) { m.Header.NewsBy = inAnHour }},
		{name: "notice of a waiting prompt", edit: func(m *format.Message) { m.Header.Subject = "Floor: " + string(board.ProblemSeatWaitsOnDialog) }},
		{name: "notice of a waiting prompt under another subject", edit: func(m *format.Message) { m.Header.Context = map[string]any{"floor_incident": "prompt"} }},
		{name: "status from the owner", edit: func(m *format.Message) { m.Header.From = "user" }},
		{name: "unknown message", key: "missing"},
		{name: "message named twice", key: "twice"},
		{name: "no message", key: "none"},
	}
	var plain string
	f := newAnswerFixture(t, buildAnswerCLI(t), "", func(f *answerFixture) {
		plain = f.writeOwnerReport(t, nil, nil)
		for i := range cases {
			if cases[i].key == "" {
				cases[i].key = f.writeOwnerReport(t, cases[i].edit, cases[i].raw)
			}
		}
	})
	before, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			keys, want := []string{plain, tc.key}, http.StatusConflict
			switch tc.key {
			case "missing":
				keys[1] = plain + "x"
			case "twice":
				keys[1], want = plain, http.StatusBadRequest
			case "none":
				keys, want = nil, http.StatusBadRequest
			default:
				if _, ok := before.Messages[tc.key]; !ok {
					t.Fatal("the board did not read the message")
				}
			}
			code, body := f.postMessages(t, board.ActionDismissMessages, keys...)
			after, err := f.store.ReadContext(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if code != want || after.Generation != before.Generation || len(after.Dismissed) != 0 {
				t.Fatalf("HTTP %d (want %d), generation %d to %d, dismissed %v: %s", code, want, before.Generation, after.Generation, after.Dismissed, body)
			}
			if want == http.StatusConflict && tc.key != "missing" && !strings.Contains(body, board.ErrMessageNotPlain.Error()) {
				t.Fatalf("the refusal does not say why: %s", body)
			}
		})
	}
}
