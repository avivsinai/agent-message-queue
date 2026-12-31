package board

import (
	"encoding/json"
	"testing"
	"time"
)

// A refusal that the page must not offer again names its outcome. The page
// decides by this code, never by the words of the reason: a closed question
// folds the card, and a changed one says "The question changed. Reload the
// page." with no Try again.
func TestRefusedAnswerNamesAClosedAndAChangedQuestion(t *testing.T) {
	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Small fix"},{"label":"Full rewrite"}]}}`), &ask.Context); err != nil {
		t.Fatal(err)
	}
	inbox := requestSnapshot(ask).Project(DefaultConfig(), requestNow, "test").Inbox
	item := inbox.Items[0].ID
	for _, tc := range []struct {
		name, outcome string
		request       AnswerRequest
	}{
		{name: "an option that the question has", request: AnswerRequest{Action: "answer", Item: item, Option: "Small fix"}},
		{name: "an option that the question no longer has", outcome: "changed", request: AnswerRequest{Action: "answer", Item: item, Option: "Medium fix"}},
		{name: "a question that is no longer open", outcome: "closed", request: AnswerRequest{Action: "answer", Item: "gone", Option: "Small fix"}},
	} {
		_, _, err := tc.request.Select(inbox)
		if (err == nil) != (tc.outcome == "") {
			t.Errorf("%s: Select = %v", tc.name, err)
			continue
		}
		if err != nil && RefusedAnswer(err).Outcome != tc.outcome {
			t.Errorf("%s: outcome = %q, want %q (%v)", tc.name, RefusedAnswer(err).Outcome, tc.outcome, err)
		}
	}
}
