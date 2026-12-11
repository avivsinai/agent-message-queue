package board

import (
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

func TestConcurrentRequestMemoProjectionKeepsPrivateRequests(t *testing.T) {
	original := requestMessage("original", "todo", "old", "lead", []string{"worker"}, "s1", requestNow.Add(-2*time.Hour))
	successor := requestMessage("successor", "todo", "new", "lead", []string{"other"}, "s1", requestNow.Add(-time.Hour))
	settle := requestMessage("marker", "decision", "old", "lead", []string{"worker"}, "s1", requestNow, original.ID)
	settle.Labels = []string{"settled-through"}
	settle.Notify = format.NotifyPassive
	settle.Context = map[string]any{"superseded_by": successor.ID, "settlement_reason": "work moved"}
	reply := requestMessage("reply", "status", "old", "worker", []string{"lead"}, "s1", requestNow, original.ID)
	state := requestSnapshot(original, successor, settle, reply)
	state.Generation = 1
	memo := NewRequestMemo()
	const projections = 16
	models := make([]Model, projections)
	var wg sync.WaitGroup
	for i := range projections {
		wg.Add(1)
		go func() {
			defer wg.Done()
			models[i] = state.ProjectFreshCached(DefaultConfig(), requestNow, "test", Freshness{}, memo)
		}()
	}
	wg.Wait()
	cached := memo.requests[original.Key]
	if len(cached.Recipients) != 1 || len(cached.Recipients[0].DirectReplies) != 1 || cached.Recipients[0].DirectReplies[0] != reply.Key {
		t.Fatalf("concurrent projection changed the memo's private request: %+v", cached)
	}
	for _, model := range models {
		for _, request := range model.Requests.Recent {
			if request.Message.ID != original.ID {
				continue
			}
			if request.ReplacedBy == nil || request.ReplacedBy.ID != successor.ID || request.Recipients[0].DirectReplies[0] != publicMessageKey(reply.Key, testLabelKey) {
				t.Fatalf("public request projection = %+v", request)
			}
		}
	}
}

func TestPublicMessageRequestClonesReplacedBy(t *testing.T) {
	original := Request{ReplacedBy: &RequestRef{ID: "/base#successor"}}
	projected := original
	publicMessageRequest(&projected, testLabelKey)
	if original.ReplacedBy.ID != "/base#successor" {
		t.Fatal("public projection changed the shared replacement")
	}
	if projected.ReplacedBy == original.ReplacedBy || projected.ReplacedBy.ID != publicMessageKey("/base#successor", testLabelKey) {
		t.Fatalf("replacement was not cloned: %+v", projected.ReplacedBy)
	}
}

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
		!reflect.DeepEqual(a.Tasks, b.Tasks) {
		t.Fatalf("observed evidence changed at the age boundary: %+v != %+v", a, b)
	}
}
