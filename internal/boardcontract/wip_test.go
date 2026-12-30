package boardcontract

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestParseWIPProfile(t *testing.T) {
	for raw, want := range map[string]string{"": "", "null": "", `""`: "", `"steady"`: "steady", `"aggressive"`: "aggressive", `"max"`: "max"} {
		got, err := ParseWIPProfile(json.RawMessage(raw))
		if err != nil || (got == nil) != (want == "") || got != nil && got.Name != want {
			t.Errorf("%s: got %+v, %v, want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{`2`, `"fast"`, `"Max"`, `{}`} {
		if got, err := ParseWIPProfile(json.RawMessage(raw)); err == nil || got != nil {
			t.Errorf("%s: got %+v, want a refusal", raw, got)
		}
	}
}

func wipProfile(t *testing.T, name string) WIPProfile {
	t.Helper()
	p, err := ParseWIPProfile(json.RawMessage(`"` + name + `"`))
	if err != nil {
		t.Fatal(err)
	}
	return *p
}

func TestSeatHoldComparesTasksWithTheProfileLimit(t *testing.T) {
	tasks := []string{"demo-c", "demo-a", "demo-b"}
	for name, limit := range map[string]int{"steady": 1, "aggressive": 2, "max": 3} {
		p := wipProfile(t, name)
		if got := p.SeatHold("builder", tasks[:limit-1], nil); got != "" {
			t.Errorf("%s below its limit: %s", name, got)
		}
		if p.SeatHold("builder", tasks[:limit], nil) == "" {
			t.Errorf("%s admits a task at its limit %d", name, limit)
		}
	}
	const want = "HOLD builder 3 >= 2 per worker * 1 worker = 2 [demo-a, demo-b (stale), demo-c]"
	if got := wipProfile(t, "aggressive").SeatHold("builder", tasks, []string{"demo-b"}); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestReviewHold(t *testing.T) {
	reviews := func(n int) []WIPReview {
		out := make([]WIPReview, n)
		for i := range out {
			out[i] = WIPReview{PR: fmt.Sprintf("acme/demo#%d", i+1)}
		}
		return out
	}
	merged := func(n int) *int { return &n }
	for _, row := range []struct {
		profile string
		live    int
		merged  *int
		limit   int // the smallest queue that holds; 0 is never
	}{
		{"steady", 1, merged(56), 4},
		{"aggressive", 4, merged(56), 8},
		{"max", 4, merged(56), 16},
		{"steady", 1, merged(43), 4}, // 3.07 rounds up
		{"aggressive", 4, merged(8), 4},
		{"aggressive", 1, merged(0), 2}, // one pull request alone never holds
		{"aggressive", 0, merged(0), 2},
		{"steady", 1, nil, 0}, // the merge window was not observed
	} {
		p := wipProfile(t, row.profile)
		for n := range 20 {
			held := p.ReviewHold(row.live, row.merged, reviews(n)) != ""
			if want := row.limit > 0 && n >= row.limit; held != want {
				t.Errorf("%+v with %d in review: held %t, want %t", row, n, held, want)
			}
		}
	}
	two := []WIPReview{{PR: "acme/demo#9"}, {PR: "acme/demo#7", Task: "demo-a"}}
	const want = "HOLD review 2 >= max(1 live, ceil(10 merged * 0.5 / 7)) = 1 [acme/demo#9, demo-a (acme/demo#7)]"
	if got := wipProfile(t, "steady").ReviewHold(1, merged(10), two); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// PR #3150 finding 10: facts from the future stayed fresh for ever.
func TestWIPFactsFreshness(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		schema string
		age    time.Duration
		fresh  bool
	}{
		{WIPFactsSchema, 0, true},
		{WIPFactsSchema, DefaultLivenessWindow, true},
		{WIPFactsSchema, DefaultLivenessWindow + time.Second, false},
		{WIPFactsSchema, -time.Second, false},
		{"amq/board-wip/v2", 0, false},
	} {
		err := WIPFacts{Schema: row.schema, ObservedAt: now.Add(-row.age)}.CheckFresh(now)
		if (err == nil) != row.fresh {
			t.Errorf("%+v: %v", row, err)
		}
	}
}
