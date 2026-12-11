package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

type captureRunner map[string][]byte

func (r captureRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	out, ok := r[strings.Join(argv, " ")]
	if !ok {
		return nil, fmt.Errorf("unexpected command %v", argv)
	}
	return out, nil
}
func (r captureRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

type historyRunnerFunc func([]string) ([]byte, error)

func (f historyRunnerFunc) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	return f(argv)
}

func (f historyRunnerFunc) RunLimited(_ context.Context, _ string, argv []string, _ int) ([]byte, error) {
	return f(argv)
}

// Wave1 review found that unioning IDs across roots hid a missing base copy
// when the same ID hydrated from a session. Each root owns its coverage.
func TestHistoryVerifiesEachRootAndNormalizesEvidence(t *testing.T) {
	metadata := `{"schema":"amq/thread-list/v1","generated_at":"first","base_root":"/base","threads":[{"thread_id":"work","message_ids":["ask"],"roots":[{"root":"/base","session":"","agents":["user"],"message_ids":["ask"]},{"root":"/base/session","session":"session","agents":["worker"],"message_ids":["ask"]}]}],"coverage":{"complete":true}}`
	body := `[{"id":"ask","thread":"work","from":"user","to":["worker"],"kind":"review_request","body":"Exact request","labels":["review"],"refs":["prior"],"reply_to":"user","reply_project":"peer","from_project":"origin","context":{"path":"file.go"}}]`
	runner := captureRunner{"amq thread list --all-sessions --json": []byte(metadata), "amq thread --id work --agents user --message-ids ask --include-body --json --root /base": []byte(`[]`), "amq thread --id work --agents worker --message-ids ask --include-body --json --root /base/session": []byte(body)}
	env := board.Env{Dir: "/project", Now: time.Now, Run: runner}
	result, messages, evidence, _ := ReadHistory(context.Background(), env, "/base", nil, nil)
	if !result.Coverage.Partial() || result.Coverage.Detail != "enumerated message body missing in base session: ask" || strings.Contains(result.Coverage.Detail, "/base") || len(messages) != 1 {
		t.Fatalf("missing root copy hidden or root path exposed: %+v", result.Coverage)
	}
	message := messages[0]
	if message.Body != "Exact request" || len(message.Labels) != 1 || len(message.Refs) != 1 || message.ReplyTo != "user" || message.ReplyProject != "peer" || message.FromProject != "origin" || message.Context["path"] != "file.go" {
		t.Fatal("source metadata lost")
	}
	if len(evidence) != 1 || !json.Valid(evidence[0]) {
		t.Fatal("expected one immutable message evidence unit")
	}
	runner["amq thread list --all-sessions --json"] = []byte(strings.Replace(metadata, "first", "second", 1))
	_, again, nextEvidence, _ := ReadHistory(context.Background(), env, "/base", nil, nil)
	if len(again) != 1 || again[0].EvidenceHash != message.EvidenceHash || len(nextEvidence) != 1 || string(nextEvidence[0]) != string(evidence[0]) {
		t.Fatal("acquisition timestamp changed evidence identity")
	}
}

func TestHistoryCoverageErrorsHideRoots(t *testing.T) {
	metadata := `{"schema":"amq/thread-list/v1","base_root":"/base","threads":[{"thread_id":"work","message_ids":["ask"],"roots":[{"root":"/base","session":"","agents":["user"],"message_ids":["ask"]}]}],"coverage":{"complete":true}}`
	for _, tc := range []struct {
		name, want string
		run        historyRunnerFunc
	}{
		{name: "enumeration", want: "history enumeration failed (exit 3)", run: func([]string) ([]byte, error) {
			return nil, exitcode.WithExitCode(exitcode.ExitNotFound, errors.New("root not found at /base"))
		}},
		{name: "export", want: "history export failed (exit 1)", run: func(argv []string) ([]byte, error) {
			if len(argv) > 2 && argv[1] == "thread" && argv[2] == "list" {
				return []byte(metadata), nil
			}
			return nil, errors.New("read /base: export failed")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := board.Env{Dir: "/project", Now: time.Now, Run: tc.run}
			result, _, _, _ := ReadHistory(context.Background(), env, "/base", nil, nil)
			if !strings.Contains(result.Coverage.Detail, tc.want) || strings.Contains(result.Coverage.Detail, "/base") {
				t.Fatalf("coverage = %q, want %q without a root", result.Coverage.Detail, tc.want)
			}
		})
	}
}

