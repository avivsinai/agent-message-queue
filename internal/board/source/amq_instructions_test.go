package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

func TestAMQReadListsPromotedOwnerInstructions(t *testing.T) {
	now := time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC)
	runner := captureRunner{
		"amq env --json":                        []byte(`{}`),
		"amq session list --json":               []byte(`{"sessions":[]}`),
		"amq who --json":                        []byte(`[]`),
		"amq thread open --all-sessions --json": []byte(`{"schema":"amq/thread-open/v1"}`),
		"amq instruction list --me user --state open --include-deviations --json": []byte(`[
			{"record":{"message_id":"open-1","type":"instruction","words":"Review the release evidence.","created":"2026-01-02T11:00:00Z"},"lifecycle":{"type":"instruction","state":"open","current_id":"promote-1","promotion_id":"promote-1","promoted_at":"2026-01-02T12:00:00Z","assignee":"worker-a"}},
			{"record":{"message_id":"done-1","type":"decision","words":"Use the safe option.","created":"2026-01-01T11:00:00Z"},"lifecycle":{"type":"decision","state":"done","current_id":"resolve-1","assignee":"worker-b"}},
			{"record":{"message_id":"deviated-1","type":"instruction","words":"Use the verified subset.","created":"2026-01-01T11:00:00Z"},"lifecycle":{"type":"instruction","state":"deviated","current_id":"accept-1","resolution_id":"resolve-deviation-1","accepted_id":"accept-1","promotion_id":"promote-deviation-1","reason":"Verified subset"}},
			{"record":{"message_id":"capture-1","type":"terminal_capture","words":"Unclassified words","created":"2026-01-03T11:00:00Z"},"lifecycle":{"type":"terminal_capture","state":"unpromoted"}},
			{"record":{"message_id":"conflict-1","type":"instruction","words":"Conflicted words","created":"2026-01-01T11:00:00Z"},"lifecycle":{"type":"instruction","promotion_id":"promote-conflict","promoted_at":"2026-01-01T11:00:00Z","assignee":"worker-a"},"error_code":"conflict"}
		]`),
	}
	result := (AMQ{}).Read(context.Background(), board.Env{Now: func() time.Time { return now }, Run: runner, HasInstructionLifecycle: true})
	if result.Status != board.StatusOK || result.ReadFailed {
		t.Fatalf("result = %#v", result)
	}
	if !result.InstructionsRead || len(result.Instructions) != 3 {
		t.Fatalf("instructions = %#v, read = %v", result.Instructions, result.InstructionsRead)
	}
	open, deviated, conflict := result.Instructions[0], result.Instructions[1], result.Instructions[2]
	if open.ID != "open-1" || open.State != "open" || open.Assignee != "worker-a" || open.Words != "Review the release evidence." ||
		open.PromotionID != "promote-1" || open.PromotedAt != "2026-01-02T12:00:00Z" {
		t.Fatalf("open = %#v", open)
	}
	if conflict.ID != "conflict-1" || conflict.State != "error" || conflict.ErrorCode != "conflict" {
		t.Fatalf("conflict = %#v", conflict)
	}
	if deviated.ID != "deviated-1" || deviated.State != "deviated" || deviated.AcceptedID != "accept-1" || deviated.Reason != "Verified subset" {
		t.Fatalf("deviated = %#v", deviated)
	}
}

// An old CLI without --include-deviations gets exactly one open-only retry.
func TestAMQInstructionListFallsBackForOldCLI(t *testing.T) {
	calls := 0
	runner := historyRunnerFunc(func(argv []string) ([]byte, error) {
		switch strings.Join(argv, " ") {
		case "amq env --json":
			return []byte(`{}`), nil
		case "amq session list --json":
			return []byte(`{"sessions":[]}`), nil
		case "amq who --json":
			return []byte(`[]`), nil
		case "amq thread open --all-sessions --json":
			return []byte(`{"schema":"amq/thread-open/v1"}`), nil
		case "amq instruction list --me user --state open --include-deviations --json":
			calls++
			return nil, exitcode.WithExitCode(exitcode.ExitUsage, errors.New("flag provided but not defined: -include-deviations"))
		case "amq instruction list --me user --state open --json":
			calls++
			return []byte(`[{"record":{"message_id":"open-1","type":"instruction","words":"Open","created":"2026-01-02T11:00:00Z"},"lifecycle":{"type":"instruction","state":"open","promotion_id":"promote-1","promoted_at":"2026-01-02T12:00:00Z","assignee":"coder"}}]`), nil
		default:
			return nil, errors.New("unexpected command")
		}
	})
	result := (AMQ{}).Read(context.Background(), board.Env{Now: time.Now, Run: runner, HasInstructionLifecycle: true})
	if calls != 2 || !result.InstructionsRead || len(result.Instructions) != 1 || result.Instructions[0].ID != "open-1" {
		t.Fatalf("old CLI fallback calls=%d result=%#v", calls, result)
	}
}

