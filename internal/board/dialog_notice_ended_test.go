package board

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// A prompt's owner notice and its reminder leave the Inbox list and counts
// once the prompt is answered. The messages and the unread mail stay.
func TestAnsweredPromptNoticesLeaveTheInbox(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	opened := time.Date(2026, time.December, 11, 12, 0, 0, 0, time.UTC)
	var state Snapshot
	commit := func(at time.Time, dialog RosterDialog, active time.Time, entries ...thread.Entry) {
		t.Helper()
		acq := Acquisition{ProjectID: projectID, Input: Input{Now: at, Results: []NamedResult{
			{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: at,
				AMQ:    &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: store.BaseRoot}}, Gates: []Gate{{Session: "s1", OpenCount: 3}}},
				Roster: []RosterEntry{{Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastReadAt: active, Dialog: &dialog}}}},
			{Name: "amq-history", Result: Result{Status: StatusOK, ObservedAt: at}},
		}}}
		for _, entry := range entries {
			raw, err := json.Marshal(entry)
			if err != nil {
				t.Fatal(err)
			}
			acq.Messages = append(acq.Messages, MessageFromEntry(store.BaseRoot, store.BaseRoot, "s1", entry, evidenceDigest(raw)))
			acq.Evidence = append(acq.Evidence, raw)
		}
		var err error
		if state, err = store.CommitState(context.Background(), acq); err != nil {
			t.Fatal(err)
		}
	}
	wantListed := func(at time.Time, want int) {
		t.Helper()
		m := state.Project(DefaultConfig(), at, "test")
		var page strings.Builder
		if err := WriteHTML(&page, m, ""); err != nil {
			t.Fatal(err)
		}
		if len(m.Inbox.messages) != want || !strings.Contains(page.String(), fmt.Sprintf(">Messages %d</button>", want)) || len(m.Inbox.mailMore) != 0 {
			t.Fatalf("Inbox lists %d messages and %v more, want %d", len(m.Inbox.messages), m.Inbox.mailMore, want)
		}
		if len(state.Messages) != 3 || m.Inbox.Mail[0].Unread != 3 {
			t.Fatalf("history has %d messages and mail %d unread, want 3 and 3", len(state.Messages), m.Inbox.Mail[0].Unread)
		}
	}

	prompt := RosterDialog{State: "open", OpenedAt: opened.Format(time.RFC3339)}
	commit(opened, prompt, time.Time{})
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{reservedHuman}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: reservedHuman, ValidHandle: true})
	entries := []thread.Entry{{ID: "update", From: "lead", To: []string{reservedHuman}, Thread: "p2p/lead__user", Subject: "update", Kind: "status", Created: opened.Format(time.RFC3339)}}
	for i, at := range []time.Time{opened.Add(16 * time.Minute), opened.Add(77 * time.Minute)} {
		plan.Now, plan.Published = func() time.Time { return at }, &state
		if report := Notify(context.Background(), plan); report.Err != nil || report.NoticeErr != nil || len(runner.calls) != i+1 {
			t.Fatalf("notice %d: calls=%+v err=%v notice=%v", i, runner.calls, report.Err, report.NoticeErr)
		}
		call := runner.calls[i]
		entry := thread.Entry{ID: fmt.Sprint("notice-", i), From: "floor", To: []string{call.argv[5]}, Thread: "p2p/floor__user", Subject: "Floor: seat_waits_on_dialog", Kind: "status", Labels: []string{"floor"}, Body: call.body, Created: at.Format(time.RFC3339)}
		if err := json.Unmarshal([]byte(call.argv[slices.Index(call.argv, "--context")+1]), &entry.Context); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry)
	}
	commit(opened.Add(78*time.Minute), prompt, time.Time{}, entries...)
	wantListed(opened.Add(78*time.Minute), 3)

	// The marker is gone, but only later activity proves the answer.
	commit(opened.Add(79*time.Minute), RosterDialog{State: "none"}, time.Time{})
	wantListed(opened.Add(79*time.Minute), 3)
	answered := opened.Add(80 * time.Minute)
	commit(answered, RosterDialog{State: "none"}, answered)
	wantListed(answered, 1)
}

func TestPromptNoticeFollowsTheSeatsDialogState(t *testing.T) {
	opened := requestNow.Add(-2 * time.Hour)
	at := func(state string, since time.Duration) *RosterDialog {
		return &RosterDialog{State: state, OpenedAt: opened.Add(since).Format(time.RFC3339)}
	}
	for _, tc := range []struct {
		name    string
		dialogs []*RosterDialog
		want    int
	}{
		{"a new prompt does not bring back an answered one", []*RosterDialog{at("open", 0), {State: "none"}, at("open", 50*time.Minute)}, 0},
		{"state unknown, notice stays", []*RosterDialog{at("open", 0), at("unconfirmed", 0)}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notice := requestMessage("notice", "status", "p2p/floor__user", "floor", []string{reservedHuman}, "s1", opened.Add(16*time.Minute))
			notice.Labels = []string{"floor"}
			notice.Context = map[string]any{floorIncidentKey: Problem{Kind: ProblemSeatWaitsOnDialog, Session: "s1", Handle: "worker", CardID: opened.UTC().Format(time.RFC3339)}.Incident()}
			var roster []RosterEntry
			for i, dialog := range tc.dialogs {
				read := opened.Add(time.Duration(i+1) * 20 * time.Minute)
				next := []RosterEntry{{Session: "s1", Handle: "worker", ValidHandle: true, Dialog: dialog, LastReadAt: read}}
				keepDialogClearTimes(roster, next, read)
				roster = next
			}
			s := requestSnapshot(notice)
			amq := &s.Input.Results[0].Result
			amq.Roster, amq.AMQ.Sessions, amq.AMQ.Gates = roster, []SessionInfo{{Name: "s1"}}, []Gate{{Session: "s1", OpenCount: 1}}
			if got := len(s.Project(DefaultConfig(), requestNow, "test").Inbox.messages); got != tc.want {
				t.Fatalf("Inbox lists %d notices, want %d", got, tc.want)
			}
		})
	}
}