// Wave1 review found that cwd/.beads split one backend into multiple task
// namespaces. The namespace belongs to bd's actual reported database.
func TestBeadsBindsReportedDatabaseAcrossWorktrees(t *testing.T) {
	backend, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	info, _ := json.Marshal(map[string]string{"database_path": backend})
	runner := captureRunner{"bd --readonly --sandbox info --json": info, "bd --readonly --sandbox list --json --all --limit 0": []byte(`[{"id":"demo-a1b","title":"Deliver outcome","status":"open"}]`)}
	source := Beads{}
	for _, dir := range []string{"/main", "/worktree"} {
		result := source.Read(context.Background(), board.Env{Dir: dir, Now: time.Now, Run: runner})
		if result.Status != board.StatusOK || result.Namespace != backend || len(result.Items) != 1 {
			t.Fatalf("backend binding failed in %s: %+v", dir, result)
		}
	}
}

// Pruned history is not exported again, so pruned evidence stays gone (board ingestion stopping at its cap, bead
// agent-message-queue-9df).
func TestHistorySkipsPrunedMessages(t *testing.T) {
	old, recent := "2026-01-01T00-00-00.000Z_pid1_a", "2026-02-01T00-00-00.000Z_pid1_b"
	metadata := `{"schema":"amq/thread-list/v1","base_root":"/base","threads":[{"thread_id":"work","message_ids":["` + old + `","` + recent + `"],"roots":[{"root":"/base","session":"","agents":["user"],"message_ids":["` + old + `","` + recent + `"]}]}],"coverage":{"complete":true}}`
	body := `[{"id":"` + recent + `","thread":"work","from":"user","to":["worker"],"kind":"todo","created":"2026-02-01T00:00:00Z"}]`
	runner := captureRunner{"amq thread list --all-sessions --json": []byte(metadata), "amq thread --id work --agents user --message-ids " + recent + " --include-body --json --root /base": []byte(body)}
	env := board.Env{Dir: "/project", Now: time.Now, Run: runner}
	result, messages, evidence, _ := ReadHistory(context.Background(), env, "/base", func(id string) bool { return id == old }, nil)
	if result.Coverage.Partial() || len(messages) != 1 || messages[0].ID != recent || len(evidence) != 1 {
		t.Fatalf("coverage %+v, messages %+v", result.Coverage, messages)
	}
}

// A message the snapshot already holds is carried without a new export, so a
// pass spends its bounds on messages the snapshot lacks (audit 2026-11-10).
func TestHistoryDoesNotReexportHeldMessages(t *testing.T) {
	metadata := `{"schema":"amq/thread-list/v1","base_root":"/base","threads":[{"thread_id":"a","message_ids":["held"],"roots":[{"root":"/base","session":"","agents":["user"],"message_ids":["held"]}]},{"thread_id":"b","message_ids":["fresh"],"roots":[{"root":"/base","session":"","agents":["user"],"message_ids":["fresh"]}]}],"coverage":{"complete":true}}`
	body := `[{"id":"fresh","thread":"b","from":"user","to":["worker"],"kind":"todo"}]`
	runner := captureRunner{"amq thread list --all-sessions --json": []byte(metadata), "amq thread --id b --agents user --message-ids fresh --include-body --json --root /base": []byte(body)}
	env := board.Env{Dir: "/project", Now: time.Now, Run: runner}
	held := map[string]board.Message{"/base#held": {Key: "/base#held", ID: "held", Thread: "a", Root: "/base", EvidenceHash: "h"}}
	result, messages, evidence, _ := ReadHistory(context.Background(), env, "/base", nil, held)
	if result.Coverage.Partial() || len(messages) != 2 || len(evidence) != 1 {
		t.Fatalf("coverage %+v, messages %d, evidence %d", result.Coverage, len(messages), len(evidence))
	}
}

type knownCaptureRunner struct {
	listOut   []byte
	exportOut []byte
	stdin     io.Reader
	onStdin   func(io.Reader) error
}

func (r *knownCaptureRunner) WithInput(in io.Reader) board.Runner {
	cp := *r
	cp.stdin = in
	return &cp
}

func (r *knownCaptureRunner) Run(ctx context.Context, dir string, argv []string) ([]byte, error) {
	return r.RunLimited(ctx, dir, argv, 0)
}