func TestRefreshOwnerInstructionsFallsBackForOldCLI(t *testing.T) {
	results := []board.NamedResult{{Name: "amq", Result: board.Result{Status: board.StatusOK}}}
	calls := 0
	runner := historyRunnerFunc(func(argv []string) ([]byte, error) {
		calls++
		switch strings.Join(argv, " ") {
		case "amq instruction list --root /base --ignore-session-pin --me user --state open --include-deviations --json":
			return nil, exitcode.WithExitCode(exitcode.ExitUsage, errors.New("flag provided but not defined: -include-deviations"))
		case "amq instruction list --root /base --ignore-session-pin --me user --state open --json":
			return []byte(`[{"record":{"message_id":"open-1","type":"instruction","words":"Open","created":"2026-01-02T11:00:00Z"},"lifecycle":{"type":"instruction","state":"open","promotion_id":"promote-1","promoted_at":"2026-01-02T12:00:00Z","assignee":"coder"}}]`), nil
		default:
			return nil, errors.New("unexpected command")
		}
	})
	RefreshOwnerInstructions(context.Background(), board.Env{Run: runner}, "/base", results)
	if calls != 2 || !results[0].Result.InstructionsRead || len(results[0].Result.Instructions) != 1 {
		t.Fatalf("refresh old CLI fallback calls=%d results=%#v", calls, results)
	}
}

func TestAMQInstructionListDoesNotFallbackForUnrelatedErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "different usage error", err: exitcode.WithExitCode(exitcode.ExitUsage, errors.New("instruction read denied"))},
		{name: "same text different status", err: exitcode.WithExitCode(exitcode.ExitError, errors.New("flag provided but not defined: -include-deviations"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := BuildAMQ(AMQCapture{Env: []byte(`{}`), SessionList: []byte(`{"sessions":[]}`), Who: []byte(`[]`),
				ThreadOpen: []byte(`{"schema":"amq/thread-open/v1"}`), InstructionErr: tc.err})
			if result.InstructionsRead {
				t.Fatalf("unrelated error used fallback: %#v", result)
			}
			results := []board.NamedResult{{Name: "amq", Result: board.Result{Status: board.StatusOK}}}
			calls := 0
			runner := historyRunnerFunc(func(argv []string) ([]byte, error) {
				calls++
				return nil, tc.err
			})
			RefreshOwnerInstructions(context.Background(), board.Env{Run: runner}, "/base", results)
			if calls != 1 || results[0].Result.InstructionsRead {
				t.Fatalf("unrelated refresh error used fallback: calls=%d results=%#v", calls, results)
			}
		})
	}
}

// Historical deviations are capped independently of the current open row.
func TestAMQInstructionListCapsHistoryAndKeepsOpen(t *testing.T) {
	projections := make([]instruction.Projection, 0, 301)
	projections = append(projections, instruction.Projection{Record: instruction.Record{MessageID: "open-1", Type: "instruction", Words: "Current open work", Created: "2026-01-02T11:00:00Z"},
		Lifecycle: instruction.Lifecycle{Type: "instruction", State: "open", PromotionID: "promote-open", PromotedAt: "2026-01-02T12:00:00Z", Assignee: "coder"}})
	for i := 0; i < 300; i++ {
		id := fmt.Sprintf("deviated-%03d", i)
		projections = append(projections, instruction.Projection{Record: instruction.Record{MessageID: id, Type: "instruction", Words: "Historical words", Created: "2026-01-01T11:00:00Z"},
			Lifecycle: instruction.Lifecycle{Type: "instruction", State: "deviated", PromotionID: "promote-" + id, Reason: strings.Repeat("x", 64<<10)}})
	}
	data, err := json.Marshal(projections)
	if err != nil {
		t.Fatal(err)
	}
	result := BuildAMQ(AMQCapture{Env: []byte(`{}`), SessionList: []byte(`{"sessions":[]}`), Who: []byte(`[]`),
		ThreadOpen: []byte(`{"schema":"amq/thread-open/v1"}`), InstructionList: data})
	if !result.InstructionsRead || len(result.Instructions) != 129 || result.InstructionsTruncated != 172 || result.Instructions[0].ID != "open-1" {
		t.Fatalf("large history read = rows %d truncated %d read %v", len(result.Instructions), result.InstructionsTruncated, result.InstructionsRead)
	}
}

