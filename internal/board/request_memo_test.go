package board

import (
	"testing"
	"time"
)

func TestRequestDigestMemoOncePerGenerationAndKey(t *testing.T) {
	state := Snapshot{Generation: 7}
	state.EnsureRequestMemo()
	computes := 0
	compute := func() string { computes++; return "digest" }
	if got := state.requestMemo.digest(7, "request", compute); got != "digest" {
		t.Fatal(got)
	}
	for i := 0; i < 8; i++ {
		_ = state.requestMemo.digest(7, "request", compute)
	}
	if computes != 1 {
		t.Fatalf("same generation computed %d digests, want 1", computes)
	}
	if got := state.requestMemo.digest(8, "request", compute); got != "digest" || computes != 2 {
		t.Fatalf("new generation did not recompute: %q, %d", got, computes)
	}
	if got := state.requestMemo.digest(8, "other-request", compute); got != "digest" || computes != 3 {
		t.Fatalf("another request did not compute independently: %q, %d", got, computes)
	}
	copy := state
	copy.EnsureRequestMemo()
	_ = copy.requestMemo.digest(8, "other-request", compute)
	if computes != 3 {
		t.Fatalf("projection copies lost shared request memory: %d", computes)
	}

	state = Snapshot{Generation: 7}
	state.EnsureRequestMemo()
	index := state.requestIndexFor()
	if got := state.requestIndexFor(); got.byID == nil || len(got.byID) != len(index.byID) {
		t.Fatal("request index was not reused by the retained generation")
	}
	_ = state.requestIndexFor()
	view := state.RequestView(time.Time{})
	if len(view.Recent)+len(view.Older)+len(view.Undated) != 0 {
		t.Fatal("empty generation gained requests from reused memory")
	}
}
