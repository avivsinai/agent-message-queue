package board

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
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
	if got := memo.digest(Snapshot{Generation: 7}, "request", compute); got != "digest" {
		t.Fatal(got)
	}
	for i := 0; i < 8; i++ {
		_ = memo.digest(Snapshot{Generation: 7}, "request", compute)
	}
	if computes != 1 {
		t.Fatalf("same generation computed %d digests, want 1", computes)
	}
	if got := memo.digest(Snapshot{Generation: 8}, "request", compute); got != "digest" || computes != 2 {
		t.Fatalf("new generation did not recompute: %q, %d", got, computes)
	}
	if got := memo.digest(Snapshot{Generation: 8}, "other-request", compute); got != "digest" || computes != 3 {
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

// Review finding on PR #2788: a v3 publication written before Derived was
// introduced can retain a bodyless message reference without that optional
// field. A failed evidence read must not become a successful request index,
// request, or digest for later quiet renders.
func TestRequestMemoRetriesFailedIndexBuild(t *testing.T) {
	ctx := t.Context()
	plan, _ := floorProjectionFixture(t)
	store := plan.Store
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	request := thread.Entry{ID: "legacy-request", From: "lead", To: []string{"worker"}, Thread: "work/legacy-request", Subject: "work", Kind: "todo", ReplyTo: "lead@", Created: now.Add(-time.Hour).Format(time.RFC3339)}
	progress := thread.Entry{ID: "legacy-progress", From: "worker", To: []string{"lead"}, Thread: request.Thread, Subject: "working", Kind: "status", ReplyTo: "worker@", Refs: []string{request.ID}, Created: now.Add(-time.Minute).Format(time.RFC3339)}
	held, err := store.ReadWatchState(ctx, Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	var progressPath string
	for _, entry := range []thread.Entry{request, progress} {
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		message := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(raw))
		message.ReleaseBody()
		held, err = store.PublishWatchPass(ctx, Acquisition{ProjectID: initial.ProjectID, Messages: []Message{message}, Evidence: [][]byte{raw}, Input: Input{Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK, ObservedAt: now}}}}}, held, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		if entry.ID == progress.ID {
			progressPath = filepath.Join(store.Dir, "evidence", message.EvidenceHash+".json")
		}
	}
	baseBytes, err := os.ReadFile(filepath.Join(store.Dir, "snapshot.json"))
	if err != nil {
		t.Fatal(err)
	}
	var published Snapshot
	if err := json.Unmarshal(baseBytes, &published); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{request.ID, progress.ID} {
		key := store.BaseRoot + "#" + id
		row := published.Messages[key]
		row.Derived = nil
		published.Messages[key] = row
	}
	baseBytes, err = snapshotBytes(&published)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(store.Dir, journalName)); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, "snapshot.json"), baseBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	view, err := store.ReadView(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if view.Messages[store.BaseRoot+"#"+request.ID].Derived != nil || view.Messages[store.BaseRoot+"#"+progress.ID].Derived != nil {
		t.Fatal("the lazy reader did not retain the legacy message references")
	}
	if err := os.Remove(progressPath); err != nil {
		t.Fatal(err)
	}
	memo := NewRequestMemo()
	project := func(delta time.Duration) (Model, error) {
		current := view.ViewContext(ctx)
		model := current.ProjectFreshCached(plan.Config, now.Add(delta), "v", store.Freshness(), memo)
		return model, current.EvidenceError()
	}
	if _, err := project(0); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("first render did not report missing evidence: %v", err)
	}
	if _, err := project(time.Minute); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second render hid the failed request-index evidence read: %v", err)
	}

	t.Run("failed request and digest do not hide a later healthy render", func(t *testing.T) {
		if _, err := project(2 * time.Minute); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("request/digest setup did not report missing evidence: %v", err)
		}
		raw, err := json.Marshal(progress)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(progressPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		healthy := view.ViewContext(ctx)
		model := healthy.ProjectFreshCached(plan.Config, now.Add(3*time.Minute), "v", store.Freshness(), memo)
		if err := healthy.EvidenceError(); err != nil {
			t.Fatalf("healthy render reused a failed request or digest: %v", err)
		}
		var found bool
		for _, row := range append(append(append([]Request{}, model.Requests.Recent...), model.Requests.Older...), model.Requests.Undated...) {
			if row.Message.ID != request.ID {
				continue
			}
			found = true
			if row.Sender == nil || row.Sender.Handle != request.From || row.EvidenceDigest == "" {
				t.Fatalf("healthy render returned the failed request/digest: %+v", row)
			}
		}
		if !found {
			t.Fatal("healthy render did not contain the request")
		}
	})
}
