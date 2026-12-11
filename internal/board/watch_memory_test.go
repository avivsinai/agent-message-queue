package board

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"runtime"
	"sort"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func measureAllocBytes(fn func()) uint64 {
	// Warm once so package init / lazy buffers do not skew the measurement.
	fn()
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	const runs = 3
	for range runs {
		fn()
	}
	runtime.ReadMemStats(&after)
	return (after.TotalAlloc - before.TotalAlloc) / runs
}

// Bead agent-message-queue-83n7: ProjectCheck built requestNamespaces twice per
// pass (once in projectAsks and once in answeredDoorQuestions) and grew entry
// slices/maps from zero capacity.
func TestProjectCheckComputesRequestNamespacesOnce(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	const total = 2000
	msgs := make(map[string]Message, total+3)
	for i := range total {
		id := fmt.Sprintf("2026-12-11T00-00-%02d.%03dZ_pid1_%04x", i/1000, i%1000, i)
		key := "/base#" + id
		msgs[key] = Message{
			Key: key, ID: id, Root: "/base/s1", Session: "s1", Namespace: "/base",
			Thread: fmt.Sprintf("work/t-%d", i%40), From: "coder", To: []string{"lead"},
			Kind: "status", Created: now.Add(-time.Hour).Format(time.RFC3339),
			Copies: []MessageCopy{{Root: "/base/s1", Session: "s1", Agents: []string{"coder", "lead"}}},
		}
	}
	// One answered one-way-door question to user and one open agent todo.
	doorID := "2026-12-11T10-00-00.000Z_pid1_door"
	doorKey := "/base#" + doorID
	msgs[doorKey] = Message{
		Key: doorKey, ID: doorID, Root: "/base/s1", Session: "s1", Namespace: "/base",
		Thread: "work/door", From: "lead", To: []string{"user"}, Kind: "question",
		Subject: "Approve release", Created: now.Add(-2 * time.Hour).Format(time.RFC3339),
		Context: map[string]any{"task_ref": "demo-9", "decision": map[string]any{"door": "one-way", "blocking": true, "if_later": "the door waits", "options": []any{map[string]any{"label": "Go"}, map[string]any{"label": "Not yet"}}}},
		Copies:  []MessageCopy{{Root: "/base/s1", Session: "s1", Agents: []string{"lead", "user"}}},
	}
	ansID := "2026-12-11T10-05-00.000Z_pid1_answ"
	ansKey := "/base#" + ansID
	msgs[ansKey] = Message{
		Key: ansKey, ID: ansID, Root: "/base/s1", Session: "s1", Namespace: "/base",
		Thread: "work/door", From: "user", To: []string{"lead"}, Kind: "answer",
		Refs: []string{doorID}, Created: now.Add(-115 * time.Minute).Format(time.RFC3339),
		Copies: []MessageCopy{{Root: "/base/s1", Session: "s1", Agents: []string{"lead", "user"}}},
	}
	askID := "2026-12-11T11-00-00.000Z_pid1_ask1"
	askKey := "/base#" + askID
	msgs[askKey] = Message{
		Key: askKey, ID: askID, Root: "/base/s1", Session: "s1", Namespace: "/base",
		Thread: "work/ask", From: "lead", To: []string{"coder"}, Kind: "todo",
		Subject: "Ship fix", Created: now.Add(-time.Hour).Format(time.RFC3339),
		ReplyBy: now.Add(time.Hour).Format(time.RFC3339),
		Copies:  []MessageCopy{{Root: "/base/s1", Session: "s1", Agents: []string{"lead", "coder"}}},
	}
	snap := Snapshot{
		Schema:      SnapshotSchema,
		Generation:  1,
		PublishedAt: now,
		Messages:    msgs,
		Input: Input{
			Results: []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, AMQ: &AMQContext{Project: "demo"}}}},
		},
	}
	cfg := DefaultConfig()
	model := snap.ProjectCheck(cfg, now, Freshness{})
	if !model.AnsweredDoors["demo-9"] {
		t.Fatalf("AnsweredDoors missing demo-9: %+v", model.AnsweredDoors)
	}
	if len(model.Asks) != 1 || model.Asks[0].Key != askKey {
		t.Fatalf("Asks = %+v, want 1 ask %s", model.Asks, askKey)
	}

	gotBytes := measureAllocBytes(func() {
		_ = snap.ProjectCheck(cfg, now, Freshness{})
	})
	const maxBytes = 2_400_000
	if gotBytes > maxBytes {
		t.Fatalf("ProjectCheck allocated %d bytes for %d messages, want <= %d", gotBytes, len(msgs), maxBytes)
	}
}

