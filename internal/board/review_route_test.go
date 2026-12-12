package board

import (
	"strings"
	"testing"
)

func TestReviewRequestBodyLinksOnlyKnownPriorReview(t *testing.T) {
	previous := "4d1bfdf2d59a20fe58c9992fba32930c1d722bc5"
	head := "1234567890123456789012345678901234567890"
	card := radarCard(head, "REVIEW_REQUIRED", "SUCCESS")
	item := card.Items[0]
	pr, ok := radarFromItem(item)
	if !ok {
		t.Fatal("fixture is not a pull request")
	}
	for _, test := range []struct {
		name, previous string
		wantLink       bool
	}{
		{name: "prior submitted review", previous: previous, wantLink: true},
		{name: "no prior review", previous: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			pr.previousReview = test.previous
			body := reviewRequestBody(pr, "")
			link := "https://github.com/demo/project/compare/" + previous + ".." + head
			if !test.wantLink && strings.Contains(body, "/compare/") {
				t.Fatalf("review body contains a compare link without prior review evidence: %s", body)
			}
			if strings.Contains(body, link) != test.wantLink {
				t.Fatalf("review body compare link presence = %v, want %v: %s", !test.wantLink, test.wantLink, body)
			}
			if test.wantLink && !strings.Contains(body, "Changes since last review (includes base changes): "+link) {
				t.Fatalf("review body does not describe the compare range: %s", body)
			}
		})
	}
}
