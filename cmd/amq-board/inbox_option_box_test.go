package main

import (
	"bytes"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// The live page offers each option as a choice of the card's radio group. The
// request that the page's Send button posts for the chosen option (the card's
// question key and the option's label, both read from the served card)
// delivers that answer through the real CLI. The board package runs the page
// script from the choice to this request.
func TestOwnerOptionChoiceSendsTheOptionAnswer(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	page := f.serve(httptest.NewRequest("GET", "http://"+actionHost+"/read/", nil)).Body.String()

	token := regexp.MustCompile(`<section class="view view-inbox" id="inbox" data-write-token="([^"]+)"`).FindStringSubmatch(page)
	if token == nil {
		t.Fatal("live Inbox has no write token")
	}
	var question, card string
	for _, match := range regexp.MustCompile(`(?s)<article [^>]*data-question="([^"]+)".*?</article>`).FindAllStringSubmatch(page, -1) {
		if key := html.UnescapeString(match[1]); strings.HasSuffix(key, "#"+f.opener) {
			question, card = key, match[0]
		}
	}
	if question == "" {
		t.Fatal("live Inbox has no answerable card for the question")
	}
	choice := regexp.MustCompile(`(?s)<label class="option"><input type="radio" name="[^"]+" data-option="(Later)" data-letter="B"[^>]* disabled>(.*?)</label>`).FindStringSubmatch(card)
	if choice == nil {
		t.Fatal("the card has no radio choice for Later, disabled until the live page enables it")
	}
	if words := strings.Join(strings.Fields(html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(choice[2], " "))), " "); words != "B Later" {
		t.Fatalf("choice words = %q, want %q", words, "B Later")
	}
	if !strings.Contains(card, `data-answer disabled>Choose an answer</button>`) {
		t.Fatal("the card has no Send button that waits for a choice")
	}

	body, err := json.Marshal(map[string]string{"action": "answer", "item": question, "option": html.UnescapeString(choice[1])})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "http://"+actionHost+"/read/actions", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-AMQ-Write-Token", html.UnescapeString(token[1]))
	r.Header.Set("Origin", "http://"+actionHost)
	w := f.serve(r)
	var reply board.AnswerResult
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || w.Code != http.StatusOK {
		t.Fatalf("option answer: HTTP %d %s", w.Code, w.Body.String())
	}
	entries := f.answers(t)
	if len(entries) != 1 {
		t.Fatalf("delivered %d answers, want 1", len(entries))
	}
	e := entries[0]
	if reply.Recipient != "asker" || reply.ID != e.ID || e.From != "user" || !slices.Equal(e.To, []string{"asker"}) || e.Thread != "publish" || !slices.Equal(e.Refs, []string{f.opener}) || strings.TrimSuffix(e.Body, "\n") != "Later" {
		t.Fatalf("reply %+v, delivered %+v", reply, e)
	}

	var static bytes.Buffer
	if err := board.WriteHTML(&static, f.model, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(static.String(), `<input type="radio"`) || !strings.Contains(static.String(), `<div class="option"><span class="option-head">B · Later</span>`) {
		t.Fatal("read-only page must show the Later box as text, not as a choice")
	}
}
