package source_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// PR #2934 review: one failed read, or one doctor reading that could not
// decide, cleared the first process_gone time. The next process_gone reading
// then dated after the activity that proved a hand restart, and the living
// seat showed Off. Only a good doctor reading clears the time.
func TestProcessGoneFirstSeenSurvivesAFailedRead(t *testing.T) {
	first := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	restartedAt := first.Add(50 * time.Second)
	for _, tc := range []struct {
		name    string
		fail    func(*source.AMQCapture)
		wantOff bool
	}{
		{name: "doctor read failed", fail: func(c *source.AMQCapture) {
			c.Doctor = map[string][]byte{}
			c.DoctorErr = map[string]error{"s1": errors.New("doctor timed out")}
		}},
		{name: "session read failed", fail: func(c *source.AMQCapture) {
			c.SessionErr = errors.New("session list timed out")
		}},
		// PR #2934 review: session list exits 0 and names a session directory
		// it cannot read under skipped; who and doctor leave the session out.
		{name: "session directory skipped", fail: func(c *source.AMQCapture) {
			c.SessionList = []byte(`{"sessions":[],"skipped":[{"name":"s1","path":"/q/s1","reason":"not_a_session"}]}`)
			c.Who = []byte(`[]`)
			c.Doctor = map[string][]byte{}
		}},
		// A session whose agents folder is unreadable is listed without agents,
		// and doctor reports an error for it: the read is not complete.
		{name: "session agents unreadable", fail: func(c *source.AMQCapture) {
			c.SessionList = []byte(`{"sessions":[{"name":"s1","path":"/q/s1","kind":"canonical","agents":[]}]}`)
			c.Who = []byte(`[]`)
			c.Doctor["s1"] = []byte(`{"error":"open /q/s1/agents: permission denied"}`)
		}},
		{name: "doctor doorbell unknown", fail: func(c *source.AMQCapture) {
			c.Doctor["s1"] = []byte(`{"ops":{"agents":[{"handle":"worker","unread_count":0,"dlq_count":0,"doorbell":{"state":"unknown","reason":"current coop-exec records are unreadable"}}]}}`)
		}},
		{name: "doctor doorbell absent", fail: func(c *source.AMQCapture) {
			c.Doctor["s1"] = []byte(`{"ops":{"agents":[{"handle":"worker","unread_count":0,"dlq_count":0}]}}`)
		}},
		// A good doctor reading ends the report even when another read of the
		// same pass fails. The seat that exits after it dates from the new
		// reading, so the older activity is no restart and the seat is Off.
		{name: "good doctor reading with thread open failed", fail: func(c *source.AMQCapture) {
			c.Doctor["s1"] = []byte(`{"ops":{"agents":[{"handle":"worker","unread_count":0,"dlq_count":0,"doorbell":{"state":"ok"}}]}}`)
			c.ThreadErr = errors.New("thread open timed out")
		}, wantOff: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			id, err := fsq.StableTreeIdentity(base)
			if err != nil {
				t.Fatal(err)
			}
			store, err := board.NewStore(base, id, "host-test")
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if err := store.Init(ctx); err != nil {
				t.Fatal(err)
			}
			state, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			commit := func(at time.Time, lastSent time.Time, fail func(*source.AMQCapture)) {
				t.Helper()
				agent := `{"handle":"worker","unread_count":0,"dlq_count":0,"doorbell":{"state":"not_running","reason":"holder pid is not running","process_gone":true}`
				if !lastSent.IsZero() {
					agent += fmt.Sprintf(`,"last_sent_at":%q`, lastSent.Format(time.RFC3339Nano))
				}
				capture := source.AMQCapture{
					Env:         []byte(`{"base_root":"/q","project":"p","peers":{}}`),
					SessionList: []byte(`{"sessions":[{"name":"s1","path":"/q/s1","kind":"canonical","agents":["worker"]}]}`),
					Who:         []byte(`[{"name":"s1","agents":[{"handle":"worker"}]}]`),
					Doctor:      map[string][]byte{"s1": []byte(`{"ops":{"agents":[` + agent + `}]}}`)},
					DoctorErr:   map[string]error{},
					ThreadOpen:  []byte(`{"schema":"amq/thread-open/v1","items":[]}`),
					ObservedAt:  at,
				}
				if fail != nil {
					fail(&capture)
				}
				state, err = store.CommitState(ctx, board.Acquisition{ProjectID: state.ProjectID, Input: board.Input{Now: at, Results: []board.NamedResult{{Name: "amq", Result: source.BuildAMQ(capture)}}}})
				if err != nil {
					t.Fatal(err)
				}
			}
			commit(first, time.Time{}, nil)
			commit(first.Add(time.Minute), restartedAt, nil)
			commit(first.Add(2*time.Minute), time.Time{}, tc.fail)
			last := first.Add(3 * time.Minute)
			commit(last, restartedAt, nil)
			model := state.Project(board.DefaultConfig(), last, "test")
			if len(model.Stations) != 1 || (model.Stations[0].State == board.StationOff) != tc.wantOff {
				var states []board.StationState
				for _, station := range model.Stations {
					states = append(states, station.State)
				}
				t.Fatalf("station states = %v, want one station, Off = %v", states, tc.wantOff)
			}
		})
	}
}
