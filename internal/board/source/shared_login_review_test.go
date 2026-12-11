package source_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

// Review defect: same-login reviews need explicit seat attribution; a plain
// author comment is not independent review evidence.
func TestGitHubSharedLoginReviewProvenance(t *testing.T) {
	const (
		head = "4d1bfdf2d59a20fe58c9992fba32930c1d722bc5"
		old  = "9999999999999999999999999999999999999999"
	)
	build := func(body, commit string) board.Item {
		payload := map[string]any{"data": map[string]any{
			"viewer": map[string]any{"login": "shared"},
			"r0": map[string]any{
				"pullRequests": map[string]any{"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{map[string]any{
					"number": 42, "title": "Shared login review", "url": "https://github.com/octo/demo/pull/42",
					"author": map[string]any{"login": "shared"}, "reviewDecision": "REVIEW_REQUIRED",
					"reviewRequests": map[string]any{"totalCount": 0, "nodes": []any{}},
					"reviews": map[string]any{
						"totalCount": 1, "pageInfo": map[string]any{"hasPreviousPage": false},
						"nodes": []any{map[string]any{
							"state": "COMMENTED", "databaseId": 1, "body": body,
							"author": map[string]any{"login": "shared"}, "commit": map[string]any{"oid": commit},
						}},
					},
					"commits": map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": head}}}},
				}}},
				"issues": map[string]any{"totalCount": 0, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}},
				"merged": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}},
				"closed": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}},
			},
			"attention": map[string]any{"issueCount": 0, "pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}},
		}}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		result := source.GitHub{}.Build(raw, []string{"octo/demo"}, time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC), nil)
		if result.Status != board.StatusOK || len(result.Items) != 1 {
			t.Fatalf("GitHub result = status %s, items %+v, detail %q", result.Status, result.Items, result.Detail)
		}
		return result.Items[0]
	}
	facts := func(item board.Item) map[string][]board.Evidence {
		out := map[string][]board.Evidence{}
		for _, evidence := range item.Evidence {
			out[evidence.Field] = append(out[evidence.Field], evidence)
		}
		return out
	}

	t.Run("attributed exact-head review names the seat without approving", func(t *testing.T) {
		got := facts(build("GO on `"+head+"` (exact-head review by `agy`).", head))
		if len(got["sharedLoginReview"]) != 1 || got["sharedLoginReview"][0].Text != "agy" || got["sharedLoginReview"][0].Value != head {
			t.Fatalf("shared-login evidence = %+v", got["sharedLoginReview"])
		}
		if len(got["submittedReviews"]) != 1 || got["submittedReviews"][0].Value != "1" || got["reviewDecision"][0].Value != "REVIEW_REQUIRED" {
			t.Fatalf("review evidence = %+v", got)
		}
	})

	for _, row := range []struct {
		name, body, commit string
	}{
		{name: "unattributed author comment", body: "GO on " + head, commit: head},
		{name: "old-head attribution", body: "exact-head review by `agy`", commit: old},
		{name: "unverifiable seat", body: fmt.Sprintf("exact-head review by `%s`", "not a seat"), commit: head},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := facts(build(row.body, row.commit))
			if len(got["sharedLoginReview"]) != 0 {
				t.Fatalf("non-qualifying review produced evidence: %+v", got["sharedLoginReview"])
			}
			wantSubmitted := "0"
			if row.name == "old-head attribution" {
				wantSubmitted = "1"
			}
			if len(got["submittedReviews"]) != 1 || got["submittedReviews"][0].Value != wantSubmitted {
				t.Fatalf("submitted review evidence = %+v, want %s", got["submittedReviews"], wantSubmitted)
			}
		})
	}
}
