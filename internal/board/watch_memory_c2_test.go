package board

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// mockWatchHistory simulates a watch-indexed HistoryReader + watchHistoryPruner
// that returns only metadata from HistoryMeta/HistoryRange/HistoryThread and
// requires HistoryLoad for full envelope fields (To, Subject, Labels, Refs,
// Context, ReplyBy, NewsBy).
type mockWatchHistory struct {
	full         map[string]Message
	observations map[string]MessageObservation
	dropped      map[string]bool
	sortedKeys   []string
	threads      []string
	byThread     map[string][]string
	loads        atomic.Int64
	failKey      string
}

func newMockWatchHistory(messages map[string]Message, observations map[string]MessageObservation) *mockWatchHistory {
	m := &mockWatchHistory{
		full:         make(map[string]Message, len(messages)),
		observations: make(map[string]MessageObservation, len(observations)),
		dropped:      map[string]bool{},
		byThread:     map[string][]string{},
	}
	for k, obs := range observations {
		m.observations[k] = obs
	}
	for k, msg := range messages {
		m.full[k] = msg
		m.sortedKeys = append(m.sortedKeys, k)
		m.byThread[msg.Thread] = append(m.byThread[msg.Thread], k)
	}
	sort.Strings(m.sortedKeys)
	for th := range m.byThread {
		sort.Strings(m.byThread[th])
		m.threads = append(m.threads, th)
	}
	sort.Strings(m.threads)
	return m
}

func metadataOnly(m Message) Message {
	return Message{
		Key:          m.Key,
		ID:           m.ID,
		Namespace:    m.Namespace,
		Thread:       m.Thread,
		Created:      m.Created,
		Kind:         m.Kind,
		From:         m.From,
		Root:         m.Root,
		Session:      m.Session,
		Copies:       m.Copies,
		EvidenceHash: m.EvidenceHash,
	}
}

func (m *mockWatchHistory) HistoryMeta(key string) (Message, bool) {
	if m.dropped[key] {
		return Message{}, false
	}
	msg, ok := m.full[key]
	if !ok {
		return Message{}, false
	}
	return metadataOnly(msg), true
}

func (m *mockWatchHistory) HistoryRange(yield func(Message) bool) {
	for _, k := range m.sortedKeys {
		if m.dropped[k] {
			continue
		}
		if !yield(metadataOnly(m.full[k])) {
			return
		}
	}
}

func (m *mockWatchHistory) HistoryLoad(ctx context.Context, key string) (Message, error) {
	m.loads.Add(1)
	if err := ctx.Err(); err != nil {
		return Message{}, err
	}
	if key == m.failKey {
		return Message{}, context.Canceled
	}
	msg, ok := m.full[key]
	if !ok {
		return Message{}, fmt.Errorf("missing message %s", key)
	}
	return msg, nil
}

func (m *mockWatchHistory) HistoryThreads(yield func(string) bool) {
	for _, th := range m.threads {
		if !yield(th) {
			return
		}
	}
}

func (m *mockWatchHistory) HistoryThread(thread string, yield func(Message) bool) {
	for _, k := range m.byThread[thread] {
		if m.dropped[k] {
			continue
		}
		if !yield(metadataOnly(m.full[k])) {
			return
		}
	}
}

func (m *mockWatchHistory) watchHistoryActive() bool { return true }

func (m *mockWatchHistory) dropWatchMessage(key string) {
	m.dropped[key] = true
}

func (m *mockWatchHistory) historyObservation(key string) (MessageObservation, bool) {
	if m.dropped[key] {
		return MessageObservation{}, false
	}
	obs, ok := m.observations[key]
	return obs, ok
}

func syntheticHash(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(sum[:])
}

func makeWatchTestCorpus(base string, now time.Time, threadCount, msgsPerThread int) map[string]Message {
	msgs := make(map[string]Message, threadCount*msgsPerThread+8)
	root := base + "/s1"
	copies := []MessageCopy{{Root: root, Session: "s1", Agents: []string{"alice", "bob", "user"}}}
	seq := 0
	add := func(m Message) {
		m.Namespace = base
		m.Key = base + "#" + m.ID
		m.Root = root
		m.Session = "s1"
		if len(m.Copies) == 0 {
			m.Copies = copies
		}
		if m.EvidenceHash == "" {
			m.EvidenceHash = syntheticHash(m.Key + "|" + m.Subject + "|" + m.Body)
		}
		msgs[m.Key] = m
	}

	for th := 0; th < threadCount; th++ {
		threadID := fmt.Sprintf("work/thread-%03d", th)
		var openerID string
		for j := 0; j < msgsPerThread; j++ {
			seq++
			ts := now.Add(-time.Duration(threadCount*msgsPerThread-seq) * time.Second).UTC()
			id := fmt.Sprintf("%s_pid1_%08x", ts.Format("2006-01-02T15-04-05.000Z"), seq)
			if j == 0 {
				openerID = id
				add(Message{
					ID: id, Thread: threadID, From: "alice", To: []string{"bob"},
					Kind: format.KindTodo, Subject: fmt.Sprintf("Task %d", th),
					Created: ts.Format(time.RFC3339Nano),
				})
				continue
			}
			labels := []string(nil)
			if j == msgsPerThread-1 && th < threadCount-3 {
				labels = []string{"done"}
			}
			add(Message{
				ID: id, Thread: threadID, From: "bob", To: []string{"alice"},
				Kind: format.KindStatus, Subject: "Update",
				Refs:    []string{openerID},
				Labels:  labels,
				Created: ts.Format(time.RFC3339Nano),
			})
		}
	}

	// Open timed todo with ReplyBy + NewsBy and a blocked status reply.
	tOpen := now.Add(-30 * time.Minute).UTC()
	todoID := fmt.Sprintf("%s_pid1_aaaa0001", tOpen.Format("2006-01-02T15-04-05.000Z"))
	add(Message{
		ID: todoID, Thread: "work/timed-blocked", From: "alice", To: []string{"bob"},
		Kind: format.KindTodo, Subject: "Timed work",
		ReplyBy: tOpen.Add(2 * time.Hour).Format(time.RFC3339),
		NewsBy:  tOpen.Add(30 * time.Minute).Format(time.RFC3339),
		Created: tOpen.Format(time.RFC3339Nano),
	})
	tBlk := now.Add(-20 * time.Minute).UTC()
	blkID := fmt.Sprintf("%s_pid1_aaaa0002", tBlk.Format("2006-01-02T15-04-05.000Z"))
	add(Message{
		ID: blkID, Thread: "work/timed-blocked", From: "bob", To: []string{"alice"},
		Kind: format.KindStatus, Subject: "Blocked on dep",
		Refs: []string{todoID}, Labels: []string{"blocked"},
		Created: tBlk.Format(time.RFC3339Nano),
	})

	// Open human one-way-door question + a separate closed answered one-way door.
	tQ1 := now.Add(-25 * time.Minute).UTC()
	q1ID := fmt.Sprintf("%s_pid1_bbbb0001", tQ1.Format("2006-01-02T15-04-05.000Z"))
	add(Message{
		ID: q1ID, Thread: "work/door-open", From: "alice", To: []string{reservedHuman},
		Kind: format.KindQuestion, Subject: "Approve open door?",
		Context: map[string]any{
			"task_ref": "bead-open-door",
			"decision": map[string]any{"door": "one_way", "question": "Approve open door?", "options": []any{"yes", "no"}},
		},
		Created: tQ1.Format(time.RFC3339Nano),
	})
	tQ2 := now.Add(-24 * time.Minute).UTC()
	q2ID := fmt.Sprintf("%s_pid1_bbbb0002", tQ2.Format("2006-01-02T15-04-05.000Z"))
	add(Message{
		ID: q2ID, Thread: "work/door-closed", From: "alice", To: []string{reservedHuman},
		Kind: format.KindQuestion, Subject: "Approve closed door?",
		Context: map[string]any{
			"task_ref": "bead-closed-door",
			"decision": map[string]any{"door": "one_way", "question": "Approve closed door?", "options": []any{"yes", "no"}},
		},
		Created: tQ2.Format(time.RFC3339Nano),
	})
	tA2 := now.Add(-23 * time.Minute).UTC()
	a2ID := fmt.Sprintf("%s_pid1_bbbb0003", tA2.Format("2006-01-02T15-04-05.000Z"))
	add(Message{
		ID: a2ID, Thread: "work/door-closed", From: reservedHuman, To: []string{"alice"},
		Kind: format.KindAnswer, Subject: "Re: Approve closed door?",
		Refs:    []string{q2ID},
		Created: tA2.Format(time.RFC3339Nano),
	})

	// Review request in thread A that will later be superseded from thread B.
	tRev := now.Add(-15 * time.Minute).UTC()
	revID := fmt.Sprintf("%s_pid1_cccc0001", tRev.Format("2006-01-02T15-04-05.000Z"))
	add(Message{
		ID: revID, Thread: "work/review-a", From: "alice", To: []string{"bob"},
		Kind: format.KindReviewRequest, Subject: "Review PR 1",
		ReplyBy: tRev.Add(time.Hour).Format(time.RFC3339),
		Context: map[string]any{"task_ref": "bead-rev-1"},
		Created: tRev.Format(time.RFC3339Nano),
	})

	return msgs
}

