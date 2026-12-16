package source

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

func TestAMQReadListsPromotedOwnerInstructions(t *testing.T) {
	now := time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC)
	runner := captureRunner{
		"amq env --json":                        []byte(`{}`),
		"amq session list --json":               []byte(`{"sessions":[]}`),
		"amq who --json":                        []byte(`[]`),
		"amq thread open --all-sessions --json": []byte(`{"schema":"amq/thread-open/v1"}`),
		"amq instruction list --me user --state open --json": []byte(`[
			{"record":{"message_id":"open-1","type":"instruction","words":"Review the release evidence.","created":"2026-01-02T11:00:00Z"},"lifecycle":{"type":"instruction","state":"open","current_id":"promote-1","promotion_id":"promote-1","promoted_at":"2026-01-02T12:00:00Z","assignee":"worker-a"}},
			{"record":{"message_id":"done-1","type":"decision","words":"Use the safe option.","created":"2026-01-01T11:00:00Z"},"lifecycle":{"type":"decision","state":"done","current_id":"resolve-1","assignee":"worker-b"}},
			{"record":{"message_id":"capture-1","type":"terminal_capture","words":"Unclassified words","created":"2026-01-03T11:00:00Z"},"lifecycle":{"type":"terminal_capture","state":"unpromoted"}},
			{"record":{"message_id":"conflict-1","type":"instruction","words":"Conflicted words","created":"2026-01-01T11:00:00Z"},"lifecycle":{"type":"instruction","promotion_id":"promote-conflict","promoted_at":"2026-01-01T11:00:00Z","assignee":"worker-a"},"error_code":"conflict"}
		]`),
	}
	result := (AMQ{}).Read(context.Background(), board.Env{Now: func() time.Time { return now }, Run: runner, HasInstructionLifecycle: true})
	if result.Status != board.StatusOK || result.ReadFailed {
		t.Fatalf("result = %#v", result)
	}
	if !result.InstructionsRead || !result.UnrecordedRead || len(result.Instructions) != 2 || len(result.Unrecorded) != 0 {
		t.Fatalf("instructions = %#v, read = %v", result.Instructions, result.InstructionsRead)
	}
	open, conflict := result.Instructions[0], result.Instructions[1]
	if open.ID != "open-1" || open.State != "open" || open.Assignee != "worker-a" || open.Words != "Review the release evidence." ||
		open.PromotionID != "promote-1" || open.PromotedAt != "2026-01-02T12:00:00Z" {
		t.Fatalf("open = %#v", open)
	}
	if conflict.ID != "conflict-1" || conflict.State != "error" || conflict.ErrorCode != "conflict" {
		t.Fatalf("conflict = %#v", conflict)
	}
}

func verifiedCaptureProjection(id, created, words string) instruction.Projection {
	return instruction.Projection{Record: instruction.Record{MessageID: id, Created: created, Words: words,
		Capture: &instruction.Capture{Schema: instruction.CaptureSchema, Type: "terminal_prompt", CapturedAt: created,
			BodySHA256: instruction.Digest(words), Source: instruction.Source{Channel: instruction.ChannelTerminal, Harness: "claude",
				NativeSession: "native", Seat: "lead", TargetID: "target", Instance: "instance", EventID: id, Method: "UserPromptSubmit"}}},
		Lifecycle: instruction.Lifecycle{State: instruction.StateUnpromoted}}
}

func TestUnrecordedInstructionTimesRequireVerifiedCaptures(t *testing.T) {
	now := time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC)
	created := now.Add(-16 * time.Minute).UTC().Format(time.RFC3339Nano)
	valid := verifiedCaptureProjection("capture-old", created, "old words")
	invalid := verifiedCaptureProjection("capture-bad", created, "changed words")
	invalid.Record.Capture.BodySHA256 = strings.Repeat("0", 64)
	recent := verifiedCaptureProjection("capture-new", now.Add(-14*time.Minute).UTC().Format(time.RFC3339Nano), "new words")
	promoted := verifiedCaptureProjection("capture-promoted", created, "promoted words")
	promoted.Lifecycle.State, promoted.Lifecycle.PromotionID = instruction.StateOpen, "promote-1"
	resolved := verifiedCaptureProjection("capture-resolved", created, "resolved words")
	resolved.Lifecycle.State = instruction.StateDone
	conflict := verifiedCaptureProjection("capture-conflict", created, "conflicted words")
	conflict.ErrorCode = "conflict"
	data, err := json.Marshal([]instruction.Projection{valid, invalid, recent, promoted, resolved, conflict})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := readUnrecordedInstructionTimes(data, now)
	if err != nil || len(rows) != 2 || rows[0].Created != created || rows[1].Created != recent.Record.Created {
		t.Fatalf("unrecorded times = %#v, %v", rows, err)
	}
}

