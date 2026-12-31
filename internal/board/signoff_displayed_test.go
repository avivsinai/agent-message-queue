package board

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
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

func signoffIssueDisplayed(t *testing.T, f *signoffFixture, option string) signoffIssued {
	t.Helper()
	expect := signoffPageDigest(t, f.live, "item")
	if !validSHA256Digest(expect) {
		t.Fatalf("displayed question digest = %q", expect)
	}
	response := signoffPOST(f.live, "signoff/challenge", signoffWire{Action: "answer", Item: "item", Option: option, Expect: expect}, "localhost:1234", "http://localhost:1234", "write-token")
	if response.Code != http.StatusOK {
		t.Fatalf("displayed question challenge: HTTP %d %s", response.Code, response.Body.String())
	}
	var fields signoffFields
	if err := json.NewDecoder(response.Body).Decode(&fields); err != nil {
		t.Fatal(err)
	}
	return signoffIssued{Nonce: fields["nonce"], Challenge: fields["challenge"], CredentialID: fields["credential_id"], RPID: fields["rp_id"], Expect: expect}
}

// Bead agent-message-queue-e4lw.2, second exact-head review: privacy masking
// changed the page digest, so an unchanged project-path question was refused.
func TestSignoffSignsUnchangedDisplayedQuestion(t *testing.T) {
	for _, tc := range []struct {
		name string
		root string
		body string
	}{
		{name: "plain", body: "Deploy build 41?"},
		{name: "project folder", root: "/work/project", body: "Delete /work/project/build now?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSignoffFixture(t)
			f.live.model.Dir = tc.root
			item := &f.live.model.Inbox.Items[0]
			item.Read = &Action{Command: "amq read --id opener"}
			item.Title = "Deploy staging?"
			item.Body = tc.body
			issued := signoffIssueDisplayed(t, f, "go")
			response := f.answer(issued, "go", f.key.CredentialID, f.private, "http://localhost:1234", "localhost", 0x05)
			if response.Code != http.StatusOK || f.count() != 1 {
				t.Fatalf("unchanged displayed answer: HTTP %d %s submissions=%d", response.Code, response.Body.String(), f.count())
			}
		})
	}
}

// Bead agent-message-queue-e4lw.2: a question that changed after the page
// showed it could be signed while the owner still read the old text. Exact-head
// review findings added Title and the remaining displayed guidance and links.
func TestSignoffRefusesQuestionThatChangedAfterDisplay(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*OwnerItem)
	}{
		{name: "body", change: func(item *OwnerItem) { item.Body = "Delete the production database?" }},
		{name: "title", change: func(item *OwnerItem) { item.Title = "Deploy production?" }},
		{name: "recommended", change: func(item *OwnerItem) { item.Recommended = "stop" }},
		{name: "why", change: func(item *OwnerItem) { item.Why = "The release is urgent." }},
		{name: "look for", change: func(item *OwnerItem) { item.LookFor = "The rollback risk." }},
		{name: "if later", change: func(item *OwnerItem) { item.IfLater = "The change ships automatically." }},
		{name: "body cut", change: func(item *OwnerItem) { item.BodyCut = true }},
		{name: "link label", change: func(item *OwnerItem) { item.Links[0].Label = "Production deploy" }},
		{name: "link URL", change: func(item *OwnerItem) { item.Links[0].URL = "https://production.example/deploy" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSignoffFixture(t)
			item := &f.live.model.Inbox.Items[0]
			item.Read = &Action{Command: "amq read --id opener"}
			item.Title = "Deploy staging?"
			item.Body = "Deploy build 41?"
			item.Summary = "Deploy the tested build."
			item.Recommended = "go"
			item.Why = "The checks passed."
			item.LookFor = "The release window."
			item.IfLater = "The build expires."
			item.Links = []format.Link{{Label: "Build", URL: "https://build.example/41"}}
			wire := signoffWire{Action: "answer", Item: "item", Option: "go", Expect: signoffPageDigest(t, f.live, "item")}
			challenge := func() (int, string) {
				response := signoffPOST(f.live, "signoff/challenge", wire, "localhost:1234", "http://localhost:1234", "write-token")
				return response.Code, response.Body.String()
			}
			// A base without a page digest must reach the changed-question check:
			// its 200 there is the regression, not the empty digest itself.
			if wire.Expect != "" {
				if !validSHA256Digest(wire.Expect) {
					t.Fatalf("displayed question digest = %q", wire.Expect)
				}
				if code, body := challenge(); code != http.StatusOK {
					t.Fatalf("displayed question: HTTP %d %s", code, body)
				}
			}
			tc.change(item)
			// The outcome code, not the words, tells the page to offer no Try again.
			if code, body := challenge(); code != http.StatusConflict || !strings.Contains(body, `"outcome":"changed"`) {
				t.Fatalf("changed question: HTTP %d %s", code, body)
			}
		})
	}
}
