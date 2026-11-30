package board

import (
	"reflect"
	"testing"
	"time"
)

func TestRequestDigestMemoOncePerGenerationAndKey(t *testing.T) {
	memo := NewRequestMemo()
	computes := 0
	compute := func() string { computes++; return "digest" }
	if got := memo.digest(7, "request", compute); got != "digest" {
		t.Fatal(got)
	}
	for i := 0; i < 8; i++ {
		_ = memo.digest(7, "request", compute)
	}
	if computes != 1 {
		t.Fatalf("same generation computed %d digests, want 1", computes)
	}
	if got := memo.digest(8, "request", compute); got != "digest" || computes != 2 {
		t.Fatalf("new generation did not recompute: %q, %d", got, computes)
	}
	if got := memo.digest(8, "other-request", compute); got != "digest" || computes != 3 {
		t.Fatalf("another request did not compute independently: %q, %d", got, computes)
	}

	state := Snapshot{Generation: 7}
	index := state.requestIndexFor(memo)
	if got := state.requestIndexFor(memo); got.byID == nil || len(got.byID) != len(index.byID) {
		t.Fatal("request index was not reused by the retained generation")
	}
	copy := state
	_ = copy.requestIndexFor(memo)

	state = requestSnapshot(requestMessage("boundary", "review_request", "work", "lead", []string{"worker"}, "s1", requestNow))
	state.Generation = 8
	early := state.RequestViewCached(requestNow, memo)
	late := state.RequestViewCached(requestNow.Add(RequestWindow+time.Second), memo)
	if len(early.Recent) != 1 || len(late.Older) != 1 {
		t.Fatalf("age buckets did not follow the projection clock: early=%+v late=%+v", early, late)
	}
	a, b := early.Recent[0], late.Older[0]
	if a.EvidenceDigest == "" || a.EvidenceDigest != b.EvidenceDigest ||
		!reflect.DeepEqual(a.Sender, b.Sender) || !reflect.DeepEqual(a.Recipients, b.Recipients) ||
		!reflect.DeepEqual(a.Opinions, b.Opinions) || !reflect.DeepEqual(a.Tasks, b.Tasks) {
		t.Fatalf("observed evidence changed at the age boundary: %+v != %+v", a, b)
	}
}
