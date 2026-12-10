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

// The merge clock has second precision; an AMQ opener can have nanoseconds.
func TestFinishMergeTimeBoundary(t *testing.T) {
	opener := time.Date(2026, 12, 10, 12, 0, 0, 850000000, time.UTC)
	commit := "1111111111111111111111111111111111111111"
	for _, test := range []struct {
		name     string
		opened   time.Time
		mergedAt time.Time
		wantErr  bool
		generic  bool
	}{
		{name: "same second accepted", opened: opener, mergedAt: opener.Truncate(time.Second)},
		{name: "previous second refused", opened: opener, mergedAt: opener.Add(-time.Second), wantErr: true},
		{name: "zero merge refused", opened: opener, wantErr: true, generic: true},
		{name: "zero opener refused", mergedAt: opener, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			sent := false
			o := operation{
				Request: Request{Item: "work-123", Actor: "lead"},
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
					Opener:    &thread.Entry{ID: "current-opener", RawTime: test.opened, Context: map[string]any{format.TaskRefKey: "work-123"}},
					Owner:     thread.Participant{Handle: "builder"},
					Requester: thread.Participant{Handle: "lead"},
				}}},
			}
			err := o.finish(nil)
			var code *exitcode.ExitCodeError
			if test.wantErr {
				if test.generic && err == nil {
					t.Fatal("zero merge time succeeded")
				}
				if !test.generic && (!errors.As(err, &code) || code.Code != exitcode.ExitActionRequired) {
					t.Fatalf("error = %v, want action required", err)
				}
				if sent {
					t.Fatal("invalid time evidence settled the assignment")
				}
				return
			}
			if err != nil || !sent || !o.Result.BusClosed {
				t.Fatalf("result = %+v, sent = %v, err = %v", o.Result, sent, err)
			}
		})
	}
}
