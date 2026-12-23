package board

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestProjectIdentityIsScopedToOneProjection(t *testing.T) {
	// Regression: action rendering repeated os.Stat once per message, while a
	// process-global identity cache could confuse concurrent projections.
	root := t.TempDir()
	messages := map[string]Message{}
	attachments := []string{}
	for i := range 100 {
		message := Message{Root: root + "/" + strconv.Itoa(i), Thread: "thread", ID: strconv.Itoa(i), Key: strconv.Itoa(i), Kind: "review_request", From: "worker", To: []string{"user"}, Session: "session"}
		messages[message.Key] = message
		attachments = append(attachments, message.Key)
	}
	var calls atomic.Int64
	project := func() (Model, projectIdentityCache) {
		s := Snapshot{Messages: messages, Tasks: map[string]Task{"task": {ID: "task", Attachments: attachments}}, labelKey: testLabelKey}
		identities := newProjectIdentityCache()
		identities.identity = func(path string) (string, error) {
			calls.Add(1)
			return fsq.StableTreeIdentity(path)
		}
		return projectSnapshotWithIdentities(s, DefaultConfig(), time.Now(), "test", Freshness{}, nil, nil, fullProjection, identities), identities
	}
	_, cache := project()
	if got := calls.Load(); got != 1 {
		t.Fatalf("100 action identities used %d lookups, want 1", got)
	}
	if len(cache.tokens) != 1 {
		t.Fatalf("projection retained %d identities, want 1", len(cache.tokens))
	}
	first := cache.tokens[root]
	project()
	if got := calls.Load(); got != 2 {
		t.Fatalf("independent projection shared its identity: lookups = %d", got)
	}
	replacement := t.TempDir()
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, root); err != nil {
		t.Fatal(err)
	}
	_, fresh := project()
	second := fresh.tokens[root]
	if second == first || strings.Contains(second, "unavailable") {
		t.Fatalf("new projection did not observe replaced root: %q -> %q", first, second)
	}

	// Separate maps have no shared mutable state; race-enabled CI covers this.
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := newProjectIdentityCache()
			local.identity = func(string) (string, error) { return "v1:test:1:1", nil }
			projectSnapshotWithIdentities(Snapshot{Messages: messages, labelKey: testLabelKey}, DefaultConfig(), time.Now(), "test", Freshness{}, nil, nil, fullProjection, local)
		}()
	}
	wg.Wait()
}

func TestProjectRequestProgressUsesProjectionIdentity(t *testing.T) {
	// Regression: request cards repeated one os.Stat per progressReadAction.
	messages := map[string]Message{}
	for i := range 3 {
		id := strconv.Itoa(i)
		messages[id] = Message{Root: "/fixture/project", Thread: "thread-" + id, ID: id, Key: id, Kind: "review_request", From: "worker", To: []string{"reviewer"}}
	}
	var calls atomic.Int64
	identities := newProjectIdentityCache()
	identities.identity = func(path string) (string, error) {
		calls.Add(1)
		return "v1:test:1:1", nil
	}
	model := projectSnapshotWithIdentities(Snapshot{Messages: messages, labelKey: testLabelKey}, DefaultConfig(), time.Now(), "test", Freshness{}, nil, nil, fullProjection, identities)
	if got := len(model.Requests.Recent) + len(model.Requests.Older) + len(model.Requests.Undated); got != 3 {
		t.Fatalf("projected %d requests, want 3", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("three request cards used %d identity lookups, want 1", got)
	}
}