func (r *knownCaptureRunner) RunLimited(_ context.Context, _ string, argv []string, _ int) ([]byte, error) {
	if len(argv) >= 3 && argv[1] == "thread" && argv[2] == "list" {
		if r.stdin != nil && r.onStdin != nil {
			if err := r.onStdin(r.stdin); err != nil {
				return nil, err
			}
		}
		return r.listOut, nil
	}
	return r.exportOut, nil
}

// Bead agent-message-queue-83n7: ReadHistory buffered and reflected all held
// entries into a multi-MB JSONL buffer, cloned root.Agents per message, and
// rebuilt whole-corpus maps in ReadHistory and readAnswerReceipts on every pass.
func TestReadHistoryHeldPassBoundsAllocations(t *testing.T) {
	const total = 2000
	held := make(map[string]board.Message, total)
	ids := make([]string, 0, total+1)
	for i := range total {
		id := fmt.Sprintf("2026-12-11T00-00-%02d.%03dZ_pid1_%04x", i/1000, i%1000, i)
		ids = append(ids, id)
		key := "/base#" + id
		held[key] = board.Message{
			Key: key, ID: id, Thread: "work/fleet", Root: "/base/s1", Session: "s1",
			Created: "2026-12-11T00:00:00Z", EvidenceHash: fmt.Sprintf("%064x", i),
			From: "coder", To: []string{"lead"}, Kind: "status",
		}
	}
	freshID := "2026-12-11T12-00-00.000Z_pid1_new1"
	ids = append(ids, freshID)
	metaJSON, err := json.Marshal(map[string]any{
		"schema":    "amq/thread-list/v1",
		"base_root": "/base",
		"threads": []map[string]any{{
			"thread_id":   "work/fleet",
			"message_ids": ids,
			"roots": []map[string]any{{
				"root":        "/base/s1",
				"session":     "s1",
				"agents":      []string{"coder", "lead", "agy"},
				"message_ids": ids,
			}},
		}},
		"coverage": map[string]any{"complete": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	bodyJSON := []byte(`[{"id":"` + freshID + `","thread":"work/fleet","from":"coder","to":["lead"],"kind":"status","created":"2026-12-11T12:00:00Z","body":"done"}]`)

	// First verify full correctness including valid JSONL streamed to --known-entries -.
	var seenKnown int
	verifyRunner := &knownCaptureRunner{
		listOut:   metaJSON,
		exportOut: bodyJSON,
		onStdin: func(in io.Reader) error {
			dec := json.NewDecoder(in)
			for {
				var row struct {
					ID      string  `json:"id"`
					Thread  string  `json:"thread"`
					Created *string `json:"created"`
				}
				if err := dec.Decode(&row); err == io.EOF {
					return nil
				} else if err != nil {
					return err
				}
				if row.ID == "" || row.Thread == "" || row.Created == nil {
					return fmt.Errorf("invalid known entry: %+v", row)
				}
				seenKnown++
			}
		},
	}
	env := board.Env{Dir: "/project", Now: time.Now, Run: verifyRunner}
	res, msgs, blobs, receipts := ReadHistory(context.Background(), env, "/base", nil, held)
	if res.Coverage.Partial() || len(msgs) != total+1 || len(blobs) != 1 || len(receipts) != 0 || seenKnown != total {
		t.Fatalf("unexpected ReadHistory result: coverage=%+v msgs=%d blobs=%d receipts=%d seenKnown=%d", res.Coverage, len(msgs), len(blobs), len(receipts), seenKnown)
	}

	// Now measure ReadHistory allocation budget with a discarding stdin reader
	// (simulating the subprocess pipe reading stdin without test decoder allocs).
	benchRunner := &knownCaptureRunner{
		listOut:   metaJSON,
		exportOut: bodyJSON,
		onStdin: func(in io.Reader) error {
			var scratch [4096]byte
			for {
				_, err := in.Read(scratch[:])
				if err == io.EOF {
					return nil
				}
				if err != nil {
					return err
				}
			}
		},
	}
	benchEnv := board.Env{Dir: "/project", Now: time.Now, Run: benchRunner}
	_, _, _, _ = ReadHistory(context.Background(), benchEnv, "/base", nil, held)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	const runs = 3
	for range runs {
		_, _, _, _ = ReadHistory(context.Background(), benchEnv, "/base", nil, held)
	}
	runtime.ReadMemStats(&after)
	gotBytes := (after.TotalAlloc - before.TotalAlloc) / runs
	const maxBytes = 2_400_000
	if gotBytes > maxBytes {
		t.Fatalf("ReadHistory allocated %d bytes for %d held + 1 new messages, want <= %d", gotBytes, total, maxBytes)
	}
}