func referenceDigestFacts(a Acquisition) string {
	in := factsDigestInput{
		Schema:         "amq/board-facts-digest/v1",
		Config:         a.Input.Config,
		Known:          a.Input.Known,
		Usage:          usageFacts(a.Usage),
		UsageSt:        a.UsageState,
		AnswerReceipts: a.AnswerReceipts,
	}
	results := append([]NamedResult(nil), a.Input.Results...)
	sort.SliceStable(results, func(i, j int) bool { return results[i].Name < results[j].Name })
	for _, nr := range results {
		r := nr.Result
		r.ObservedAt = time.Time{}
		if nr.Name == "codex-goals" && r.Status == StatusOK {
			r.Detail = ""
		}
		r.Items = canonicalItems(r.Items)
		if nr.Name == "amq" {
			r = canonicalAMQClocks(r)
		}
		in.Results = append(in.Results, factsDigestResult{Name: nr.Name, Result: r})
	}
	msgs := append([]Message(nil), a.Messages...)
	sort.SliceStable(msgs, func(i, j int) bool { return msgs[i].Key < msgs[j].Key })
	for _, m := range msgs {
		copies := append([]MessageCopy(nil), m.Copies...)
		sort.SliceStable(copies, func(i, j int) bool {
			if copies[i].Root != copies[j].Root {
				return copies[i].Root < copies[j].Root
			}
			return copies[i].Session < copies[j].Session
		})
		in.Msgs = append(in.Msgs, factsDigestMessage{Key: m.Key, Hash: m.EvidenceHash, Root: m.Root, Session: m.Session, Created: m.Created, Copies: copies})
	}
	b, _ := json.Marshal(in)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Bead agent-message-queue-83n7: DigestFacts copied the full message slice and
// marshaled the entire acquisition to a single multi-MB buffer just to SHA-256
// hash it on every pass.
func TestDigestFactsStreamsWithoutFullSnapshotBuffer(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		acq  Acquisition
	}{
		{
			name: "empty messages",
			acq:  Acquisition{Input: Input{Config: DefaultConfig(), Known: map[string]string{"a": "b"}}},
		},
		{
			name: "unsorted messages copies html chars usage and receipts",
			acq: Acquisition{
				Input: Input{
					Config: DefaultConfig(),
					Known:  map[string]string{"k<1>": "v&2"},
					Results: []NamedResult{
						{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now}},
						{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now}},
					},
				},
				Usage:      &UsageView{Fleet: []Usage{{Label: "last 5 h", WindowFrom: now.Add(-time.Hour), WindowTo: now}}, Accounts: []AccountUsage{{Limits: []usage.Limit{{Source: appServer, AsOf: now}}}}},
				UsageState: "ready",
				AnswerReceipts: map[string]AnswerReceipt{
					"/base#a1": {Asker: "lead", ReadAt: now},
				},
				Messages: []Message{
					{
						Key: "/base#m2", ID: "m2", EvidenceHash: "h2<>&", Root: "/base/s2", Session: "s2", Created: "2026-12-11T00:00:02Z",
						Copies: []MessageCopy{
							{Root: "/base/s2", Session: "s2", Agents: []string{"b", "a"}},
							{Root: "/base/s1", Session: "s1", Agents: []string{"c"}},
						},
					},
					{
						Key: "/base#m1", ID: "m1", EvidenceHash: "h1", Root: "/base", Session: "", Created: "2026-12-11T00:00:01Z",
						Copies: nil,
					},
				},
			},
		},
		{
			name: "root paths with control bytes",
			acq: Acquisition{
				Messages: []Message{
					{Key: "/work/\fdir#m1", Root: "/work/\fdir", Session: "s1", Created: "2026-12-11T00:00:00Z"},
					{Key: "/work/\bdir#m2", Root: "/work/\bdir", Session: "s1", Created: "2026-12-11T00:00:01Z"},
				},
			},
		},
		{
			// PR #2252 review: out-of-range timestamps must not panic or emit a partial digest.
			name: "unmarshalable header timestamp",
			acq: Acquisition{
				Usage:    &UsageView{Fleet: []Usage{{Label: "total", WindowFrom: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}}},
				Messages: []Message{{Key: "/base#m1", Root: "/base", Created: "2026-12-11T00:00:00Z"}},
			},
		},
		{
			name: "unmarshalable answer receipt timestamp",
			acq: Acquisition{
				AnswerReceipts: map[string]AnswerReceipt{
					"/base#a1": {Asker: "lead", ReadAt: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)},
				},
				Messages: []Message{{Key: "/base#m1", Root: "/base", Created: "2026-12-11T00:00:00Z"}},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := DigestFacts(tc.acq), referenceDigestFacts(tc.acq); got != want {
				t.Fatalf("DigestFacts mismatch:\n got  %s\n want %s", got, want)
			}
		})
	}

	const total = 2000
	msgs := make([]Message, total)
	for i := range total {
		id := fmt.Sprintf("2026-12-11T00-00-%02d.%03dZ_pid1_%04x", i/1000, i%1000, i)
		msgs[i] = Message{
			Key: "/base#" + id, ID: id, EvidenceHash: fmt.Sprintf("%064x", i),
			Root: "/base/session1", Session: "session1", Created: "2026-12-11T00:00:00Z",
			Copies: []MessageCopy{{Root: "/base/session1", Session: "session1", Agents: []string{"agy", "claude", "codex-lead"}}},
		}
	}
	large := Acquisition{
		Input: Input{
			Config:  DefaultConfig(),
			Results: []NamedResult{{Name: "amq", Result: Result{Status: StatusOK}}},
		},
		Messages: msgs,
	}
	if got, want := DigestFacts(large), referenceDigestFacts(large); got != want {
		t.Fatalf("large DigestFacts mismatch:\n got  %s\n want %s", got, want)
	}
	gotBytes := measureAllocBytes(func() {
		_ = DigestFacts(large)
	})
	const maxBytes = 128_000
	if gotBytes > maxBytes {
		t.Fatalf("DigestFacts allocated %d bytes for %d messages, want <= %d", gotBytes, total, maxBytes)
	}
}
