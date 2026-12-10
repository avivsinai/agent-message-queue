package actiongate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestBoundedSummaryRedactsCredentialsIdempotently(t *testing.T) {
	for _, test := range []struct {
		name, input, want string
	}{
		{name: "URL credentials", input: "git push https://user:fixture-secret@host/o/r.git", want: "git push https://***@host/o/r.git"},
		{name: "URL query token", input: "https://host/x?access_token=fixture-secret&mode=full", want: "https://host/x?access_token=***&mode=full"},
		{name: "authorization short flag", input: `gh api -H 'Authorization: Bearer ` + testenv.FakeToken("", 14) + `' --repo owner/repo`, want: `gh api -H 'Authorization: ***' --repo owner/repo`},
		{name: "authorization long flag", input: `gh api --header="Authorization: Bearer ` + testenv.FakeToken("", 14) + `" --repo owner/repo`, want: `gh api --header="Authorization: ***" --repo owner/repo`},
		{name: "password flag", input: "tool --password " + testenv.FakeToken("", 20), want: "tool --password ***"},
		{name: "quoted token flag", input: "tool --token='" + testenv.FakeToken("", 8) + " " + testenv.FakeToken("", 8) + "'", want: "tool --token=***"},
		{name: "environment assignment", input: "GH_TOKEN=fixture-secret gh pr merge 42", want: "GH_TOKEN=*** gh pr merge 42"},
		{name: "quoted environment assignment", input: `GITHUB_TOKEN="fixture secret" gh pr merge 42`, want: `GITHUB_TOKEN=*** gh pr merge 42`},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := boundedSummary(test.input)
			if got != test.want || !validSummary(got) || boundedSummary(got) != got {
				t.Fatalf("summary = %q, want %q", got, test.want)
			}
		})
	}
}

func TestTokenPushCredentialsNeverEnterStateBeforeLengthLimit(t *testing.T) {
	s := newTestStore(t)
	secret := strings.Repeat("fixture-secret-value-", 24)
	call := classified("token-target")
	command := "git push https://user:" + secret + "@host/o/r.git HEAD"
	input, err := json.Marshal(map[string]any{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	call.Facts.ToolInput = input
	call.Match, _ = gate.Decide(call.Policy, call.Facts)
	first, err := s.Prepare(call, testTime)
	if err != nil || first.RequestID == "" {
		t.Fatal(first, err)
	}
	view, err := s.View(first.RequestID, testTime)
	if err != nil {
		t.Fatal(err)
	}
	want := "git push https://***@host/o/r.git"
	if view.Target != want || !validSummary(view.Target) {
		t.Fatalf("stored target = %q, want %q", view.Target, want)
	}
	raw, err := os.ReadFile(filepath.Join(s.root.Base(), "extensions", "actiongate", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) || strings.Contains(string(raw), "fixture-secret-value") {
		t.Fatal("URL credentials entered approval state")
	}
}
