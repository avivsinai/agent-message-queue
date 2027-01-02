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
		if len(m.Inbox.messages) != want || !strings.Contains(page.String(), fmt.Sprintf(`data-tab="inbox/mail">Messages<span class="tab-count">%d</span></a>`, want)) || len(m.Inbox.mailMore) != 0 {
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
		entry := thread.Entry{ID: fmt.Sprint("notice-", i), From: "floor", To: []string{call.argv[5]}, Thread: "p2p/floor__user", Subject: call.argv[slices.Index(call.argv, "--subject")+1], Kind: "status", Labels: []string{"floor"}, Body: call.body, Created: at.Format(time.RFC3339)}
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
		idle    time.Duration // the seat's last activity; zero is every read
		want    int
	}{
		{"a new prompt does not bring back an answered one", []*RosterDialog{at("open", 0), {State: "none"}, {State: "none"}, at("open", 70*time.Minute)}, 0, 0},
		{"state unknown, notice stays", []*RosterDialog{at("open", 0), at("unconfirmed", 0)}, 0, 1},
		// Review findings on #3279: a read stamped after the prompt opened, and
		// a later prompt that ended, each stood in for an answer.
		{"a prompt that opened during a read is not cleared by it", []*RosterDialog{{State: "none"}, {State: "none"}, at("open", 0), at("open", 70*time.Minute)}, 0, 1},
		{"a later prompt does not settle a lost one", []*RosterDialog{at("open", 0), {State: "none"}, at("open", 50*time.Minute), {State: "none"}}, 30 * time.Minute, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notice := requestMessage("notice", "status", "p2p/floor__user", "floor", []string{reservedHuman}, "s1", opened.Add(16*time.Minute))
			incident := Problem{Kind: ProblemSeatWaitsOnDialog, Session: "s1", Handle: "worker", CardID: opened.UTC().Format(time.RFC3339)}.Incident()
			notice.Subject, notice.Labels = floorNoticeSubject(ProblemSeatWaitsOnDialog), []string{"floor"}
			notice.Context = map[string]any{floorIncidentKey: incident}
			delivered := map[deliveredEntry]time.Time{{Incident: incident, To: reservedHuman, Session: "s1"}: opened.Add(16 * time.Minute)}
			var roster []RosterEntry
			for i, dialog := range tc.dialogs {
				read := opened.Add(time.Duration(i+1) * 20 * time.Minute)
				next := []RosterEntry{{Session: "s1", Handle: "worker", ValidHandle: true, Dialog: dialog, LastReadAt: read}}
				if tc.idle > 0 && opened.Add(tc.idle).Before(read) {
					next[0].LastReadAt = opened.Add(tc.idle)
				}
				retainDialogIncidents(roster, nil, next, delivered, read)
				keepDialogClearTimes(roster, nil, next, read, true)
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

// Review of the Grok prompt board change: doctor reads not_assessed after the
// answer, and keepDialogClearTimes recorded a clear time only for none, so
// the owner notice never left the Inbox.
func TestAnsweredGrokPromptNoticeLeavesTheInbox(t *testing.T) {
	opened := time.Date(2026, time.December, 11, 12, 0, 0, 0, time.UTC)
	prompt := RosterDialog{State: "open", OpenedAt: opened.Format(time.RFC3339), Harness: "grok", What: "permission"}
	answered := RosterDialog{State: "not_assessed", Harness: "grok"}

	commitNotice := func(t *testing.T, store Store, projectID string) (Snapshot, thread.Entry) {
		t.Helper()
		at := opened
		acq := Acquisition{ProjectID: projectID, Input: Input{Now: at, Results: []NamedResult{
			{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: at,
				AMQ:    &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: store.BaseRoot}}, Gates: []Gate{{Session: "s1", OpenCount: 1}}},
				Roster: []RosterEntry{{Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", Dialog: &prompt}}}},
			{Name: "amq-history", Result: Result{Status: StatusOK, ObservedAt: at}},
		}}}
		state, err := store.CommitState(context.Background(), acq)
		if err != nil {
			t.Fatal(err)
		}
		plan, runner := noticeTestPlan(t, store)
		plan.Recipients = []string{reservedHuman}
		plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: reservedHuman, ValidHandle: true})
		noticeAt := opened.Add(16 * time.Minute)
		plan.Now, plan.Published = func() time.Time { return noticeAt }, &state
		if report := Notify(context.Background(), plan); report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 1 {
			t.Fatalf("notice: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
		}
		call := runner.calls[0]
		entry := thread.Entry{ID: "notice-0", From: "floor", To: []string{call.argv[5]}, Thread: "p2p/floor__user", Subject: call.argv[slices.Index(call.argv, "--subject")+1], Kind: "status", Labels: []string{"floor"}, Body: call.body, Created: noticeAt.Format(time.RFC3339)}
		if err := json.Unmarshal([]byte(call.argv[slices.Index(call.argv, "--context")+1]), &entry.Context); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		acq.Input.Now = noticeAt
		acq.Input.Results[0].Result.ObservedAt = noticeAt
		acq.Messages = []Message{MessageFromEntry(store.BaseRoot, store.BaseRoot, "s1", entry, evidenceDigest(raw))}
		acq.Evidence = [][]byte{raw}
		if state, err = store.CommitState(context.Background(), acq); err != nil {
			t.Fatal(err)
		}
		if got := len(state.Project(DefaultConfig(), noticeAt, "test").Inbox.messages); got != 1 {
			t.Fatalf("open prompt Inbox lists %d notices, want 1", got)
		}
		return state, entry
	}

	commitDialog := func(t *testing.T, store Store, projectID string, entry thread.Entry, at time.Time, result Result) Snapshot {
		t.Helper()
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		result.ObservedAt = at
		if result.AMQ == nil {
			result.AMQ = &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: store.BaseRoot}}, Gates: []Gate{{Session: "s1", OpenCount: 1}}}
		}
		next, err := store.CommitState(context.Background(), Acquisition{ProjectID: projectID, Input: Input{Now: at, Results: []NamedResult{
			{Name: "amq", Result: result},
			{Name: "amq-history", Result: Result{Status: StatusOK, ObservedAt: at}},
		}}, Messages: []Message{MessageFromEntry(store.BaseRoot, store.BaseRoot, "s1", entry, evidenceDigest(raw))}, Evidence: [][]byte{raw}})
		if err != nil {
			t.Fatal(err)
		}
		return next
	}

	listed := func(t *testing.T, state Snapshot, at time.Time, want int) {
		t.Helper()
		if got := len(state.Project(DefaultConfig(), at, "test").Inbox.messages); got != want {
			t.Fatalf("Inbox lists %d notices, want %d", got, want)
		}
	}

	t.Run("answered", func(t *testing.T) {
		store, projectID := acquisitionTestStore(t)
		state, entry := commitNotice(t, store, projectID)
		held := opened.Add(17 * time.Minute)
		state = commitDialog(t, store, projectID, entry, held, Result{Status: StatusOK, Roster: []RosterEntry{{
			Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", Dialog: &answered,
		}}})
		listed(t, state, held, 1)

		done := opened.Add(18 * time.Minute)
		state = commitDialog(t, store, projectID, entry, done, Result{Status: StatusOK, Roster: []RosterEntry{{
			Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastReadAt: done, Dialog: &answered,
		}}})
		listed(t, state, done, 0)
	})

	t.Run("doctor read failed", func(t *testing.T) {
		store, projectID := acquisitionTestStore(t)
		state, entry := commitNotice(t, store, projectID)
		failed := opened.Add(18 * time.Minute)
		state = commitDialog(t, store, projectID, entry, failed, Result{Status: StatusDegraded, ReadFailed: true, Roster: []RosterEntry{{
			Session: "s1", Handle: "worker", ValidHandle: true, PresenceSource: "notifier_live", LastReadAt: failed,
		}}})
		listed(t, state, failed, 1)

		done := opened.Add(19 * time.Minute)
		state = commitDialog(t, store, projectID, entry, done, Result{Status: StatusOK, Roster: []RosterEntry{{
			Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastReadAt: done, Dialog: &answered,
		}}})
		listed(t, state, done, 0)
	})
}