func TestReadInstructionListProjectsSourceSeatAndPromoter(t *testing.T) {
	rows, _, err := readInstructionList([]byte(`[
		{"record":{"message_id":"open-1","type":"instruction","words":"Review","created":"2026-01-02T11:00:00Z","capture":{"source":{"seat":"lead"}}},"lifecycle":{"type":"instruction","state":"open","current_id":"promote-1","promotion_id":"promote-1","promoted_at":"2026-01-02T12:00:00Z","promoted_by":"user","assignee":"worker-a"}},
		{"record":{"message_id":"legacy-1","type":"instruction","words":"Legacy","created":"2026-01-02T11:00:00Z"},"lifecycle":{"type":"instruction","state":"open","current_id":"promote-2","promotion_id":"promote-2","promoted_at":"2026-01-02T12:00:00Z","promoted_by":"user","assignee":"worker-b"}}
	]`))
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows=%#v err=%v", rows, err)
	}
	for i, want := range []string{"lead", ""} {
		data, err := json.Marshal(rows[i])
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		seat, present := got["source_seat"]
		if want == "" && present || want != "" && (!present || seat != want) || got["promoted_by"] != "user" {
			t.Fatalf("projected source seat/promoter = %#v, want source seat %q", got, want)
		}
		if _, present := got["author"]; present {
			t.Fatalf("source seat was mislabeled as author: %#v", got)
		}
	}
}

func TestAMQInstructionListSkippedWithoutLifecycleEvidence(t *testing.T) {
	runner := historyRunnerFunc(func(argv []string) ([]byte, error) {
		switch strings.Join(argv, " ") {
		case "amq env --json":
			return []byte(`{}`), nil
		case "amq session list --json":
			return []byte(`{"sessions":[]}`), nil
		case "amq who --json":
			return []byte(`[]`), nil
		case "amq thread open --all-sessions --json":
			return []byte(`{"schema":"amq/thread-open/v1"}`), nil
		default:
			t.Fatalf("unexpected command without lifecycle evidence: %v", argv)
			return nil, errors.New("unexpected command")
		}
	})
	result := (AMQ{}).Read(context.Background(), board.Env{Now: time.Now, Run: runner})
	if result.Status != board.StatusOK || result.ReadFailed || !result.InstructionsRead || len(result.Instructions) != 0 {
		t.Fatalf("result = %#v", result)
	}
}

func TestRefreshOwnerInstructions(t *testing.T) {
	results := []board.NamedResult{{Name: "amq", Result: board.Result{Status: board.StatusOK, InstructionsRead: true}}}
	runner := historyRunnerFunc(func(argv []string) ([]byte, error) {
		want := "amq instruction list --root /base --ignore-session-pin --me user --state open --include-deviations --json"
		if strings.Join(argv, " ") != want {
			t.Fatalf("argv = %v", argv)
		}
		return []byte(`[{"record":{"message_id":"open-1","type":"instruction","words":"first pass","created":"2026-01-02T11:00:00Z"},"lifecycle":{"type":"instruction","state":"open","promotion_id":"promote-1","promoted_at":"2026-01-02T12:00:00Z","assignee":"coder"}}]`), nil
	})
	RefreshOwnerInstructions(context.Background(), board.Env{Run: runner}, "/base", results)
	if !results[0].Result.InstructionsRead || len(results[0].Result.Instructions) != 1 || results[0].Result.Instructions[0].ID != "open-1" {
		t.Fatalf("results = %#v", results)
	}
}

func TestAMQInstructionListFailureIsOptional(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "malformed owner message", err: errors.New("read owner instruction history broken.md")},
		{name: "older amq", err: errors.New("unknown instruction subcommand: list")},
		{name: "seat identity", err: errors.New("reserved owner mailbox mismatch")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := BuildAMQ(AMQCapture{
				Env: []byte(`{}`), SessionList: []byte(`{"sessions":[]}`), Who: []byte(`[]`),
				ThreadOpen: []byte(`{"schema":"amq/thread-open/v1"}`), InstructionErr: tc.err,
			})
			if result.Status != board.StatusOK || result.ReadFailed {
				t.Fatalf("optional instruction read degraded AMQ: %#v", result)
			}
			if result.InstructionsRead || result.Coverage.Partial() || result.Coverage.Detail != "" {
				t.Fatalf("optional read changed AMQ coverage: %#v, read = %v", result.Coverage, result.InstructionsRead)
			}
		})
	}
}

func TestAMQInstructionListUsesBaseRootForPinnedSession(t *testing.T) {
	t.Setenv("AM_ME", "lead")
	t.Setenv("AM_SESSION", "child")
	called := false
	runner := historyRunnerFunc(func(argv []string) ([]byte, error) {
		switch strings.Join(argv, " ") {
		case "amq env --json":
			return []byte(`{"base_root":"/base"}`), nil
		case "amq session list --json":
			return []byte(`{"sessions":[]}`), nil
		case "amq who --json":
			return []byte(`[]`), nil
		case "amq thread open --all-sessions --json":
			return []byte(`{"schema":"amq/thread-open/v1"}`), nil
		case "amq instruction list --root /base --ignore-session-pin --me user --state open --include-deviations --json":
			called = true
			return []byte(`[]`), nil
		default:
			return nil, errors.New("unexpected command")
		}
	})
	result := (AMQ{}).Read(context.Background(), board.Env{Now: time.Now, Run: runner, HasInstructionLifecycle: true})
	if !called || result.Status != board.StatusOK || result.ReadFailed || !result.InstructionsRead {
		t.Fatalf("called = %v, result = %#v", called, result)
	}
}
