package gate

import "testing"

func TestForgeAPIClassifiesImplicitWrites(t *testing.T) {
	// Regression: the last data flag used to erase an earlier write method,
	// and a data flag without -X incorrectly looked like a read-only API call.
	for _, command := range []string{
		"gh api repos/example/project/pulls/42/reviews -f event=APPROVE",
		"gh api repos/example/project/pulls/42/reviews -F event=APPROVE",
		"gh api repos/example/project/pulls/42/reviews --field event=APPROVE",
		"gh api repos/example/project/pulls/42/reviews --raw-field body=ok",
		"gh api repos/example/project/pulls/42/reviews --input payload.json",
		"gh api graphql -f query=mutation",
		"glab api projects/42/merge_requests/7/merge -f squash=true",
		"gh api --method POST repos/example/project/issues -f body=hello",
		"gh api --method POST repos/example/project/issues --method GET --field body=hello",
		"gh api --method UNKNOWN repos/example/project/issues",
	} {
		t.Run(command, func(t *testing.T) {
			result, err := Decide(Policy{Enabled: true}, actionFacts(command))
			if err != nil || result.Decision != Ask || result.Action != "forge_write_api" {
				t.Fatalf("Decide() = %+v, %v; want forge_write_api ask", result, err)
			}
		})
	}
	for _, command := range []string{
		"gh api repos/example/project/issues",
		"gh api --method GET repos/example/project/issues -f state=closed",
		"gh api -XGET repos/example/project/issues",
		"gh api --method HEAD repos/example/project/issues",
	} {
		t.Run("allow "+command, func(t *testing.T) {
			result, err := Decide(Policy{Enabled: true}, actionFacts(command))
			if err != nil || result.Decision != Allow {
				t.Fatalf("Decide() = %+v, %v; want read-only allow", result, err)
			}
		})
	}
}