func TestUnrecordedInstructionTimesRefuseUnreadableRecord(t *testing.T) {
	if _, err := readUnrecordedInstructionTimes([]byte(`[{"error_code":"lookup_failed"}]`), time.Now()); err == nil {
		t.Fatal("an unreadable record was dropped while the read stayed successful")
	}
}

func TestAMQReadsUnrecordedTimesSeparately(t *testing.T) {
	now := time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC)
	created := now.Add(-16 * time.Minute).UTC().Format(time.RFC3339Nano)
	data, err := json.Marshal([]instruction.Projection{verifiedCaptureProjection("capture-old", created, "old words")})
	if err != nil {
		t.Fatal(err)
	}
	runner := captureRunner{
		"amq env --json": []byte(`{}`), "amq session list --json": []byte(`{"sessions":[]}`), "amq who --json": []byte(`[]`),
		"amq thread open --all-sessions --json":              []byte(`{"schema":"amq/thread-open/v1"}`),
		"amq instruction list --me user --state open --json": []byte(`[]`),
		"amq instruction list --me user --json":              data,
	}
	result := (AMQ{}).Read(context.Background(), board.Env{Now: func() time.Time { return now }, Run: runner, HasInstructionLifecycle: true, HasUnrecordedCapture: true})
	if !result.InstructionsRead || !result.UnrecordedRead || len(result.Instructions) != 0 || len(result.Unrecorded) != 1 || result.Unrecorded[0].Created != created {
		t.Fatalf("separate owner reads = %#v", result)
	}
}

func TestReadInstructionListProjectsSourceSeatAndPromoter(t *testing.T) {
	rows, err := readInstructionList([]byte(`[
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
		want := "amq instruction list --root /base --ignore-session-pin --me user --state open --json"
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

func TestAMQUnrecordedReadFailureIsExplicit(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		err  error
	}{
		{name: "command failed", err: errors.New("malformed owner message")},
		{name: "invalid JSON", data: []byte(`{`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := BuildAMQ(AMQCapture{
				Env: []byte(`{}`), SessionList: []byte(`{"sessions":[]}`), Who: []byte(`[]`),
				ThreadOpen: []byte(`{"schema":"amq/thread-open/v1"}`), InstructionList: []byte(`[]`),
				UnrecordedList: tc.data, UnrecordedErr: tc.err,
			})
			if result.Status != board.StatusOK || result.ReadFailed || !result.InstructionsRead {
				t.Fatalf("optional unrecorded read degraded AMQ: %#v", result)
			}
			if result.UnrecordedRead || len(result.Unrecorded) != 0 || result.Coverage.Partial() || result.Coverage.Detail != "" {
				t.Fatalf("failed unrecorded read looks complete: %#v", result)
			}
		})
	}
}

func TestRefreshUnrecordedOwnerMessagesReadState(t *testing.T) {
	for _, tc := range []struct {
		name   string
		data   []byte
		err    error
		read   bool
		status board.SourceStatus
	}{
		{name: "read", data: []byte(`[]`), read: true},
		{name: "command failed", err: errors.New("read failed")},
		{name: "invalid JSON", data: []byte(`{`)},
		{name: "degraded source", data: []byte(`[]`), status: board.StatusDegraded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := tc.status
			if status == "" {
				status = board.StatusOK
			}
			results := []board.NamedResult{{Name: "amq", Result: board.Result{Status: status, UnrecordedRead: true}}}
			called := false
			runner := historyRunnerFunc(func(argv []string) ([]byte, error) {
				called = true
				want := "amq instruction list --root /base --ignore-session-pin --me user --json"
				if strings.Join(argv, " ") != want {
					t.Fatalf("argv = %v", argv)
				}
				return tc.data, tc.err
			})
			RefreshUnrecordedOwnerMessages(t.Context(), board.Env{Now: time.Now, Run: runner}, "/base", results)
			if results[0].Result.UnrecordedRead != tc.read || len(results[0].Result.Unrecorded) != 0 || called != (status == board.StatusOK) {
				t.Fatalf("result = %#v, called = %v", results[0].Result, called)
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
		case "amq instruction list --root /base --ignore-session-pin --me user --state open --json":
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
