package board

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestOwnerAuditReviewMatchesOnlyTheExactEvent(t *testing.T) {
	f := newOwnerAuditFixture(t)
	eventID := ownerAuditMessageID(1)
	f.reviewedVerdict(eventID, "demo-1", "pass", "2026-01-01T00:00:00Z", 2)
	batch, ok := f.state.SelectOwnerAuditBatch(1)
	if !ok {
		t.Fatal("no batch")
	}
	batch.review = f.state.reviewForAudit(batch)
	if batch.review == nil || batch.review.Body != "private review text" {
		t.Fatalf("matched review = %#v", batch.review)
	}
	encoded, err := json.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "private review text") || strings.Contains(string(encoded), f.root) {
		t.Fatalf("private source escaped into batch JSON: %s", encoded)
	}
	wrongTask, wrongIndex := batch, batch
	wrongTask.Task = "other"
	wrongIndex.Findings = append([]OwnerAuditBatchFinding(nil), batch.Findings...)
	wrongIndex.Findings[0].Index = 3
	if f.state.reviewForAudit(wrongTask) != nil || f.state.reviewForAudit(wrongIndex) != nil {
		t.Fatal("mismatched task or index linked a review")
	}
	wrongSummary := batch
	wrongSummary.Findings = append([]OwnerAuditBatchFinding(nil), batch.Findings...)
	wrongSummary.Findings[0].Summary = "Different summary text."
	if f.state.reviewForAudit(wrongSummary) != nil {
		t.Fatal("mismatched summary linked a review")
	}
	source := f.state.Messages[f.root+"#"+eventID]
	source.Root = f.root + "/alpha"
	source.Session = "alpha"
	f.state.Messages[source.Key] = source
	batch.root, batch.Session = source.Root, source.Session
	foreign := batch
	foreign.root = f.root + "/beta"
	foreign.Session = "beta"
	if f.state.reviewForAudit(foreign) != nil || f.state.ownerAuditReviewVerdict(foreign) != "" {
		t.Fatal("a question session root linked a review or verdict from another session")
	}
	duplicate := source
	duplicate.Root = f.root + "/beta"
	duplicate.Session = "beta"
	duplicate.Key = duplicate.Root + "#" + eventID
	duplicate.Body = "beta review"
	f.state.Messages[duplicate.Key] = duplicate
	alphaReview, betaReview := f.state.reviewForAudit(batch), f.state.reviewForAudit(foreign)
	if alphaReview == nil || alphaReview.Root != batch.root || betaReview == nil || betaReview.Root != foreign.root || betaReview.Body != "beta review" {
		t.Fatal("identical IDs in alpha and beta crossed session roots")
	}
	sameSessionDuplicate := source
	sameSessionDuplicate.Key = source.Root + "#duplicate-" + eventID
	f.state.Messages[sameSessionDuplicate.Key] = sameSessionDuplicate
	if f.state.reviewForAudit(batch) != nil {
		t.Fatal("a duplicate reviewed ID in one session must fail closed")
	}
}

// Mutant M14: an ID/thread/sender match outside the owing session is not the opener.
func TestOwnerAuditOpenerRequiresOwingSession(t *testing.T) {
	state := Snapshot{Messages: map[string]Message{"base#batch": {Root: "alpha", Session: "alpha", ID: "batch", Thread: "audit", From: "lead"}}}
	ob := &thread.Obligation{Owner: thread.Participant{Session: "owner"}, Opener: &thread.Entry{ID: "batch", Thread: "audit", From: "lead"}}
	if _, found := state.ownerAuditOpener(ob); found {
		t.Fatal("an opener from another session matched the owner obligation")
	}
}

