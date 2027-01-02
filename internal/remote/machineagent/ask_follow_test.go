package machineagent

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// A kept promise is posted once in the channel of the agent that made it,
// with the subject of the result.
func TestFollowedResultIsPostedOnce(t *testing.T) {
	f := standalone(t)
	b := liveSession(t, "alpha")
	activeChannel(t, f.s, b, machineChanA)
	f.groupState(t, machineChanA)
	sends := 0
	f.postsOffline(&atomic.Bool{}, func() { sends++ })
	now := time.Now().Add(-time.Minute)
	promise := format.Header{Schema: format.CurrentSchema, ID: "promise", From: b.Handle, To: []string{thread.HumanHandle},
		Thread: "follow/promise", Kind: format.KindStatus, Notify: format.NotifyPassive, Labels: []string{"pinned"}, Subject: "Ship the fix",
		Created: now.UTC().Format(time.RFC3339Nano),
		Context: map[string]any{"follow": map[string]any{"for": thread.HumanHandle, "subject": "Ship the fix"}}}
	done := format.Header{Schema: format.CurrentSchema, ID: "kept", From: b.Handle, To: promise.To, Thread: promise.Thread,
		Kind: format.KindStatus, Labels: []string{"done"}, Refs: []string{promise.ID}, Subject: "The fix is out",
		Created: now.Add(time.Second).UTC().Format(time.RFC3339Nano)}
	for _, h := range []format.Header{promise, done} {
		writeAskMsg(t, b.Root, thread.HumanHandle, h.ID, h)
		writeAskSent(t, b.Root, b.Handle, h)
	}

	f.s.askTick(time.Now())
	f.s.askTick(time.Now())

	posts := f.agentMessages(machineChanA)
	if sends != 1 || len(posts) != 1 {
		t.Fatalf("got %d sends and %d posts, want one of each", sends, len(posts))
	}
	if want := "1 followed item has a result\nagent — The fix is out"; posts[0].Content != want || writeTag(posts[0], "p") != f.s.id.Owner {
		t.Fatalf("post = %q, tags %v; want %q with the owner's mention", posts[0].Content, posts[0].Tags, want)
	}
}
