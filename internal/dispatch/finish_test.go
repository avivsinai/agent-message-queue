package dispatch

import (
	"errors"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestFinishBindsMergeToCurrentAssignment(t *testing.T) {
	opener := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	commit := "74879ca125076cbda8a654f340f263fe4c8649b9"
	for _, test := range []struct {
		name     string
		mergedAt time.Time
		wantErr  bool
	}{
		{name: "previous assignment merge refused", mergedAt: opener.Add(-time.Minute), wantErr: true},
		{name: "current assignment merge finishes", mergedAt: opener.Add(time.Minute)},
	} {
		t.Run(test.name, func(t *testing.T) {
			sent := false
			o := operation{
				Request: Request{Item: "agent-message-queue-6pot", Actor: "codex-lead"},
				Services: Services{
					PullRequest: func(string, string, int) (source.DispatchPR, error) {
						return source.DispatchPR{Number: 7, Linked: true, Repo: "owner/repo", State: "MERGED", Commit: commit, MergedAt: test.mergedAt}, nil
					},
					Send: func(string, Message) (string, error) {
						sent = true
						return "settled", nil
					},
				},
				Result: &Result{},
				h: history{requests: []*thread.Obligation{{
					Opener:    &thread.Entry{ID: "current-opener", RawTime: opener, Context: map[string]any{format.TaskRefKey: "agent-message-queue-6pot"}},
					Owner:     thread.Participant{Handle: "builder"},
					Requester: thread.Participant{Handle: "codex-lead"},
				}}},
			}
			err := o.finish(nil)
			if test.wantErr {
				if func() bool {
					var code *exitcode.ExitCodeError
					return !errors.As(err, &code) || code.Code != exitcode.ExitActionRequired
				}() {
					t.Fatalf("error = %v, want action required", err)
				}
				if sent {
					t.Fatal("stale merge settled the current assignment")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !sent || o.Result.Settlement != "settled" || !o.Result.BusClosed {
				t.Fatalf("result = %+v, sent = %v", o.Result, sent)
			}
		})
	}
}