func TestOwnerAuditReviewRouteBindsSession(t *testing.T) {
	finding := []OwnerAuditBatchFinding{{Index: 0, Severity: "high", Miss: "X1", InBrief: true}}
	alpha := OwnerAuditBatch{Version: 1, Task: "task-a", ReviewedEvent: "shared-event", Session: "alpha", Findings: finding,
		review: &Message{Subject: "Alpha review", Body: "alpha private review"}}
	beta := OwnerAuditBatch{Version: 1, Task: "task-b", ReviewedEvent: "shared-event", Session: "beta", Findings: finding,
		review: &Message{Subject: "Beta review", Body: "beta private review"}}
	alphaPage := buildInboxItem(OwnerItem{ID: "alpha", Audit: &alpha}, time.Time{})
	betaPage := buildInboxItem(OwnerItem{ID: "beta", Audit: &beta}, time.Time{})
	if alphaPage.Audit.Findings[0].Link == betaPage.Audit.Findings[0].Link {
		t.Fatal("reviews in different sessions share one route")
	}
	live := Live{model: Model{Inbox: Inbox{Items: []OwnerItem{{ID: "alpha", Audit: &alpha}, {ID: "beta", Audit: &beta}}}}}
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/read/"+betaPage.Audit.Findings[0].Link, nil)
	live.writeOwnerAuditReview(response, request)
	body := response.Body.String()
	if response.Code != http.StatusOK || !strings.Contains(body, "beta private review") || strings.Contains(body, "alpha private review") {
		t.Fatalf("session-bound review route returned the wrong body: code=%d", response.Code)
	}
	for _, path := range []string{"review?event=shared-event", "review?event=shared-event&session=beta&event=duplicate"} {
		refused := httptest.NewRecorder()
		live.writeOwnerAuditReview(refused, httptest.NewRequest(http.MethodGet, "/read/"+path, nil))
		if refused.Code != http.StatusNotFound {
			t.Fatalf("invalid review query %q returned %d", path, refused.Code)
		}
	}
	live.model.Inbox.Items = append(live.model.Inbox.Items, OwnerItem{ID: "beta-duplicate", Audit: &beta})
	ambiguous := httptest.NewRecorder()
	live.writeOwnerAuditReview(ambiguous, httptest.NewRequest(http.MethodGet, "/read/"+betaPage.Audit.Findings[0].Link, nil))
	if ambiguous.Code != http.StatusNotFound {
		t.Fatalf("ambiguous review route returned %d", ambiguous.Code)
	}
}

func TestOwnerAuditRefusesMissingReviewEvidence(t *testing.T) {
	f := newOwnerAuditFixture(t)
	eventID := ownerAuditMessageID(1)
	f.reviewedVerdict(eventID, "demo-1", "pass", "2026-01-01T00:00:00Z", 2)
	batch, _ := f.state.SelectOwnerAuditBatch(2)
	message := f.state.Messages[f.root+"#"+eventID]
	message.Body = " \n"
	f.state.Messages[message.Key] = message
	if f.state.reviewForAudit(batch) != nil {
		t.Fatal("a bodyless source must not present a review link")
	}
}

func TestOwnerAuditHistoryIncompleteIsNotDue(t *testing.T) {
	f := newOwnerAuditFixture(t)
	f.reviewedVerdict(ownerAuditMessageID(1), "demo-1", "pass", "2026-01-01T00:00:00Z", 1)
	f.state.Input.Results = []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK, Coverage: Coverage{Truncated: 1}}}}
	cfg := DefaultConfig()
	cfg.OwnerAudit.Enabled = true
	decision, batch := f.state.OwnerAuditGate(cfg, time.Time{})
	if decision.Due || decision.Reason != "history_incomplete" || batch.Task != "" {
		t.Fatalf("incomplete history = %+v, %#v", decision, batch)
	}
}

func TestOwnerAuditReviewPageEscapesBodyAndPreservesLines(t *testing.T) {
	// Observed defect agent-message-queue-ltez: the template writes the "+" of a numeric zone name as &#43;.
	old := time.Local
	time.Local = time.FixedZone("+14", 14*60*60)
	t.Cleanup(func() { time.Local = old })
	var page strings.Builder
	if err := writeOwnerAuditReviewPage(&page, Message{Subject: "A fix <script>alert(1)</script>", Created: "2026-12-10T03:48:06.553609Z", Body: "First <script>alert(2)</script>\nSecond line"}); err != nil {
		t.Fatal(err)
	}
	text := page.String()
	for _, bad := range []string{"<script>alert(1)</script>", "<script>alert(2)</script>"} {
		if strings.Contains(text, bad) {
			t.Fatalf("unescaped review content: %s", bad)
		}
	}
	if !strings.Contains(text, "First &lt;script&gt;alert(2)&lt;/script&gt;\nSecond line") || !strings.Contains(text, `href="./#inbox"`) {
		t.Fatalf("review page lost text or navigation: %s", text)
	}
	if strings.Contains(text, ">2026-12-10T03:48:06.553609Z</time>") || !strings.Contains(text, ">Dec 10, 17:48 &#43;14</time>") {
		t.Fatalf("review page shows an unformatted timestamp: %s", text)
	}
}
