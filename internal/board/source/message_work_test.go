package source

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// PR #3169 review: same-work claims from message subjects contest a PR's
// explicit tracker link and union unrelated PRs. Subject URLs stay related;
// Flow uses that relation to suppress a duplicate message-only card.
func TestAgentReviewRequestPRSubjectStaysRelated(t *testing.T) {
	data := []byte(`{
		"schema":"amq/thread-open/v1",
		"obligations":[{
			"key":"s1/message-1/reviewer",
			"thread":"p2p/lead__reviewer",
			"opener":{
				"id":"message-1","kind":"review_request","from":"lead","to":["reviewer"],
				"subject":"Review https://github.com/example/repo/pull/12",
				"created":"2026-12-30T10:00:00Z"
			},
			"owed_by":{"session":"s1","handle":"reviewer"},
			"owed_by_kind":"agent",
			"owed_to":{"session":"s1","handle":"lead"},
			"state":"pending"
		}]
	}`)
	facts, err := parseThreadOpen(data)
	if err != nil {
		t.Fatal(err)
	}
	items := facts.Items
	if len(items) != 1 || len(items[0].Relations) != 1 {
		t.Fatalf("items = %+v", items)
	}
	if got := items[0].Relations[0].Kind; got != board.RelationRelated {
		t.Fatalf("PR subject relation = %q, want %q", got, board.RelationRelated)
	}
}
