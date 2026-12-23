package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzop"
	"github.com/avivsinai/agent-message-queue/internal/remote/outbox"
)

// inboxFrom returns the messages in dir from sender, oldest first.
func inboxFrom(dir, sender string) []format.Message {
	entries, _ := os.ReadDir(dir)
	var out []format.Message
	for _, e := range entries {
		m, err := format.ReadMessageFile(filepath.Join(dir, e.Name()))
		if err == nil && m.Header.From == sender {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b format.Message) int { return strings.Compare(a.Header.ID, b.Header.ID) })
	return out
}

// The relay drops the session's reply, so its outcome is unknown. The
// engine's late-reply sweep only looks the signed event up, and waits:
// serve's replay loop is the one replayer, and sends the same event once.
// The sweep then finds it and records the post accepted, and the session
// gets no notice. A second replayer anywhere in serve or the engine shows as
// an extra attempt of the event.
func TestServeReplaysAnUnconfirmedReplyOnceAndTheEngineOnlyLooksItUp(t *testing.T) {
	f := enrolledMachine(t)
	var (
		channel, ownerEvent, answerID atomic.Pointer[string]
		subs, lookups                 atomic.Int32
	)
	f.relay.BeforeReq = func(filters []nostr.Filter) {
		f.answerGroupState(filters)
		for _, filter := range filters {
			if hs := filter.Tags["h"]; len(hs) == 1 {
				subs.Add(1)
				if channel.CompareAndSwap(nil, &hs[0]) {
					id := f.ownerSays(hs[0], "what is the build status?", nostr.Now()-10)
					ownerEvent.Store(&id)
				}
			}
			if id := answerID.Load(); id != nil && len(filter.IDs) == 1 && filter.IDs[0].Hex() == *id {
				lookups.Add(1)
			}
		}
	}
	ms, log, root := f.serveAndBind(t, "alpha", true)
	inbox := fsq.AgentInboxNew(root, "agent")
	prompt := func(n int) format.Message {
		t.Helper()
		var p []format.Message
		await(t, ms, fmt.Sprintf("owner prompt %d in the session's inbox", n), func() bool {
			p = inboxFrom(inbox, "buzz")
			return len(p) >= n
		}, log)
		return p[n-1]
	}
	say := func(text string) { f.ownerSays(*channel.Load(), text, nostr.Now()) }
	attempts := func(events []nostr.Event) int {
		n := 0
		for _, evt := range events {
			if id := answerID.Load(); id != nil && evt.ID.Hex() == *id {
				n++
			}
		}
		return n
	}

	// The relay drops the reply and closes the connection.
	first := prompt(1)
	f.relay.DropKind.Store(9)
	answerPrompt(t, root, first, "green on main")
	await(t, ms, "the dropped reply's attempt", func() bool {
		i := slices.IndexFunc(f.relay.Attempts(), func(evt nostr.Event) bool { return evt.Content == "green on main" })
		if i < 0 {
			return false
		}
		id := f.relay.Attempts()[i].ID.Hex()
		answerID.Store(&id)
		return true
	}, log)
	await(t, ms, "the inbound subscription again after the reconnect", func() bool { return subs.Load() >= 2 }, log)
	// dueAt sets when serve's replay loop sends the reply's record again.
	dueAt := func(next time.Time) {
		t.Helper()
		var rec outbox.Record
		await(t, ms, "the reply's outbox record of unknown outcome", func() bool {
			recs, err := ms.run.out.Unsettled()
			i := slices.IndexFunc(recs, func(r outbox.Record) bool { return r.EventID == *answerID.Load() })
			if err != nil || i < 0 || recs[i].Outcome != buzzop.Unknown {
				return false
			}
			rec = recs[i]
			return true
		}, log)
		if _, err := ms.run.out.Settle(rec.Key, buzzop.Unknown, rec.Reason, time.Now(), next); err != nil {
			t.Fatal(err)
		}
	}
	// serve's own replay is due 30 s after the drop. Hold it for an hour,
	// so only the test decides when the loop sends it.
	dueAt(time.Now().Add(time.Hour))

	// Two sweep passes, each started by an owner prompt, look the event up
	// and wait. The second lookup comes after the first pass ended.
	say("one more thing")
	answerPrompt(t, root, prompt(2), "ok")
	await(t, ms, "the sweep's first lookup", func() bool { return lookups.Load() >= 1 }, log)
	say("and another")
	answerPrompt(t, root, prompt(3), "ok")
	await(t, ms, "the sweep's second lookup", func() bool { return lookups.Load() >= 2 }, log)
	if got, stored := attempts(f.relay.Attempts()), attempts(f.relay.Events()); got != 1 || stored != 0 {
		t.Fatalf("reply attempts = %d, stored = %d before the replay loop; want 1 dropped attempt: only serve replays", got, stored)
	}

	// serve's replay loop sends the same event once it is due: now.
	dueAt(time.Now())
	ms.run.replay(t.Context())
	if got, stored := attempts(f.relay.Attempts()), attempts(f.relay.Events()); got != 2 || stored != 1 {
		t.Fatalf("reply attempts = %d, stored = %d after the replay loop; want 2 and 1", got, stored)
	}

	// The next sweep finds the event and records the post accepted.
	say("thanks")
	answerPrompt(t, root, prompt(4), "ok")
	accepted := filepath.Join(ms.run.state, "remote-events", f.agent, *ownerEvent.Load()+".posted.final.accepted")
	await(t, ms, "the reply's post recorded accepted", func() bool {
		_, err := os.Lstat(accepted)
		return err == nil
	}, log)
	if n := inboxFrom(inbox, "amq-remote"); len(n) != 0 {
		t.Fatalf("notices = %+v; want none for a reply that arrived", n)
	}
	if got := attempts(f.relay.Attempts()); got != 2 {
		t.Fatalf("reply attempts = %d at the end; want 2", got)
	}
}