// Review of the Grok prompt board change: after prompt A ended, a partial
// read stored Grok not_assessed and kept A's clear time. The next complete
// read treated that as already clear, so the notice for prompt B never left.
func TestGrokNoticeEndsAfterAPartialReadFollowingAnEarlierPrompt(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	opened := time.Date(2026, time.December, 11, 12, 0, 0, 0, time.UTC)
	promptA := RosterDialog{State: "open", OpenedAt: opened.Add(-30 * time.Minute).Format(time.RFC3339), Harness: "grok", What: "permission"}
	promptB := RosterDialog{State: "open", OpenedAt: opened.Format(time.RFC3339), Harness: "grok", What: "permission"}
	answered := RosterDialog{State: "not_assessed", Harness: "grok"}
	seat := func(d *RosterDialog, active time.Time) []RosterEntry {
		return []RosterEntry{{Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastReadAt: active, Dialog: d}}
	}
	var messages []Message
	var evidence [][]byte
	commit := func(at time.Time, status SourceStatus, roster []RosterEntry) Snapshot {
		t.Helper()
		state, err := store.CommitState(context.Background(), Acquisition{ProjectID: projectID, Input: Input{Now: at, Results: []NamedResult{
			{Name: "amq", Result: Result{Status: status, ObservedAt: at,
				AMQ:    &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: store.BaseRoot}}, Gates: []Gate{{Session: "s1", OpenCount: 1}}},
				Roster: roster}},
			{Name: "amq-history", Result: Result{Status: StatusOK, ObservedAt: at}},
		}}, Messages: messages, Evidence: evidence})
		if err != nil {
			t.Fatal(err)
		}
		return state
	}

	commit(opened.Add(-30*time.Minute), StatusOK, seat(&promptA, time.Time{}))
	commit(opened.Add(-20*time.Minute), StatusOK, seat(&answered, opened.Add(-21*time.Minute)))
	state := commit(opened, StatusOK, seat(&promptB, time.Time{}))
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{reservedHuman}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: reservedHuman, ValidHandle: true})
	noticeAt := opened.Add(16 * time.Minute)
	plan.Now, plan.Published = func() time.Time { return noticeAt }, &state
	if report := Notify(context.Background(), plan); report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 1 {
		t.Fatalf("notice: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
	call := runner.calls[0]
	entry := thread.Entry{ID: "notice-0", From: "floor", To: []string{call.argv[5]}, Thread: "p2p/floor__user", Subject: call.argv[slices.Index(call.argv, "--subject")+1], Kind: "status", Labels: []string{"floor"}, Body: call.body, Created: noticeAt.Format(time.RFC3339)}
	if err := json.Unmarshal([]byte(call.argv[slices.Index(call.argv, "--context")+1]), &entry.Context); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	messages = []Message{MessageFromEntry(store.BaseRoot, store.BaseRoot, "s1", entry, evidenceDigest(raw))}
	evidence = [][]byte{raw}
	state = commit(noticeAt, StatusOK, seat(&promptB, time.Time{}))
	if got := len(state.Project(DefaultConfig(), noticeAt, "test").Inbox.messages); got != 1 {
		t.Fatalf("open prompt Inbox lists %d notices, want 1", got)
	}

	gone := opened.Add(17 * time.Minute)
	state = commit(gone, StatusOK, seat(&answered, time.Time{}))
	if got := len(state.Project(DefaultConfig(), gone, "test").Inbox.messages); got != 1 {
		t.Fatalf("lost marker without later activity Inbox lists %d notices, want 1", got)
	}

	active := opened.Add(18 * time.Minute)
	state = commit(active, StatusDegraded, seat(&answered, active))
	if got := len(state.Project(DefaultConfig(), active, "test").Inbox.messages); got != 1 {
		t.Fatalf("partial read after the answer Inbox lists %d notices, want 1", got)
	}

	done := opened.Add(19 * time.Minute)
	state = commit(done, StatusOK, seat(&answered, active))
	if got := len(state.Project(DefaultConfig(), done, "test").Inbox.messages); got != 0 {
		t.Fatalf("complete read after the partial one Inbox lists %d notices, want 0", got)
	}
}