// Regression test for bead agent-message-queue-83n7: ObligationState must match
// full projectAsksAndDoors + blocked-status resolution across cold, quiet,
// dirty, cross-thread review recut, cross-thread news, and dismissal changes
// while loading only dirty components and bounding quiet/dirty allocations.
func TestObligationStateIncrementalBoundsAllocations(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	base := "/tmp/board-c2-test"
	msgs := makeWatchTestCorpus(base, now, 400, 5)
	pub1 := publicationIdentity{generation: 1, directory: base}

	makeSnap := func(gen uint64, pub publicationIdentity, dismissed map[string]bool) Snapshot {
		return Snapshot{
			Schema:      SnapshotSchema,
			BaseRoot:    base,
			Generation:  gen,
			PublishedAt: now,
			Messages:    msgs,
			Dismissed:   dismissed,
			publication: pub,
			Input: Input{
				Results: []NamedResult{{
					Name:   "amq",
					Result: Result{Status: StatusOK, AMQ: &AMQContext{Project: "proj"}},
				}},
			},
		}
	}

	compareWithFull := func(t *testing.T, label string, s Snapshot, obs *ObligationState, hr HistoryReader, cutoff time.Time) {
		t.Helper()
		wantOpen, wantAsks, wantOpenWork, _, wantDoors, _ := s.projectAsksAndDoors(cutoff)
		// Compute wantOpenWork[i].blocked identically to projectSnapshot.
		idx := newNoticeRequestIndex(s)
		for i := range wantOpenWork {
			msg := s.messageEnvelope(wantOpenWork[i].Key)
			rec := RequestRecipient{Session: wantOpenWork[i].Owner.Session, Handle: wantOpenWork[i].Owner.Handle, Scoped: true}
			rec.DirectReplies = idx.directReplies(msg, rec.participant())
			if progress := idx.resolveRecipientProgress(msg, rec); progress != nil {
				for _, key := range idx.lastRef[msg.Namespace+"#"+msg.ID] {
					rm := idx.s.messageEnvelope(key)
					if rm.ID == progress.MessageID && (slices.Contains(rm.Labels, "blocked") || slices.ContainsFunc(rm.Labels, func(l string) bool { return len(l) > 8 && l[:8] == "blocked-" })) {
						wantOpenWork[i].blocked = true
						break
					}
				}
			}
		}
		gotOpen, gotAsks, gotOpenWork, gotDoors, _, err := obs.projectWithHistory(context.Background(), s, hr, cutoff)
		if err != nil {
			t.Fatalf("%s: projectWithHistory: %v", label, err)
		}
		if !reflect.DeepEqual(gotOpen, wantOpen) {
			t.Fatalf("%s: open mismatch:\ngot  %v\nwant %v", label, gotOpen, wantOpen)
		}
		if !reflect.DeepEqual(gotDoors, wantDoors) {
			t.Fatalf("%s: answeredDoors mismatch:\ngot  %v\nwant %v", label, gotDoors, wantDoors)
		}
		if len(gotOpenWork) != len(wantOpenWork) {
			t.Fatalf("%s: openWork count mismatch: got %d want %d", label, len(gotOpenWork), len(wantOpenWork))
		}
		for i := range wantOpenWork {
			g := gotOpenWork[i]
			g.progressKey = ""
			g.progressKnown = false
			if !reflect.DeepEqual(g, wantOpenWork[i]) {
				t.Fatalf("%s: openWork[%d] mismatch:\ngot  %+v\nwant %+v", label, i, gotOpenWork[i], wantOpenWork[i])
			}
		}
		if len(gotAsks) != len(wantAsks) {
			t.Fatalf("%s: asks count mismatch: got %d want %d", label, len(gotAsks), len(wantAsks))
		}
		for i := range wantAsks {
			g, w := gotAsks[i], wantAsks[i]
			// Normalize question Body/Derived which ProjectCheck never reads.
			if g.question != nil && w.question != nil {
				wq := *w.question
				wq.Body = ""
				wq.Derived = nil
				w.question = &wq
			}
			if !reflect.DeepEqual(g, w) {
				t.Fatalf("%s: ask[%d] mismatch:\ngot  %+v\nwant %+v", label, i, g, w)
			}
		}
	}

	obs := NewObligationState()
	hr := newMockWatchHistory(msgs, nil)
	cutoff := now.Add(-7 * 24 * time.Hour)
	s1 := makeSnap(1, pub1, map[string]bool{})

	root := base + "/s1"
	ask := requestMessage("orphan", "todo", "p2p/alpha__beta", "alpha", []string{"beta"}, "s1", now.Add(-24*time.Hour))
	ask.Root = root
	ask.Copies = []MessageCopy{{Root: root, Session: "s1", Agents: []string{"alpha", "beta"}}}
	withdraw := requestMessage("withdraw", "decision", ask.Thread, "user", []string{"beta"}, "s1", now, ask.ID)
	withdraw.Root = root
	withdraw.Context = map[string]any{thread.SettledForContextKey: "alpha", "settlement_reason": "both seats retired"}
	withdraw.Labels = []string{"settled-through"}
	withdraw.Copies = []MessageCopy{{Root: root, Session: "s1", Agents: []string{"beta", "user"}}}
	ask.Namespace = base
	withdraw.Namespace = base
	withdrawSnap := s1
	withdrawSnap.Messages = map[string]Message{ask.Key: ask, withdraw.Key: withdraw}
	compareWithFull(t, "withdraw", withdrawSnap, NewObligationState(), newMockWatchHistory(withdrawSnap.Messages, nil), cutoff)

	// 1. Cold pass: exact parity with full reduction.
	compareWithFull(t, "cold", s1, obs, hr, cutoff)

	var retained runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&retained)
	t.Logf("retained heap after %d reduced records: %d B", len(msgs), retained.HeapAlloc)

	// 2. Quiet pass: zero HistoryLoad calls and bounded allocations.
	hr.loads.Store(0)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	compareWithFull(t, "quiet", s1, obs, hr, cutoff)
	// Measure quiet projectWithHistory alone (excluding reference compare).
	runtime.ReadMemStats(&before)
	if _, _, _, _, _, err := obs.projectWithHistory(context.Background(), s1, hr, cutoff); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if loads := hr.loads.Load(); loads != 0 {
		t.Fatalf("quiet pass performed %d HistoryLoad calls; want 0", loads)
	}
	if quietBytes := after.TotalAlloc - before.TotalAlloc; quietBytes > 64<<10 {
		t.Fatalf("quiet pass allocated %d B; want <= 64 KiB", quietBytes)
	}

	// 3. Dirty pass: cross-thread review recut + cross-thread NewsBy reply.
	// Only the dirty threads + coupled review thread should be loaded.
	tRecut := now.Add(-5 * time.Minute).UTC()
	recutID := fmt.Sprintf("%s_pid1_cccc0002", tRecut.Format("2006-01-02T15-04-05.000Z"))
	recutKey := base + "#" + recutID
	msgs[recutKey] = Message{
		Key: recutKey, Namespace: base, Root: base + "/s1", Session: "s1",
		Copies: []MessageCopy{{Root: base + "/s1", Session: "s1", Agents: []string{"alice", "bob", "user"}}},
		ID:     recutID, Thread: "work/review-b", From: "alice", To: []string{"bob"},
		Kind: format.KindReviewRequest, Subject: "Review PR 1 (v2)",
		ReplyBy: tRecut.Add(time.Hour).Format(time.RFC3339),
		Context: map[string]any{"task_ref": "bead-rev-1"},
		Created: tRecut.Format(time.RFC3339Nano), EvidenceHash: syntheticHash(recutKey),
	}
	tNews := now.Add(-2 * time.Minute).UTC()
	newsID := fmt.Sprintf("%s_pid1_dddd0001", tNews.Format("2006-01-02T15-04-05.000Z"))
	newsKey := base + "#" + newsID
	msgs[newsKey] = Message{
		Key: newsKey, Namespace: base, Root: base + "/s1", Session: "s1",
		Copies: []MessageCopy{{Root: base + "/s1", Session: "s1", Agents: []string{"alice", "bob", "user"}}},
		ID:     newsID, Thread: "work/unrelated-news", From: "bob", To: []string{"alice"},
		Kind: format.KindStatus, Subject: "Checking in on unrelated thread",
		Created: tNews.Format(time.RFC3339Nano), EvidenceHash: syntheticHash(newsKey),
	}

	hr2 := newMockWatchHistory(msgs, nil)
	s2 := makeSnap(2, publicationIdentity{generation: 2, directory: base}, map[string]bool{})
	hr2.loads.Store(0)
	runtime.ReadMemStats(&before)
	if _, _, _, _, _, err := obs.projectWithHistory(context.Background(), s2, hr2, cutoff); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	// Coupled threads: work/review-b (1), work/review-a (1), work/unrelated-news (1) = 3 messages loaded out of 2,007!
	if loads := hr2.loads.Load(); loads > 10 {
		t.Fatalf("1-change dirty pass loaded %d messages; want <= 10 (out of %d)", loads, len(msgs))
	}
	if dirtyBytes := after.TotalAlloc - before.TotalAlloc; dirtyBytes > 256<<10 {
		t.Fatalf("dirty pass allocated %d B; want <= 256 KiB", dirtyBytes)
	}
	compareWithFull(t, "dirty-cross-thread", s2, obs, hr2, cutoff)

	// 4. One appended message in a 40-record isolated thread loads only the
	// new envelope, while producing the same obligations as a full reload.
	large := make(map[string]Message)
	for i := range 40 {
		created := now.Add(time.Duration(-60+i) * time.Second).UTC()
		id := fmt.Sprintf("%s_pid1_eeee%04d", created.Format("2006-01-02T15-04-05.000Z"), i)
		key := base + "#" + id
		large[key] = Message{
			Key: key, Namespace: base, Root: base + "/s1", Session: "s1",
			Copies: []MessageCopy{{Root: base + "/s1", Session: "s1", Agents: []string{"alice", "bob"}}},
			ID:     id, Thread: "p2p/large", From: "alice", To: []string{"bob"},
			Kind: format.KindStatus, Subject: "Progress", Created: created.Format(time.RFC3339Nano),
			EvidenceHash: syntheticHash(key),
		}
	}
	largeHR := newMockWatchHistory(large, nil)
	largeObs := NewObligationState()
	largeSnap := makeSnap(10, publicationIdentity{generation: 10, directory: base}, nil)
	if _, _, _, _, _, err := largeObs.projectWithHistory(context.Background(), largeSnap, largeHR, cutoff); err != nil {
		t.Fatal(err)
	}
	appendAt := now.Add(2 * time.Second).UTC()
	appendID := fmt.Sprintf("%s_pid1_eeeeffff", appendAt.Format("2006-01-02T15-04-05.000Z"))
	appendKey := base + "#" + appendID
	large[appendKey] = Message{
		Key: appendKey, Namespace: base, Root: base + "/s1", Session: "s1",
		Copies: []MessageCopy{{Root: base + "/s1", Session: "s1", Agents: []string{"alice", "bob"}}},
		ID:     appendID, Thread: "p2p/large", From: "bob", To: []string{"alice"},
		Kind: format.KindStatus, Subject: "One more update", Created: appendAt.Format(time.RFC3339Nano),
		EvidenceHash: syntheticHash(appendKey),
	}
	largeHR = newMockWatchHistory(large, nil)
	largeSnap = makeSnap(11, publicationIdentity{generation: 11, directory: base}, nil)
	largeHR.loads.Store(0)
	if _, _, _, _, _, err := largeObs.projectWithHistory(context.Background(), largeSnap, largeHR, cutoff); err != nil {
		t.Fatal(err)
	}
	if loads := largeHR.loads.Load(); loads != 1 {
		t.Fatalf("one append loaded %d envelopes from a 41-record thread; want 1", loads)
	}
	fullObs := NewObligationState()
	gotOpen, _, _, _, _, err := largeObs.projectWithHistory(context.Background(), largeSnap, largeHR, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	wantOpen, _, _, _, _, err := fullObs.projectWithHistory(context.Background(), largeSnap, newMockWatchHistory(large, nil), cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotOpen, wantOpen) {
		t.Fatalf("incremental reduction differs from full reload: got=%v want=%v", gotOpen, wantOpen)
	}

	// A failed append leaves the previously verified prefix available for retry.
	timeoutAt := now.Add(3 * time.Second).UTC()
	timeoutID := fmt.Sprintf("%s_pid1_eeeefffe", timeoutAt.Format("2006-01-02T15-04-05.000Z"))
	timeoutKey := base + "#" + timeoutID
	large[timeoutKey] = Message{
		Key: timeoutKey, Namespace: base, Root: base + "/s1", Session: "s1",
		Copies: []MessageCopy{{Root: base + "/s1", Session: "s1", Agents: []string{"alice", "bob"}}},
		ID:     timeoutID, Thread: "p2p/large", From: "alice", To: []string{"bob"},
		Kind: format.KindStatus, Subject: "Retry this update", Created: timeoutAt.Format(time.RFC3339Nano),
		EvidenceHash: syntheticHash(timeoutKey),
	}
	largeHR = newMockWatchHistory(large, nil)
	largeHR.loads.Store(0)
	largeSnap = makeSnap(13, publicationIdentity{generation: 13, directory: base}, nil)
	timeoutCtx, cancelTimeout := context.WithCancel(context.Background())
	cancelTimeout()
	if _, _, _, _, _, err := largeObs.projectWithHistory(timeoutCtx, largeSnap, largeHR, cutoff); err == nil {
		t.Fatal("canceled append unexpectedly succeeded")
	}
	if loads := largeHR.loads.Load(); loads != 1 {
		t.Fatalf("canceled append attempted %d envelope loads; want 1", loads)
	}
	largeHR.loads.Store(0)
	if _, _, _, _, _, err := largeObs.projectWithHistory(context.Background(), largeSnap, largeHR, cutoff); err != nil {
		t.Fatal(err)
	}
	if loads := largeHR.loads.Load(); loads != 1 {
		t.Fatalf("retry after canceled append loaded %d envelopes; want 1", loads)
	}

	for _, mode := range []string{"changed", "removed", "partial", "reactivated"} {
		t.Run(mode, func(t *testing.T) {
			rows := map[string]Message{}
			for k, m := range large {
				if k != timeoutKey {
					rows[k] = m
				}
			}
			orig := newMockWatchHistory(rows, nil)
			a := NewObligationState()
			old := makeSnap(31, publicationIdentity{generation: 31, directory: base}, nil)
			next := makeSnap(32, publicationIdentity{generation: 32, directory: base}, nil)
			project := func(o *ObligationState, snap Snapshot, reader *mockWatchHistory) []any {
				x, y, z, w, u, v, err := o.projectWithHistoryAt(context.Background(), snap, reader, DefaultConfig(), now, cutoff)
				if err != nil {
					t.Fatal(err)
				}
				return []any{x, y, z, w, u, v}
			}
			prior := project(a, old, orig)
			if mode == "reactivated" {
				// A new request on a quiet thread reuses the compact prefix.
				request := large[timeoutKey]
				request.Kind = format.KindTodo
				rows[timeoutKey] = request
				reader := newMockWatchHistory(rows, nil)
				got := project(a, next, reader)
				want := project(NewObligationState(), next, newMockWatchHistory(rows, nil))
				open, ok := got[0].(map[string]bool)
				if !ok || !open[timeoutKey] || reader.loads.Load() != 1 {
					t.Fatalf("reactivated thread: open=%v loads=%d", open, reader.loads.Load())
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatal("reactivated thread differs from full reduction")
				}
				return
			}
			key := orig.sortedKeys[3]
			m := rows[key]
			m.Kind = format.KindReviewRequest
			m.EvidenceHash = syntheticHash("changed")
			rows[key] = m
			if mode == "removed" {
				delete(rows, key)
			}
			if mode == "partial" {
				rows[key] = orig.full[key]
				m = large[timeoutKey]
				m.Kind = format.KindReviewRequest
				rows[timeoutKey] = m
				m.Key += "z"
				m.ID += "z"
				m.EvidenceHash = syntheticHash(m.Key)
				rows[m.Key] = m
				bad := newMockWatchHistory(rows, nil)
				bad.failKey = m.Key
				if _, _, _, _, _, err := a.projectWithHistory(context.Background(), next, bad, cutoff); err == nil {
					t.Fatal("missing failure")
				}
				if !reflect.DeepEqual(prior, project(a, old, orig)) {
					t.Error("canceled append leaked into previous publication")
				}
			}
			reader := newMockWatchHistory(rows, nil)
			got := project(a, next, reader)
			// Watcher review: one corrected or removed row used to reload the
			// entire P2P thread, including every unchanged verified envelope.
			wantReads := int64(1)
			switch mode {
			case "removed":
				wantReads = 0
			case "partial":
				wantReads = 2 // Retry both uncommitted additions.
			}
			if n := reader.loads.Load(); n != wantReads {
				t.Errorf("loaded %d envelopes, want %d", n, wantReads)
			}
			want := project(NewObligationState(), next, newMockWatchHistory(rows, nil))
			if !reflect.DeepEqual(got, want) {
				t.Error("full mismatch")
			}
		})
	}

	// Coupled review threads also reuse their prefixes; only the new recut
	// needs an envelope read, and the whole component retains full parity.
	coupled := make(map[string]Message)
	for i := range 40 {
		created := now.Add(time.Duration(-60+i) * time.Second).UTC()
		id := fmt.Sprintf("%s_pid1_dddd%04d", created.Format("2006-01-02T15-04-05.000Z"), i)
		key := base + "#" + id
		coupled[key] = Message{
			Key: key, Namespace: base, Root: base + "/s1", Session: "s1",
			Copies: []MessageCopy{{Root: base + "/s1", Session: "s1", Agents: []string{"alice", "bob"}}},
			ID:     id, Thread: "work/coupled", From: "alice", To: []string{"bob"},
			Kind: format.KindReviewRequest, Subject: "Coupled review",
			Context: map[string]any{"task_ref": "bead-coupled"},
			Created: created.Format(time.RFC3339Nano), EvidenceHash: syntheticHash(key),
		}
	}
	firstCoupledKey := base + "#" + fmt.Sprintf("%s_pid1_dddd%04d", now.Add(-60*time.Second).UTC().Format("2006-01-02T15-04-05.000Z"), 0)
	responseKey := base + "#" + fmt.Sprintf("%s_pid1_ddddcoupled", now.Add(time.Second).UTC().Format("2006-01-02T15-04-05.000Z"))
	coupled[responseKey] = Message{
		Key: responseKey, Namespace: base, Root: base + "/s1", Session: "s1",
		Copies: []MessageCopy{{Root: base + "/s1", Session: "s1", Agents: []string{"alice", "bob"}}},
		ID:     strings.TrimPrefix(responseKey, base+"#"), Thread: "work/coupled-response", From: "bob", To: []string{"alice"},
		Kind: format.KindReviewResponse, Subject: "Coupled response", Refs: []string{coupled[firstCoupledKey].ID},
		Created: now.Add(time.Second).UTC().Format(time.RFC3339Nano), EvidenceHash: syntheticHash(responseKey),
	}
	coupledHR := newMockWatchHistory(coupled, nil)
	coupledObs := NewObligationState()
	coupledSnap := makeSnap(20, publicationIdentity{generation: 20, directory: base}, nil)
	if _, _, _, _, _, err := coupledObs.projectWithHistory(context.Background(), coupledSnap, coupledHR, cutoff); err != nil {
		t.Fatal(err)
	}
	recutAt := now.Add(4 * time.Second).UTC()
	coupledID := fmt.Sprintf("%s_pid1_dddfffff", recutAt.Format("2006-01-02T15-04-05.000Z"))
	coupledKey := base + "#" + coupledID
	coupled[coupledKey] = Message{
		Key: coupledKey, Namespace: base, Root: base + "/s1", Session: "s1",
		Copies: []MessageCopy{{Root: base + "/s1", Session: "s1", Agents: []string{"alice", "bob"}}},
		ID:     coupledID, Thread: "work/coupled", From: "alice", To: []string{"bob"},
		Kind: format.KindReviewRequest, Subject: "Coupled review recut",
		Context: map[string]any{"task_ref": "bead-coupled"},
		Created: recutAt.Format(time.RFC3339Nano), EvidenceHash: syntheticHash(coupledKey),
	}
	coupledHR = newMockWatchHistory(coupled, nil)
	coupledSnap = makeSnap(21, publicationIdentity{generation: 21, directory: base}, nil)
	coupledHR.loads.Store(0)
	if _, _, _, _, _, err := coupledObs.projectWithHistory(context.Background(), coupledSnap, coupledHR, cutoff); err != nil {
		t.Fatal(err)
	}
	if loads := coupledHR.loads.Load(); loads != 1 {
		t.Fatalf("one coupled recut loaded %d envelopes; want 1", loads)
	}
	gotCoupled, _, _, _, _, err := coupledObs.projectWithHistory(context.Background(), coupledSnap, coupledHR, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	wantCoupled, _, _, _, _, err := NewObligationState().projectWithHistory(context.Background(), coupledSnap, newMockWatchHistory(coupled, nil), cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotCoupled, wantCoupled) {
		t.Fatalf("coupled incremental reduction differs from full reload: got=%v want=%v", gotCoupled, wantCoupled)
	}

	t.Run("reactivate evicted thread", func(t *testing.T) {
		// Each thread fits separately. The second displaces the first,
		// whose open request must still appear before and after a new reply.
		const rows = 64
		history := makeWatchTestCorpus(base, now, 2, rows)
		first := map[string]Message{}
		var opener Message
		for k, m := range history {
			if !strings.HasPrefix(m.Thread, "work/thread-") {
				delete(history, k)
				continue
			}
			if m.Kind == format.KindStatus {
				m.Subject = strings.Repeat("x", reductionPrefixBudget/rows*2/3)
				m.EvidenceHash = syntheticHash(k + m.Subject)
				history[k] = m
			}
			if m.Thread == "work/thread-000" {
				first[k] = m
				if m.Kind == format.KindTodo {
					opener = m
				}
			}
		}
		state := NewObligationState()
		check := func(gen uint64, messages map[string]Message) int64 {
			t.Helper()
			snap := makeSnap(gen, publicationIdentity{generation: gen, directory: base}, nil)
			snap.Messages = messages
			reader := newMockWatchHistory(messages, nil)
			compareWithFull(t, "eviction", snap, state, reader, cutoff)
			return reader.loads.Load()
		}
		check(41, first)
		check(42, history)
		reply := requestMessage("2026-12-11T12-00-01.000Z_pid1_ddddffff", format.KindStatus, opener.Thread,
			"bob", []string{"alice"}, "s1", now.Add(time.Second), opener.ID)
		reply = requestMessageAtRoot(reply, root)
		reply.Labels = []string{"blocked"}
		history[reply.Key] = reply
		if n := check(43, history); n != rows+1 {
			t.Fatalf("reactivated thread loaded %d envelopes, want all %d", n, rows+1)
		}
	})

	// 5. Dismissal evaluated dynamically on the same generation with 0 loads.
	hr2.loads.Store(0)
	s2Dismissed := makeSnap(2, publicationIdentity{generation: 2, directory: base}, map[string]bool{recutKey: true})
	compareWithFull(t, "dismissed", s2Dismissed, obs, hr2, cutoff)
	if loads := hr2.loads.Load(); loads != 0 {
		t.Fatalf("dismissal pass performed %d HistoryLoad calls; want 0", loads)
	}
}

// Regression test for bead agent-message-queue-83n7: DigestFactsObserved must
// match DigestFacts byte-for-byte across additions, copy updates, and omitted
// bus rows without materializing a corpus-sized []Message slice.
func TestDigestFactsObservedStreamsWithoutMessageSlice(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	base := "/tmp/board-c2-digest"
	msgs := makeWatchTestCorpus(base, now, 400, 5)
	hr := newMockWatchHistory(msgs, nil)

	// Pick one row to omit and one row to copy-update, plus one brand-new row.
	var omitKey, updateKey string
	for _, k := range hr.sortedKeys {
		if omitKey == "" {
			omitKey = k
			continue
		}
		updateKey = k
		break
	}
	updated := msgs[updateKey]
	updated.Copies = append(slices.Clone(updated.Copies), MessageCopy{
		Root: base + "/s2", Session: "s2", Agents: []string{"carol"},
	})
	addedID := fmt.Sprintf("%s_pid1_ffff0001", now.Add(time.Second).UTC().Format("2006-01-02T15-04-05.000Z"))
	added := Message{
		Key: base + "#" + addedID, Namespace: base, Root: base + "/s1", Session: "s1",
		Copies: []MessageCopy{{Root: base + "/s1", Session: "s1", Agents: []string{"alice", "bob"}}},
		ID:     addedID, Thread: "work/new", From: "alice", To: []string{"bob"},
		Kind: format.KindStatus, Created: now.Add(time.Second).UTC().Format(time.RFC3339Nano),
		EvidenceHash: syntheticHash("added"),
	}

	// Build exact materialized slice for reference DigestFacts.
	materialized := make([]Message, 0, len(msgs))
	for k, m := range msgs {
		if k == omitKey {
			continue
		}
		if k == updateKey {
			materialized = append(materialized, updated)
			continue
		}
		materialized = append(materialized, m)
	}
	materialized = append(materialized, added)

	baseAcq := Acquisition{
		Input: Input{
			Config: DefaultConfig(),
			Results: []NamedResult{{
				Name:   "amq",
				Result: Result{Status: StatusOK, ObservedAt: now},
			}},
		},
		Messages: materialized,
	}
	want := DigestFacts(baseAcq)

	obsAcq := baseAcq
	obsAcq.Messages = nil
	obsAcq.Observed = &ObservedHistory{
		Base:    hr,
		Delta:   []Message{added, updated}, // intentionally unsorted to test sorting
		Omitted: map[string]bool{omitKey: true},
	}
	got := DigestFacts(obsAcq)
	if got != want {
		t.Fatalf("DigestFactsObserved mismatch: got %s want %s", got, want)
	}
	if loads := hr.loads.Load(); loads != 0 {
		t.Fatalf("DigestFactsObserved called HistoryLoad %d times; want 0", loads)
	}

	// Allocation ceiling on a quiet 2,000-message observed digest.
	quietAcq := baseAcq
	quietAcq.Messages = nil
	quietAcq.Observed = &ObservedHistory{Base: hr}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_ = DigestFacts(quietAcq)
	runtime.ReadMemStats(&after)
	if allocBytes := after.TotalAlloc - before.TotalAlloc; allocBytes > 128<<10 {
		t.Fatalf("quiet DigestFactsObserved allocated %d B; want <= 128 KiB", allocBytes)
	}
}

// Regression test for bead agent-message-queue-83n7: pruneWatchHistory must
// keep the exact same messages, PrunedIDs, PrunedBefore, RequestLabels,
// Dismissed, ActionCancelled, and RetiredEvidence as pruneHistory.
func TestPruneWatchHistoryMatchesPruneHistory(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	base := "/tmp/board-c2-prune"
	msgs := makeWatchTestCorpus(base, now, 16, 10)
	obs := make(map[string]MessageObservation, len(msgs))
	for k := range msgs {
		obs[k] = MessageObservation{FirstSeen: now.Add(-time.Hour)}
	}
	// Add a standing order and a duplicate evidence hash to exercise both
	// standing-order retention and shared-evidence retirement compensation.
	orderTime := now.Add(-60 * 24 * time.Hour).UTC()
	orderID := fmt.Sprintf("%s_pid1_00000001", orderTime.Format("2006-01-02T15-04-05.000Z"))
	orderKey := base + "#" + orderID
	msgs[orderKey] = Message{
		Key: orderKey, Namespace: base, Root: base + "/s1", Session: "s1",
		Copies: []MessageCopy{{Root: base + "/s1", Session: "s1", Agents: []string{"user", "alice"}}},
		ID:     orderID, Thread: OrdersThread, From: reservedHuman, To: []string{"alice"},
		Kind: format.KindDecision, Labels: []string{StandingOrderLabel},
		Created: orderTime.Format(time.RFC3339Nano), EvidenceHash: syntheticHash("order"),
	}
	// Add a cross-thread referrer pointing at the open timed todo opener.
	var openKey string
	for k, m := range msgs {
		if m.Thread == "work/timed-blocked" && m.Kind == format.KindTodo {
			openKey = k
			break
		}
	}
	refTime := now.Add(-50 * 24 * time.Hour).UTC()
	refID := fmt.Sprintf("%s_pid1_00000002", refTime.Format("2006-01-02T15-04-05.000Z"))
	refKey := base + "#" + refID
	msgs[refKey] = Message{
		Key: refKey, Namespace: base, Root: base + "/s1", Session: "s1",
		Copies: []MessageCopy{{Root: base + "/s1", Session: "s1", Agents: []string{"alice", "bob"}}},
		ID:     refID, Thread: "work/cross-ref-holder", From: "alice", To: []string{"bob"},
		Kind: format.KindStatus, Refs: []string{msgs[openKey].ID},
		Created: refTime.Format(time.RFC3339Nano), EvidenceHash: syntheticHash("cross-ref"),
	}

	cloneSnap := func(withMap bool) Snapshot {
		s := Snapshot{
			Schema:          SnapshotSchema,
			BaseRoot:        base,
			Generation:      10,
			PublishedAt:     now,
			Tasks:           map[string]Task{},
			Dismissed:       map[string]bool{},
			ActionCancelled: map[string]bool{},
			Withdrawals:     map[string]string{},
			RequestLabels:   map[string]RequestLabel{},
			Input: Input{
				Results: []NamedResult{{
					Name:   "amq",
					Result: Result{Status: StatusOK, AMQ: &AMQContext{Project: "proj"}},
				}},
			},
		}
		if withMap {
			s.Messages = make(map[string]Message, len(msgs))
			for k, m := range msgs {
				s.Messages[k] = m
			}
			s.Observations = make(map[string]MessageObservation, len(obs))
			for k, o := range obs {
				s.Observations[k] = o
			}
		}
		return s
	}

	sRef := cloneSnap(true)
	sWatch := cloneSnap(false)
	pruner := newMockWatchHistory(msgs, obs)

	const excess = 12000
	wantChanged, err := sRef.pruneWatchHistory(context.Background(), excess, nil)
	if err != nil {
		t.Fatalf("pruneWatchHistory fallback: %v", err)
	}
	gotChanged, err := sWatch.pruneWithHistory(context.Background(), pruner, excess, nil)
	if err != nil {
		t.Fatalf("pruneWithHistory: %v", err)
	}
	if gotChanged != wantChanged || !gotChanged {
		t.Fatalf("changed mismatch: got %v want %v", gotChanged, wantChanged)
	}

	var wantKept, gotKept []string
	for k := range sRef.Messages {
		wantKept = append(wantKept, k)
	}
	sort.Strings(wantKept)
	pruner.HistoryRange(func(m Message) bool {
		gotKept = append(gotKept, m.Key)
		return true
	})
	if !slices.Equal(gotKept, wantKept) {
		t.Fatalf("kept keys mismatch: got %d want %d", len(gotKept), len(wantKept))
	}
	if !slices.Contains(gotKept, orderKey) || !slices.Contains(gotKept, refKey) {
		t.Fatalf("standing order or cross-thread referrer was wrongly pruned")
	}
	if !reflect.DeepEqual(sWatch.PrunedIDs, sRef.PrunedIDs) {
		t.Fatalf("PrunedIDs mismatch")
	}
	if !sWatch.PrunedBefore.Equal(sRef.PrunedBefore) {
		t.Fatalf("PrunedBefore mismatch: got %v want %v", sWatch.PrunedBefore, sRef.PrunedBefore)
	}
	if !reflect.DeepEqual(sWatch.RetiredEvidence, sRef.RetiredEvidence) {
		t.Fatalf("RetiredEvidence mismatch:\ngot  %v\nwant %v", sWatch.RetiredEvidence, sRef.RetiredEvidence)
	}
}

// Regression test for review finding on agent-message-queue-83n7: stopped
// model-error seats must keep direct/last-ref owner progress and evidence
// inspect actions when projected through ObligationState without indexing
// s.Messages via requestIndexFor.
func TestObligationStatePreservesStoppedSeatProgress(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	base := "/tmp/board-c2-stopped"
	sessionRoot := base + "/s1"
	copies := []MessageCopy{{Root: sessionRoot, Session: "s1", Agents: []string{"lead", "worker"}}}

	todoTime := now.Add(-30 * time.Minute).UTC()
	todoID := fmt.Sprintf("%s_pid1_aaaa0001", todoTime.Format("2006-01-02T15-04-05.000Z"))
	todoKey := base + "#" + todoID
	statusTime := now.Add(-10 * time.Minute).UTC()
	statusID := fmt.Sprintf("%s_pid1_aaaa0002", statusTime.Format("2006-01-02T15-04-05.000Z"))
	statusKey := base + "#" + statusID

	crossTodoTime := now.Add(-25 * time.Minute).UTC()
	crossTodoID := fmt.Sprintf("%s_pid1_bbbb0001", crossTodoTime.Format("2006-01-02T15-04-05.000Z"))
	crossTodoKey := base + "#" + crossTodoID
	crossStatusTime := now.Add(-5 * time.Minute).UTC()
	crossStatusID := fmt.Sprintf("%s_pid1_bbbb0002", crossStatusTime.Format("2006-01-02T15-04-05.000Z"))
	crossStatusKey := base + "#" + crossStatusID

	msgs := map[string]Message{
		todoKey: {
			Key: todoKey, Namespace: base, Root: sessionRoot, Session: "s1", Copies: copies,
			ID: todoID, Thread: "work/demo-1", From: "lead", To: []string{"worker"},
			Kind: format.KindTodo, Subject: "Ship feature A",
			Context: map[string]any{format.TaskRefKey: "demo-1"},
			Created: todoTime.Format(time.RFC3339Nano), EvidenceHash: syntheticHash(todoKey),
		},
		statusKey: {
			Key: statusKey, Namespace: base, Root: sessionRoot, Session: "s1", Copies: copies,
			ID: statusID, Thread: "work/demo-1", From: "worker", To: []string{"lead"},
			Kind: format.KindStatus, Subject: "Halfway through feature A",
			Body:    "Tests pass locally; waiting on review.\n",
			Refs:    []string{todoID},
			Created: statusTime.Format(time.RFC3339Nano), EvidenceHash: syntheticHash(statusKey),
		},
		crossTodoKey: {
			Key: crossTodoKey, Namespace: base, Root: sessionRoot, Session: "s1", Copies: copies,
			ID: crossTodoID, Thread: "work/demo-2", From: "lead", To: []string{"worker"},
			Kind: format.KindTodo, Subject: "Ship feature B",
			Created: crossTodoTime.Format(time.RFC3339Nano), EvidenceHash: syntheticHash(crossTodoKey),
		},
		crossStatusKey: {
			Key: crossStatusKey, Namespace: base, Root: sessionRoot, Session: "s1", Copies: copies,
			ID: crossStatusID, Thread: "p2p/lead__worker", From: "worker", To: []string{"lead"},
			Kind: format.KindStatus, Subject: "Blocked on schema",
			Body:    "Cross-thread progress update.\n",
			Labels:  []string{"deviation"},
			Refs:    []string{crossTodoID},
			Created: crossStatusTime.Format(time.RFC3339Nano), EvidenceHash: syntheticHash(crossStatusKey),
		},
	}

	sessionFile := "/tmp/board-c2-stopped/pi-seat.jsonl"
	stop := ModelStop{At: now.Add(-time.Minute), SessionID: "seat", Model: "kimi", Class: "connection", Detail: "HTTP 503"}
	fullSnap := Snapshot{
		Schema:      SnapshotSchema,
		BaseRoot:    base,
		ProjectID:   "proj-stopped",
		Generation:  1,
		PublishedAt: now,
		publication: publicationIdentity{generation: 1, directory: base},
		Messages:    msgs,
		Usage: &UsageView{
			ModelStops: map[string]ModelStop{sessionFile: stop},
		},
		Input: Input{
			Now:   now,
			Known: map[string]string{"demo-1": "in_progress"},
			Results: []NamedResult{
				{
					Name: "amq",
					Result: Result{
						Status:     StatusOK,
						ObservedAt: now,
						Roster: []RosterEntry{{
							Session:        "s1",
							Handle:         "worker",
							ValidHandle:    true,
							Counted:        true,
							PresenceSource: "notifier_live",
							NotifierStatus: "live",
						}},
						AMQ: &AMQContext{
							BaseRoot: base,
							Sessions: []SessionInfo{{
								Name:   "s1",
								Path:   sessionRoot,
								Agents: []string{"lead", "worker"},
							}},
							Conversations: []Conversation{{
								Session:     "s1",
								Handle:      "worker",
								Provider:    "pi",
								ID:          "seat",
								State:       "ready",
								SessionFile: sessionFile,
							}},
						},
					},
				},
			},
		},
	}

	fullSnap = withLabelKeySnapshot(fullSnap, testLabelKey)
	wantModel := fullSnap.ProjectCheck(DefaultConfig(), now, Freshness{})
	obs := NewObligationState()
	gotModel := fullSnap.ProjectCheckWith(DefaultConfig(), now, Freshness{}, obs)

	if len(wantModel.openWork) != 2 || len(gotModel.openWork) != 2 {
		t.Fatalf("openWork len mismatch: got %d want %d", len(gotModel.openWork), len(wantModel.openWork))
	}
	for i := range wantModel.openWork {
		if !gotModel.openWork[i].progressKnown || gotModel.openWork[i].progressKey == "" {
			t.Fatalf("openWork[%d] missing ObligationState progress metadata: %+v", i, gotModel.openWork[i])
		}
		g := gotModel.openWork[i]
		g.progressKey = ""
		g.progressKnown = false
		if !reflect.DeepEqual(g, wantModel.openWork[i]) {
			t.Fatalf("openWork[%d] mismatch:\ngot  %+v\nwant %+v", i, gotModel.openWork[i], wantModel.openWork[i])
		}
	}

	var st Station
	for _, s := range gotModel.Stations {
		if s.Handle == "worker" {
			st = s
			break
		}
	}
	if st.State != StationModelError {
		t.Fatalf("worker state = %s; want %s", st.State, StationModelError)
	}
	wantBody := modelErrorNoticeBody("worker stopped", wantModel, st)
	gotBody := modelErrorNoticeBody("worker stopped", gotModel, st)
	if gotBody != wantBody {
		t.Fatalf("modelErrorNoticeBody mismatch:\ngot:\n%s\nwant:\n%s", gotBody, wantBody)
	}
	wantAssign := modelErrorAssignments(wantModel, st, nil)
	gotAssign := modelErrorAssignments(gotModel, st, nil)
	if gotAssign != wantAssign {
		t.Fatalf("modelErrorAssignments mismatch:\ngot:\n%s\nwant:\n%s", gotAssign, wantAssign)
	}
	if !strings.Contains(gotAssign, statusID) || !strings.Contains(gotAssign, "Tests pass locally") ||
		!strings.Contains(gotAssign, crossStatusID) || !strings.Contains(gotAssign, "Blocked on schema") {
		t.Fatalf("modelErrorAssignments missing expected progress details: %s", gotAssign)
	}
}

// Regression test for review finding on PR #2265 (agent-message-queue-83n7):
// Notify with Obligations set (watcher floor path) must stay on the compact
// watch index on recovery (empty Published) and on concurrent publication
// change, while keeping lazy evidence verification active.
func TestNotifyWatchRecoveryKeepsCompactStateAndLazyEvidence(t *testing.T) {
	store, project := acquisitionTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)

	makeEntry := func(id, threadID, kind, subject string, refs ...string) (Message, []byte) {
		e := thread.Entry{
			ID: id, Thread: threadID, From: "lead", To: []string{"worker"},
			Kind: kind, Subject: subject, Refs: refs, Body: "details\n",
			Created: now.Add(-time.Minute).Format(time.RFC3339Nano),
		}
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		return MessageFromEntry(store.BaseRoot, store.BaseRoot, "", e, evidenceDigest(raw)), raw
	}

	m1, raw1 := makeEntry("msg-1", "work/one", format.KindTodo, "First task")
	if err := store.Commit(ctx, Acquisition{
		ProjectID: project,
		Messages:  []Message{m1},
		Evidence:  [][]byte{raw1},
		Input: Input{
			Now:     now,
			Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK, ObservedAt: now}}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	heldGen1, err := store.ReadWatchState(ctx, Snapshot{})
	if err != nil {
		t.Fatal(err)
	}

	plan, _ := noticeTestPlan(t, store)
	plan.Now = func() time.Time { return now }
	plan.Obligations = NewObligationState()

	// 1. Recovery after an acquisition error (Published == nil): stays compact.
	plan.Published = nil
	rep := Notify(ctx, plan)
	if !rep.Evaluated || rep.Err != nil {
		t.Fatalf("recovery Notify failed: evaluated=%v err=%v", rep.Evaluated, rep.Err)
	}
	if rep.State.watch == nil || len(rep.State.Messages) != 0 || rep.State.evidence == nil {
		t.Fatalf("recovery Notify did not stay on compact watch state with lazy evidence: watch=%v msgs=%d evidence=%v",
			rep.State.watch != nil, len(rep.State.Messages), rep.State.evidence != nil)
	}

	// 2. Concurrent publication change (Published holds stale gen 1): stays compact.
	m2, raw2 := makeEntry("msg-2", "work/two", format.KindTodo, "Second task", m1.ID)
	if err := store.Commit(ctx, Acquisition{
		ProjectID: project,
		Messages:  []Message{m2},
		Evidence:  [][]byte{raw2},
		Input: Input{
			Now:     now.Add(time.Second),
			Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK, ObservedAt: now.Add(time.Second)}}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	plan.Published = &heldGen1
	rep2 := Notify(ctx, plan)
	if !rep2.Evaluated || rep2.Err != nil {
		t.Fatalf("concurrent-change Notify failed: evaluated=%v err=%v", rep2.Evaluated, rep2.Err)
	}
	if rep2.State.Generation <= heldGen1.Generation || rep2.State.watch == nil || len(rep2.State.Messages) != 0 || rep2.State.evidence == nil {
		t.Fatalf("concurrent-change Notify did not reload compact watch state: gen=%d watch=%v msgs=%d evidence=%v",
			rep2.State.Generation, rep2.State.watch != nil, len(rep2.State.Messages), rep2.State.evidence != nil)
	}

	// A replacement index used to retain the cold grouping links after a warm reduction.
	if n := len(rep2.State.watch.cold.rows); n != 0 {
		t.Fatalf("watch retained %d cold grouping links after publisher change", n)
	}

	// 3. Reused held watch state still surfaces lazy evidence corruption via EvidenceError.
	heldGen2, err := store.ReadWatchState(ctx, Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	evPath := filepath.Join(store.Dir, "evidence", m2.EvidenceHash+".json")
	if err := os.WriteFile(evPath, []byte(`{"corrupt":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	plan.Published = &heldGen2
	plan.Obligations = NewObligationState()
	rep3 := Notify(ctx, plan)
	if rep3.Evaluated || rep3.Err == nil {
		t.Fatalf("corrupt evidence on reused watch state must fail closed: evaluated=%v err=%v", rep3.Evaluated, rep3.Err)
	}
}

// Regression test for soak diagnosis on agent-message-queue-83n7: compact
// HistoryReader reductions drop expired cachedOpenOb entries below cutoff,
// and must reset and recover them whenever cutoff widens (earlier non-zero or
// zero cutoff).
func TestObligationStateCutoffWideningCompactReader(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	base := "/tmp/board-c2-cutoff"
	s1 := base + "/s1"
	copies := []MessageCopy{{Root: s1, Session: "s1", Agents: []string{"alice", "bob"}}}

	oldAt := now.Add(-10 * 24 * time.Hour).UTC()
	oldID := fmt.Sprintf("%s_pid1_aaaa0001", oldAt.Format("2006-01-02T15-04-05.000Z"))
	oldKey := base + "#" + oldID
	midAt := now.Add(-5 * 24 * time.Hour).UTC()
	midID := fmt.Sprintf("%s_pid1_bbbb0001", midAt.Format("2006-01-02T15-04-05.000Z"))
	midKey := base + "#" + midID
	newAt := now.Add(-1 * time.Hour).UTC()
	newID := fmt.Sprintf("%s_pid1_cccc0001", newAt.Format("2006-01-02T15-04-05.000Z"))
	newKey := base + "#" + newID

	msgs := map[string]Message{
		oldKey: {
			Key: oldKey, Namespace: base, Root: s1, Session: "s1", Copies: copies,
			ID: oldID, Thread: "work/old", From: "alice", To: []string{"bob"},
			Kind: format.KindTodo, Subject: "Old open task",
			Created: oldAt.Format(time.RFC3339Nano), EvidenceHash: syntheticHash(oldKey),
		},
		midKey: {
			Key: midKey, Namespace: base, Root: s1, Session: "s1", Copies: copies,
			ID: midID, Thread: "work/mid", From: "alice", To: []string{"bob"},
			Kind: format.KindTodo, Subject: "Mid open task",
			Created: midAt.Format(time.RFC3339Nano), EvidenceHash: syntheticHash(midKey),
		},
		newKey: {
			Key: newKey, Namespace: base, Root: s1, Session: "s1", Copies: copies,
			ID: newID, Thread: "work/new", From: "alice", To: []string{"bob"},
			Kind: format.KindTodo, Subject: "New open task",
			Created: newAt.Format(time.RFC3339Nano), EvidenceHash: syntheticHash(newKey),
		},
	}

	snap := Snapshot{
		Schema:      SnapshotSchema,
		BaseRoot:    base,
		ProjectID:   "proj-cutoff",
		Generation:  1,
		PublishedAt: now,
		publication: publicationIdentity{generation: 1, directory: base},
		Messages:    msgs,
	}
	hr := newMockWatchHistory(msgs, nil)
	obs := NewObligationState()

	// 1. Narrow cutoff (2 days): only newKey retained; expired oldKey/midKey dropped.
	open1, _, work1, _, _, err := obs.projectWithHistory(context.Background(), snap, hr, now.Add(-2*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(open1) != 1 || !open1[newKey] || len(work1) != 1 {
		t.Fatalf("narrow cutoff open=%v work=%d; want only newKey", open1, len(work1))
	}
	cachedCount := 0
	for _, ct := range obs.threads {
		cachedCount += len(ct.openObs)
	}
	if cachedCount != 1 {
		t.Fatalf("narrow cutoff cached %d openObs; want 1 (expired dropped)", cachedCount)
	}

	// 2. Widen cutoff to 7 days: midKey must be recovered.
	open2, _, work2, _, _, err := obs.projectWithHistory(context.Background(), snap, hr, now.Add(-7*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(open2) != 2 || !open2[midKey] || !open2[newKey] || len(work2) != 2 {
		t.Fatalf("widened 7d cutoff open=%v work=%d; want midKey+newKey", open2, len(work2))
	}

	// 3. Widen cutoff to zero (all history): oldKey must also be recovered.
	open3, _, work3, _, _, err := obs.projectWithHistory(context.Background(), snap, hr, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(open3) != 3 || !open3[oldKey] || !open3[midKey] || !open3[newKey] || len(work3) != 3 {
		t.Fatalf("zero cutoff open=%v work=%d; want all 3 keys", open3, len(work3))
	}
}

type mockWatchBaseSpanPruner struct {
	*mockWatchHistory
	baseLens      map[string]int
	envelopeLoads atomic.Int64
	mu            sync.Mutex
	loadedKeys    []string
}

func (m *mockWatchBaseSpanPruner) historyBaseRowLen(key string) (int, bool) {
	n, ok := m.baseLens[key]
	return n, ok && n > 0
}

func (m *mockWatchBaseSpanPruner) HistoryLoad(ctx context.Context, key string) (Message, error) {
	m.mu.Lock()
	m.loadedKeys = append(m.loadedKeys, key)
	m.mu.Unlock()
	return m.mockWatchHistory.HistoryLoad(ctx, key)
}

func (m *mockWatchBaseSpanPruner) HistoryEnvelope(ctx context.Context, key string) (Message, error) {
	m.envelopeLoads.Add(1)
	if err := ctx.Err(); err != nil {
		return Message{}, err
	}
	msg, ok := m.full[key]
	if !ok {
		return Message{}, fmt.Errorf("missing %s", key)
	}
	msg.Body = ""
	msg.Derived = nil
	return msg, nil
}

// Regression test for soak diagnosis on agent-message-queue-83n7:
// pruneWithHistory uses canonical base-row byte lengths for unchanged rows
// without reloading evidence, falls back to HistoryLoad for overlaid rows, and
// keeps exact kept/retired parity with pruneHistory.
func TestPruneWatchHistoryUsesBaseRowLenWithoutReloading(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	base := "/tmp/board-c2-prune-span"
	msgs := makeWatchTestCorpus(base, now, 30, 8)
	obsMap := make(map[string]MessageObservation, len(msgs))
	for k := range msgs {
		obsMap[k] = MessageObservation{FirstSeen: now.Add(-2 * time.Hour), Bootstrap: true}
	}

	sRef := Snapshot{
		Schema:          SnapshotSchema,
		BaseRoot:        base,
		ProjectID:       "proj-span",
		Generation:      1,
		PublishedAt:     now,
		Messages:        maps.Clone(msgs),
		Observations:    maps.Clone(obsMap),
		Dismissed:       map[string]bool{},
		ActionCancelled: map[string]bool{},
	}
	sWatch := Snapshot{
		Schema:          SnapshotSchema,
		BaseRoot:        base,
		ProjectID:       "proj-span",
		Generation:      1,
		PublishedAt:     now,
		Dismissed:       map[string]bool{},
		ActionCancelled: map[string]bool{},
	}

	const excess = 25 << 10
	if !sRef.pruneHistory(excess, nil) {
		t.Fatal("reference pruneHistory reported no change")
	}

	// Pick a deterministic retired key to omit from baseLens so the test always
	// exercises both the base-span fast path and the HistoryLoad fallback.
	var retiredKeys []string
	for k := range msgs {
		if _, kept := sRef.Messages[k]; !kept {
			retiredKeys = append(retiredKeys, k)
		}
	}
	sort.Strings(retiredKeys)
	if len(retiredKeys) < 2 {
		t.Fatalf("expected at least 2 retired keys, got %d", len(retiredKeys))
	}
	overlaidKey := retiredKeys[0]

	baseLens := make(map[string]int, len(msgs)-1)
	for k, m := range msgs {
		if k == overlaidKey {
			continue
		}
		m.Body = ""
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		baseLens[k] = len(raw)
	}

	pruner := &mockWatchBaseSpanPruner{
		mockWatchHistory: newMockWatchHistory(msgs, obsMap),
		baseLens:         baseLens,
	}
	changed, err := sWatch.pruneWithHistory(context.Background(), pruner, excess, nil)
	if err != nil {
		t.Fatalf("pruneWithHistory: %v", err)
	}
	if !changed {
		t.Fatal("pruneWithHistory reported no change")
	}

	// Verify exact kept/retired parity.
	var wantKept, gotKept []string
	for k := range sRef.Messages {
		wantKept = append(wantKept, k)
	}
	sort.Strings(wantKept)
	pruner.HistoryRange(func(m Message) bool {
		gotKept = append(gotKept, m.Key)
		return true
	})
	if !slices.Equal(gotKept, wantKept) {
		t.Fatalf("kept keys mismatch: got %d want %d", len(gotKept), len(wantKept))
	}
	if !reflect.DeepEqual(sWatch.PrunedIDs, sRef.PrunedIDs) || !reflect.DeepEqual(sWatch.RetiredEvidence, sRef.RetiredEvidence) {
		t.Fatalf("PrunedIDs or RetiredEvidence mismatch")
	}
	// HistoryLoad must be called only for the single overlaid retired row, not
	// for any of the retired rows that had canonical base spans.
	if want := []string{overlaidKey}; !slices.Equal(pruner.loadedKeys, want) {
		t.Fatalf("pruneWithHistory loaded %v; want %v", pruner.loadedKeys, want)
	}
}
