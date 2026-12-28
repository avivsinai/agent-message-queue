package board

import (
	"net/http"
	"strings"
	"testing"
)

// signoffPageDigest returns the digest of the question that the rendered card
// carries, or an empty value when the page carries none.
func signoffPageDigest(t *testing.T, live *Live, item string) string {
	t.Helper()
	var page strings.Builder
	if err := writeLiveHTML(&page, live.model, "write-token", ""); err != nil {
		t.Fatal(err)
	}
	_, card, found := strings.Cut(page.String(), `data-question="`+item+`"`)
	if !found {
		t.Fatalf("the page has no card for %q", item)
	}
	tag, _, _ := strings.Cut(card, ">")
	_, digest, _ := strings.Cut(tag, `data-question-digest="`)
	digest, _, _ = strings.Cut(digest, `"`)
	return digest
}

// Bead agent-message-queue-e4lw.2: a question that changed after the page
// showed it could be signed while the owner still read the old text.
// Integrated review finding: the independently rendered Title must also bind.
func TestSignoffRefusesQuestionThatChangedAfterDisplay(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*OwnerItem)
	}{
		{name: "body", change: func(item *OwnerItem) { item.Body = "Delete the production database?" }},
		{name: "title", change: func(item *OwnerItem) { item.Title = "Deploy production?" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSignoffFixture(t)
			item := &f.live.model.Inbox.Items[0]
			item.Read = &Action{Command: "amq read --id opener"}
			item.Title = "Deploy staging?"
			item.Body = "Deploy build 41?"
			wire := signoffWire{Action: "answer", Item: "item", Option: "go", Expect: signoffPageDigest(t, f.live, "item")}
			if !validSHA256Digest(wire.Expect) {
				t.Fatalf("displayed question digest = %q", wire.Expect)
			}
			challenge := func() (int, string) {
				response := signoffPOST(f.live, "signoff/challenge", wire, "localhost:1234", "http://localhost:1234", "write-token")
				return response.Code, response.Body.String()
			}
			if code, body := challenge(); code != http.StatusOK {
				t.Fatalf("displayed question: HTTP %d %s", code, body)
			}
			tc.change(item)
			if code, body := challenge(); code != http.StatusConflict || !strings.Contains(body, "changed") {
				t.Fatalf("changed question: HTTP %d %s", code, body)
			}
		})
	}
}
