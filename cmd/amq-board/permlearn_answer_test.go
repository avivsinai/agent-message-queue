package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// Regression: an ordinary board reply suppresses the phone question without
// recording a permission-learning decision. Refuse it at the POST boundary.
func TestPermissionLearningAnswerPostRefused(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "permlearn")
	if len(f.model.Inbox.Items) != 1 {
		t.Fatalf("inbox = %+v", f.model.Inbox.Items)
	}
	response := f.serve(f.request(`{"action":"answer","item":"$ITEM","option":"Today"}`))
	var result struct{ Reason string }
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusConflict || !strings.Contains(result.Reason, "Answer on the phone") || !strings.Contains(result.Reason, "amq permissions decide <key> block") {
		t.Fatalf("response = %d %s", response.Code, response.Body.String())
	}
	if answers := f.answers(t); len(answers) != 0 {
		t.Fatalf("refused answer produced mail: %+v", answers)
	}
}
