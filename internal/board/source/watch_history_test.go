package source

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type watchSourceMockHistory struct {
	full       map[string]board.Message
	sortedKeys []string
	threads    []string
	byThread   map[string][]string
	loads      atomic.Int64
}

func newWatchSourceMockHistory(msgs map[string]board.Message) *watchSourceMockHistory {
	h := &watchSourceMockHistory{
		full:     make(map[string]board.Message, len(msgs)),
		byThread: map[string][]string{},
	}
	for k, m := range msgs {
		h.full[k] = m
		h.sortedKeys = append(h.sortedKeys, k)
		h.byThread[m.Thread] = append(h.byThread[m.Thread], k)
	}
	sort.Strings(h.sortedKeys)
	for th := range h.byThread {
		sort.Strings(h.byThread[th])
		h.threads = append(h.threads, th)
	}
	sort.Strings(h.threads)
	return h
}

func stripWatchSourceMeta(m board.Message) board.Message {
	return board.Message{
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

func (h *watchSourceMockHistory) HistoryMeta(key string) (board.Message, bool) {
	m, ok := h.full[key]
	if !ok {
		return board.Message{}, false
	}
	return stripWatchSourceMeta(m), true
}

func (h *watchSourceMockHistory) HistoryRange(yield func(board.Message) bool) {
	for _, k := range h.sortedKeys {
		if !yield(stripWatchSourceMeta(h.full[k])) {
			return
		}
	}
}

func (h *watchSourceMockHistory) HistoryLoad(_ context.Context, key string) (board.Message, error) {
	h.loads.Add(1)
	m, ok := h.full[key]
	if !ok {
		return board.Message{}, fmt.Errorf("missing %s", key)
	}
	return m, nil
}

func (h *watchSourceMockHistory) HistoryThreads(yield func(string) bool) {
	for _, th := range h.threads {
		if !yield(th) {
			return
		}
	}
}

func (h *watchSourceMockHistory) HistoryThread(th string, yield func(board.Message) bool) {
	for _, k := range h.byThread[th] {
		if !yield(stripWatchSourceMeta(h.full[k])) {
			return
		}
	}
}

type streamMockRunner struct {
	listCalls   int
	exportCalls int
	agentArgs   []string
	lastStdin   string
	listJSON    []byte
	exportByID  map[string]thread.Entry
}

func (r *streamMockRunner) WithInput(in io.Reader) board.Runner {
	return &streamMockChild{parent: r, stdin: in}
}

type streamMockChild struct {
	parent *streamMockRunner
	stdin  io.Reader
}

func (c *streamMockChild) Run(ctx context.Context, dir string, argv []string) ([]byte, error) {
	return c.RunLimited(ctx, dir, argv, 64<<20)
}

func (c *streamMockChild) RunLimited(ctx context.Context, dir string, argv []string, maxOut int) ([]byte, error) {
	var out []byte
	err := c.RunStream(ctx, dir, argv, maxOut, func(r io.Reader) error {
		var rerr error
		out, rerr = io.ReadAll(r)
		return rerr
	})
	return out, err
}

func (c *streamMockChild) RunStream(ctx context.Context, dir string, argv []string, maxOut int, consume func(io.Reader) error) error {
	if c.stdin != nil {
		b, err := io.ReadAll(c.stdin)
		if err != nil {
			return err
		}
		c.parent.lastStdin = string(b)
	}
	return c.parent.RunStream(ctx, dir, argv, maxOut, consume)
}

func (r *streamMockRunner) Run(ctx context.Context, dir string, argv []string) ([]byte, error) {
	return r.RunLimited(ctx, dir, argv, 64<<20)
}

func (r *streamMockRunner) RunLimited(ctx context.Context, dir string, argv []string, maxOut int) ([]byte, error) {
	var out []byte
	err := r.RunStream(ctx, dir, argv, maxOut, func(rd io.Reader) error {
		var rerr error
		out, rerr = io.ReadAll(rd)
		return rerr
	})
	return out, err
}

func (r *streamMockRunner) RunStream(_ context.Context, _ string, argv []string, _ int, consume func(io.Reader) error) error {
	if len(argv) >= 3 && argv[0] == "amq" && argv[1] == "thread" && argv[2] == "list" {
		r.listCalls++
		return consume(bytes.NewReader(r.listJSON))
	}
	if len(argv) >= 2 && argv[0] == "amq" && argv[1] == "thread" {
		r.exportCalls++
		for i, arg := range argv {
			if arg == "--agents" && i+1 < len(argv) {
				r.agentArgs = append(r.agentArgs, argv[i+1])
				if strings.Contains(argv[i+1], "--session") {
					return fmt.Errorf("agent handle must not start with '-': --session")
				}
			}
		}
		var entries []thread.Entry
		for i := 0; i < len(argv)-1; i++ {
			if argv[i] == "--message-ids" {
				for _, id := range strings.Split(argv[i+1], ",") {
					if e, ok := r.exportByID[id]; ok {
						entries = append(entries, e)
					}
				}
			}
		}
		raw, _ := json.Marshal(entries)
		return consume(bytes.NewReader(raw))
	}
	return fmt.Errorf("unexpected command: %v", argv)
}

func buildListJSON(base string, byThread map[string][]board.Message) []byte {
	type rootRec struct {
		Root       string   `json:"root"`
		Session    string   `json:"session"`
		Agents     []string `json:"agents"`
		MessageIDs []string `json:"message_ids"`
	}
	type threadRec struct {
		ID         string    `json:"thread_id"`
		MessageIDs []string  `json:"message_ids"`
		Roots      []rootRec `json:"roots"`
	}
	var threads []threadRec
	names := make([]string, 0, len(byThread))
	for th := range byThread {
		names = append(names, th)
	}
	sort.Strings(names)
	for _, th := range names {
		msgs := byThread[th]
		byRoot := map[string]*rootRec{}
		var ids []string
		for _, m := range msgs {
			ids = append(ids, m.ID)
			for _, cp := range m.Copies {
				rk := cp.Root + "\x00" + cp.Session + "\x00" + strings.Join(cp.Agents, ",")
				rr := byRoot[rk]
				if rr == nil {
					rr = &rootRec{Root: cp.Root, Session: cp.Session, Agents: cp.Agents}
					byRoot[rk] = rr
				}
				rr.MessageIDs = append(rr.MessageIDs, m.ID)
			}
		}
		var roots []rootRec
		for _, rr := range byRoot {
			roots = append(roots, *rr)
		}
		sort.Slice(roots, func(i, j int) bool { return roots[i].Root < roots[j].Root })
		threads = append(threads, threadRec{ID: th, MessageIDs: ids, Roots: roots})
	}
	doc := map[string]any{
		"schema":    "amq/thread-list/v1",
		"base_root": base,
		"threads":   threads,
		"coverage":  map[string]any{"complete": true, "skipped": []any{}},
	}
	raw, _ := json.Marshal(doc)
	return raw
}

// Regression test for bead agent-message-queue-83n7: WatchHistory must skip
// amq thread list on quiet passes via its directory-mtime gate, honor the
// 10-minute reconciliation tick and new-file/new-agent invalidation, stream
// thread listings into small deltas + ObservedHistory.Omitted, and match
// full ReadHistory FactsDigest byte-for-byte.
func TestWatchHistoryGateAndStreamingDeltaBoundsAllocations(t *testing.T) {
	base := t.TempDir()
	s1 := filepath.Join(base, "session1")
	for _, agent := range []string{"alice", "bob"} {
		for _, sub := range []string{"inbox/new", "inbox/cur", "outbox/sent"} {
			if err := os.MkdirAll(filepath.Join(s1, "agents", agent, sub), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Backdate directory mtimes so the 2s coarse-mtime guard is satisfied without sleeping.
	now := time.Now().UTC().Truncate(time.Second)
	past := now.Add(-30 * time.Second)
	_ = filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
		if err == nil {
			_ = os.Chtimes(p, past, past)
		}
		return nil
	})

	const threadCount, perThread = 80, 25
	held := make(map[string]board.Message, threadCount*perThread)
	byThread := make(map[string][]board.Message, threadCount)
	seq := 0
	var firstKey, secondKey string
	for th := 0; th < threadCount; th++ {
		tid := fmt.Sprintf("work/t-%03d", th)
		for j := 0; j < perThread; j++ {
			seq++
			ts := past.Add(-time.Duration(threadCount*perThread-seq) * time.Second)
			id := fmt.Sprintf("%s_pid1_%08x", ts.Format("2006-01-02T15-04-05.000Z"), seq)
			sum := sha256.Sum256([]byte(id))
			m := board.Message{
				Key: base + "#" + id, Namespace: base, Root: s1, Session: "session1",
				Copies:       []board.MessageCopy{{Root: s1, Session: "session1", Agents: []string{"alice", "bob"}}},
				ID:           id,
				Thread:       tid,
				From:         "alice",
				To:           []string{"bob"},
				Kind:         format.KindStatus,
				Subject:      "msg",
				Created:      ts.Format(time.RFC3339Nano),
				EvidenceHash: hex.EncodeToString(sum[:]),
			}
			held[m.Key] = m
			byThread[tid] = append(byThread[tid], m)
			if firstKey == "" {
				firstKey = m.Key
			} else if secondKey == "" {
				secondKey = m.Key
			}
		}
	}

	hr := newWatchSourceMockHistory(held)
	runner := &streamMockRunner{
		listJSON:   buildListJSON(base, byThread),
		exportByID: map[string]thread.Entry{},
	}
	clock := now
	env := board.Env{Dir: base, Now: func() time.Time { return clock }, Run: runner}
	var wh WatchHistory

	// Pass 1: initial scan populates the gate with zero delta and streams known entries.
	res, delta, blobs, _, obs := wh.Read(context.Background(), env, base, nil, 10, hr)
	if res.Status != board.StatusOK || len(delta) != 0 || len(blobs) != 0 || len(obs.Omitted) != 0 {
		t.Fatalf("pass 1 unexpected: status=%s delta=%d blobs=%d omitted=%d", res.Status, len(delta), len(blobs), len(obs.Omitted))
	}
	if runner.listCalls != 1 || runner.exportCalls != 0 {
		t.Fatalf("pass 1 calls: list=%d export=%d; want 1, 0", runner.listCalls, runner.exportCalls)
	}
	if lines := strings.Count(runner.lastStdin, "\n"); lines != len(held) {
		t.Fatalf("known-entries stdin lines=%d; want %d", lines, len(held))
	}

	// Pass 2: quiet pass hits the mtime gate with 0 subprocess calls and tiny allocs.
	clock = now.Add(5 * time.Second)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	res2, delta2, _, _, obs2 := wh.Read(context.Background(), env, base, nil, 10, hr)
	runtime.ReadMemStats(&after)
	if res2.Status != board.StatusOK || len(delta2) != 0 || obs2 == nil || obs2.Base != hr {
		t.Fatalf("pass 2 unexpected: status=%s delta=%d obs=%+v", res2.Status, len(delta2), obs2)
	}
	if runner.listCalls != 1 {
		t.Fatalf("quiet pass did not skip amq thread list (listCalls=%d)", runner.listCalls)
	}
	if quietAlloc := after.TotalAlloc - before.TotalAlloc; quietAlloc > 64<<10 {
		t.Fatalf("quiet WatchHistory.Read allocated %d B; want <= 64 KiB", quietAlloc)
	}

	// Pass 3: 10-minute reconciliation tick forces a rescan even with unchanged mtimes.
	clock = now.Add(watchHistoryReconcileInterval + time.Second)
	res3, delta3, _, _, _ := wh.Read(context.Background(), env, base, nil, 10, hr)
	if res3.Status != board.StatusOK || len(delta3) != 0 || runner.listCalls != 2 {
		t.Fatalf("reconcile pass unexpected: status=%s delta=%d listCalls=%d", res3.Status, len(delta3), runner.listCalls)
	}

	// Pass 4: dirty mailbox (new file written), 1 new message + 1 copy-updated + 1 disappeared.
	clock = clock.Add(5 * time.Second)
	inboxFile := filepath.Join(s1, "agents", "alice", "inbox", "new", "msg.md")
	if err := os.WriteFile(inboxFile, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(filepath.Dir(inboxFile), clock, clock)

	// Mutate bus listing: drop firstKey, update copies of secondKey, add 1 new message.
	dirtyByThread := make(map[string][]board.Message, len(byThread))
	for th, list := range byThread {
		for _, m := range list {
			if m.Key == firstKey {
				continue
			}
			if m.Key == secondKey {
				m.Copies = []board.MessageCopy{{Root: s1, Session: "session1", Agents: []string{"alice", "bob", "carol"}}}
			}
			dirtyByThread[th] = append(dirtyByThread[th], m)
		}
	}
	newID := fmt.Sprintf("%s_pid1_99990001", clock.Format("2006-01-02T15-04-05.000Z"))
	newEntry := thread.Entry{
		ID: newID, Thread: "work/t-000", From: "bob", To: []string{"alice"},
		Kind: format.KindStatus, Subject: "new msg", Body: "body text",
		Created: clock.Format(time.RFC3339Nano),
	}
	runner.exportByID[newID] = newEntry
	dirtyByThread["work/t-000"] = append(dirtyByThread["work/t-000"], board.Message{
		Key: base + "#" + newID, Namespace: base, Root: s1, Session: "session1",
		Copies: []board.MessageCopy{{Root: s1, Session: "session1", Agents: []string{"alice", "bob"}}},
		ID:     newID, Thread: "work/t-000",
	})
	runner.listJSON = buildListJSON(base, dirtyByThread)

	res4, delta4, blobs4, _, obs4 := wh.Read(context.Background(), env, base, nil, 10, hr)
	if res4.Status != board.StatusOK {
		t.Fatalf("dirty pass failed: %+v", res4)
	}
	if runner.listCalls != 3 || runner.exportCalls != 1 {
		t.Fatalf("dirty pass calls: list=%d export=%d; want 3, 1", runner.listCalls, runner.exportCalls)
	}
	if len(delta4) != 2 || len(blobs4) != 1 {
		t.Fatalf("dirty pass delta=%d blobs=%d; want 2 (1 new + 1 copy-changed), 1", len(delta4), len(blobs4))
	}
	if !obs4.Omitted[firstKey] || len(obs4.Omitted) != 1 {
		t.Fatalf("dirty pass omitted=%v; want only %s", obs4.Omitted, firstKey)
	}

	// Verify FactsDigest parity between WatchHistory ObservedHistory and full ReadHistory.
	_, fullMsgs, _, _ := ReadHistory(context.Background(), env, base, nil, held)
	wantDigest := board.DigestFacts(board.Acquisition{Messages: fullMsgs})
	gotDigest := board.DigestFactsObserved(board.Acquisition{}, obs4)
	if gotDigest != wantDigest {
		t.Fatalf("FactsDigest mismatch between WatchHistory and ReadHistory: got %s want %s", gotDigest, wantDigest)
	}

	// Pass 5: new agent directory trips the gate even after arming cleanly.
	hrClean := newWatchSourceMockHistory(held)
	runner.listJSON = buildListJSON(base, byThread)
	runner.listCalls = 0
	clock = clock.Add(5 * time.Second)
	past2 := clock.Add(-10 * time.Second)
	_ = filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
		if err == nil {
			_ = os.Chtimes(p, past2, past2)
		}
		return nil
	})
	_, _, _, _, _ = wh.Read(context.Background(), env, base, nil, 11, hrClean)
	if runner.listCalls != 1 {
		t.Fatalf("expected 1 scan to arm gate, got %d", runner.listCalls)
	}
	// Adding a new agent directory under session1/agents must invalidate the gate.
	newAgent := filepath.Join(s1, "agents", "carol", "inbox", "new")
	if err := os.MkdirAll(newAgent, 0o700); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(5 * time.Second)
	_, _, _, _, _ = wh.Read(context.Background(), env, base, nil, 11, hrClean)
	if runner.listCalls != 2 {
		t.Fatalf("new agent directory did not invalidate mtime gate (listCalls=%d)", runner.listCalls)
	}
}

// Regression test for review finding on PR #2265 (agent-message-queue-83n7):
// parseThreadListStream must reject trailing tokens or a second JSON document
// after the closing brace, matching json.Unmarshal's whole-document contract.
func TestParseThreadListStreamRejectsTrailingData(t *testing.T) {
	valid := `{"schema":"amq/thread-list/v1","base_root":"/queue","coverage":{"complete":true},"threads":[]}`
	if _, _, _, _, err := parseThreadListStream(strings.NewReader(valid+" \n\t "), func(watchThreadRecord) {}); err != nil {
		t.Fatalf("valid document with trailing whitespace failed: %v", err)
	}
	for _, bad := range []struct {
		name string
		data string
	}{
		{name: "two JSON documents", data: valid + "\n{}\n"},
		{name: "trailing garbage", data: valid + " junk"},
	} {
		t.Run(bad.name, func(t *testing.T) {
			if _, _, _, _, err := parseThreadListStream(strings.NewReader(bad.data), func(watchThreadRecord) {}); err == nil {
				t.Fatalf("expected error for %s, got nil", bad.name)
			}
		})
	}
}
