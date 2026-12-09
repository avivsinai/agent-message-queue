package board

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func dispatchViewFixture() Model {
	now := time.Date(2026, 12, 9, 20, 0, 0, 0, time.UTC)
	readyCard := Card{
		ID:        "bead:proj-r1",
		Title:     "Wire dispatch controls",
		Summary:   "Owner picks a seat from the board.",
		Authority: "beads",
		Stage:     StageReady,
		Refs:      []Ref{{Kind: RefBead, ID: "proj-r1"}},
	}
	activeCard := Card{
		ID:        "bead:proj-a1",
		Title:     "Ship board usage history",
		Summary:   "Active work with an open PR.",
		Authority: "beads",
		Stage:     StageInProgress,
		Owners:    []Owner{{Kind: OwnerAgent, Handle: "agy"}},
		Refs:      []Ref{{Kind: RefBead, ID: "proj-a1"}},
		Items: []Item{
			{Ref: Ref{Kind: RefBead, ID: "proj-a1"}, Source: "beads", State: StateActive},
			{Ref: Ref{Kind: RefForge, ID: "github.com/example/repo#2070"}, Source: "github", State: StateActive, Evidence: []Evidence{{Field: "type", Value: ForgePullRequest}}},
		},
	}
	return Model{
		Schema:      Schema,
		Version:     "test",
		GeneratedAt: now,
		PublishedAt: now,
		ConfirmedAt: now,
		Config:      DefaultConfig(),
		Projects:    emptyProjectSet("empty"),
		Roster: []RosterSession{
			{
				Session: "",
				Agents: []RosterAgent{
					{RosterEntry: RosterEntry{Handle: "agy"}},
					{RosterEntry: RosterEntry{Handle: "codex-lead"}},
					{RosterEntry: RosterEntry{Handle: reservedHuman, Human: true}},
				},
			},
		},
		Requests: RequestView{
			Recent: []Request{localAssignmentRequest("proj-a1", "", "user", "agy")},
		},
		Columns: []ColumnView{
			{ID: ColumnUnclaimed, Cards: []Card{readyCard}},
			{ID: ColumnInFlight, Cards: []Card{activeCard}},
		},
		Flow: []StageView{
			{ID: StageReady, Title: "Ready", CardIDs: []string{readyCard.ID}},
			{ID: StageInProgress, Title: "In progress", CardIDs: []string{activeCard.ID}},
		},
	}
}

// Regression from the dispatch retry review: an old board form could mutate a
// newer assignment, and Assign could silently reopen a finished item.
func TestDispatchFormsPreserveViewedAssignment(t *testing.T) {
	m := dispatchViewFixture()
	m.Requests.Recent[0].Message.ID = "seen-opener"
	closed := localAssignmentRequest("proj-r1", "", "user", "agy")
	closed.Open = false
	closed.ObligationState = ObligationClosed
	m.Requests.Older = []Request{closed}
	var out strings.Builder
	if err := writeLiveHTML(&out, m, "write-token", ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`data-dispatch-form="dispatch.move" data-item="proj-a1" data-session="" data-expect="seen-opener"`,
		`data-dispatch-form="dispatch.finish" data-item="proj-a1" data-session="" data-expect="seen-opener"`,
		`data-dispatch-form="dispatch.reopen" data-item="proj-r1"`,
		`<summary>Reopen</summary>`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestRoadmapAndProjectsDispatchControls(t *testing.T) {
	model := dispatchViewFixture()

	var liveOut strings.Builder
	if err := writeLiveHTML(&liveOut, model, "write-token-1", ""); err != nil {
		t.Fatal(err)
	}
	html := liveOut.String()
	for _, viewID := range []string{"view-roadmap", "view-projects"} {
		start := strings.Index(html, `id="`+viewID+`"`)
		if start < 0 {
			t.Fatalf("missing section %s", viewID)
		}
		section := html[start:]
		if end := strings.Index(section, "</section>\n<section"); end > 0 {
			section = section[:end]
		}
		for _, want := range []string{
			`data-write-token="write-token-1"`,
			`data-dispatch-form="dispatch.assign"`,
			`data-item="proj-r1"`,
			`<option value="agy"`,
			`<option value="codex-lead"`,
			`data-dispatch-form="dispatch.move"`,
			`data-dispatch-form="dispatch.finish"`,
			`data-item="proj-a1"`,
			`value="2070"`,
		} {
			if !strings.Contains(section, want) {
				t.Errorf("%s missing %q", viewID, want)
			}
		}
		if strings.Contains(section, "tell the lead") {
			t.Errorf("%s still says tell the lead", viewID)
		}
		if strings.Contains(section, `<option value="user"`) {
			t.Errorf("%s offered reserved human handle in seat picker", viewID)
		}
	}

	var staticOut strings.Builder
	if err := WriteLiveHTML(&staticOut, model); err != nil {
		t.Fatal(err)
	}
	staticHTML := staticOut.String()
	start := strings.Index(staticHTML, `id="view-roadmap"`)
	end := strings.Index(staticHTML[start:], `id="view-history"`)
	if start < 0 || end < 0 {
		t.Fatal("missing roadmap bounds in static HTML")
	}
	roadmapStatic := staticHTML[start : start+end]
	if strings.Contains(roadmapStatic, "<form") {
		t.Fatal("read-only Roadmap rendered dispatch forms without a write token")
	}
	if !strings.Contains(roadmapStatic, "proj-r1") || !strings.Contains(roadmapStatic, "proj-a1") {
		t.Fatal("read-only Roadmap omitted work items")
	}
}

func TestLiveHandlerDispatchActions(t *testing.T) {
	const (
		host       = "127.0.0.1:4321"
		routeToken = "route-tok"
		writeToken = "write-tok"
	)
	var got []AnswerRequest
	live := &Live{
		WriteToken: writeToken,
		Submit: func(_ context.Context, q AnswerRequest) AnswerResult {
			got = append(got, q)
			if q.Action == ActionDispatchFinish && q.PR == "" && q.Disposition == "" {
				return AnswerResult{
					ActionID: q.ActionID,
					Item:     q.Item,
					Reason:   "finish requires a verified merged PR and merge commit",
				}
			}
			return AnswerResult{
				ActionID:  q.ActionID,
				OK:        true,
				ID:        "msg-1",
				Item:      q.Item,
				Assignee:  q.Handle,
				BusClosed: q.Action == ActionDispatchFinish,
			}
		},
	}
	handler := live.Handler(routeToken, host)
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://"+host+"/"+routeToken+"/actions", strings.NewReader(body))
		req.Host = host
		req.Header.Set("Origin", "http://"+host)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-AMQ-Write-Token", writeToken)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	actionID := ownerSendStoreActionID("0123456789ab")
	for _, tc := range []struct {
		name     string
		body     string
		wantCode int
		wantText string
	}{
		{
			name:     "assign",
			body:     `{"action":"dispatch.assign","action_id":"` + actionID + `","item":"proj-r1","handle":"agy","text":"Take this bead."}`,
			wantCode: http.StatusOK,
			wantText: `"ok":true`,
		},
		{
			name:     "reopen",
			body:     `{"action":"dispatch.reopen","action_id":"` + actionID + `","item":"proj-r1","handle":"agy"}`,
			wantCode: http.StatusOK,
			wantText: `"ok":true`,
		},
		{
			name:     "move",
			body:     `{"action":"dispatch.move","action_id":"` + actionID + `","item":"proj-a1","expect":"seen-opener","handle":"codex-lead","reason":"rebalancing"}`,
			wantCode: http.StatusOK,
			wantText: `"assignee":"codex-lead"`,
		},
		{
			name:     "finish with pr",
			body:     `{"action":"dispatch.finish","action_id":"` + actionID + `","item":"proj-a1","expect":"seen-opener","pr":"2070"}`,
			wantCode: http.StatusOK,
			wantText: `"bus_closed":true`,
		},
		{
			name:     "finish with disposition",
			body:     `{"action":"dispatch.finish","action_id":"` + actionID + `","item":"proj-a1","expect":"seen-opener","disposition":"wontfix","reason":"superseded"}`,
			wantCode: http.StatusOK,
			wantText: `"ok":true`,
		},
		{
			name:     "refused finish returns verbatim reason",
			body:     `{"action":"dispatch.finish","action_id":"` + actionID + `","item":"proj-a1"}`,
			wantCode: http.StatusConflict,
			wantText: "finish requires a verified merged PR and merge commit",
		},
		{
			name:     "flag-like item rejected",
			body:     `{"action":"dispatch.assign","action_id":"` + actionID + `","item":"--help","handle":"agy"}`,
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "finish pr and disposition mutually exclusive",
			body:     `{"action":"dispatch.finish","action_id":"` + actionID + `","item":"proj-a1","expect":"seen-opener","pr":"2070","disposition":"done","reason":"both"}`,
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "finish disposition requires reason",
			body:     `{"action":"dispatch.finish","action_id":"` + actionID + `","item":"proj-a1","expect":"seen-opener","disposition":"wontfix"}`,
			wantCode: http.StatusBadRequest,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := post(tc.body)
			if w.Code != tc.wantCode {
				t.Fatalf("HTTP %d (want %d): %s", w.Code, tc.wantCode, w.Body.String())
			}
			if tc.wantText != "" && !strings.Contains(w.Body.String(), tc.wantText) {
				t.Fatalf("body %q lacks %q", w.Body.String(), tc.wantText)
			}
		})
	}
	if len(got) != 6 {
		t.Fatalf("submitted %d requests, want 6", len(got))
	}
	var decoded AnswerResult
	if err := json.Unmarshal(post(`{"action":"dispatch.finish","action_id":"`+actionID+`","item":"proj-a1"}`).Body.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Reason != "finish requires a verified merged PR and merge commit" {
		t.Fatalf("refusal reason = %q", decoded.Reason)
	}
}

// Regression test for PR #2081 review findings: Move/Finish require an open
// deterministic work/<hash> assignment in an unambiguous local queue; unrelated
// attached todos on other threads and roster-only assignees must not authorize
// or hide an assignment route.
func TestDispatchMoveScopesSeatsAndRefusesAmbiguousSession(t *testing.T) {
	now := time.Date(2026, 12, 9, 20, 0, 0, 0, time.UTC)
	sessACard := Card{
		ID: "bead:proj-s1", Title: "Session A work", Authority: "beads", Stage: StageInProgress,
		Owners: []Owner{{Kind: OwnerAgent, Handle: "agy"}},
		Refs:   []Ref{{Kind: RefBead, ID: "proj-s1"}},
	}
	rosterOnlyCard := Card{
		ID: "bead:proj-roster-only", Title: "Roster-only assignee", Authority: "beads", Stage: StageInProgress,
		Owners: []Owner{{Kind: OwnerAgent, Handle: "solo"}},
		Refs:   []Ref{{Kind: RefBead, ID: "proj-roster-only"}},
	}
	ambigWorkCard := Card{
		ID: "bead:proj-ambig", Title: "Duplicate work threads", Authority: "beads", Stage: StageInProgress,
		Owners: []Owner{{Kind: OwnerAgent, Handle: "worker"}},
		Refs:   []Ref{{Kind: RefBead, ID: "proj-ambig"}},
	}
	baseCard := Card{
		ID: "bead:proj-base", Title: "Base root work", Authority: "beads", Stage: StageInProgress,
		Owners: []Owner{{Kind: OwnerAgent, Handle: "solo"}},
		Refs:   []Ref{{Kind: RefBead, ID: "proj-base"}},
	}
	model := Model{
		Schema: Schema, Version: "test", GeneratedAt: now, PublishedAt: now, ConfirmedAt: now,
		Config: DefaultConfig(), Projects: emptyProjectSet("empty"),
		Roster: []RosterSession{
			{Session: "", Agents: []RosterAgent{{RosterEntry: RosterEntry{Handle: "solo"}}}},
			{Session: "sess-a", Agents: []RosterAgent{{RosterEntry: RosterEntry{Handle: "agy"}}, {RosterEntry: RosterEntry{Handle: "worker"}}}},
			{Session: "sess-b", Agents: []RosterAgent{{RosterEntry: RosterEntry{Handle: "codex-lead"}}, {RosterEntry: RosterEntry{Handle: "worker"}}}},
		},
		Requests: RequestView{
			Recent: []Request{
				localAssignmentRequest("proj-s1", "sess-a", "user", "agy"),
				// Unrelated open todo in sess-b attached to proj-s1 must not hide sess-a.
				{
					Open:       true,
					Sender:     &Participant{Session: "sess-b", Handle: "user"},
					Recipients: []RequestRecipient{{Handle: "codex-lead", Session: "sess-b", Scoped: true}},
					Message:    Message{Kind: "todo", Session: "sess-b", Thread: "p2p/codex-lead__user", From: "user", To: []string{"codex-lead"}},
					Tasks:      []RequestTask{{TaskID: "bead:proj-s1", Title: "Session A work"}},
				},
				// Two open deterministic work threads in different sessions -> ambiguous.
				localAssignmentRequest("proj-ambig", "sess-a", "user", "worker"),
				localAssignmentRequest("proj-ambig", "sess-b", "user", "worker"),
				// Proven base-root deterministic work thread.
				localAssignmentRequest("proj-base", "", "user", "solo"),
			},
		},
		Columns: []ColumnView{{ID: ColumnInFlight, Cards: []Card{sessACard, rosterOnlyCard, ambigWorkCard, baseCard}}},
		Flow:    []StageView{{ID: StageInProgress, Title: "In progress", CardIDs: []string{sessACard.ID, rosterOnlyCard.ID, ambigWorkCard.ID, baseCard.ID}}},
	}

	var out strings.Builder
	if err := writeLiveHTML(&out, model, "write-token-1", ""); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	start := strings.Index(html, `id="view-roadmap"`)
	end := strings.Index(html[start:], `id="view-history"`)
	section := html[start : start+end]

	itemSlice := func(id string) string {
		marker := `data-dispatch-item="` + id + `"`
		i := strings.Index(section, marker)
		if i < 0 {
			t.Fatalf("missing item %s", id)
		}
		rest := section[i:]
		if j := strings.Index(rest, "</li>"); j > 0 {
			return rest[:j]
		}
		return rest
	}

	s1 := itemSlice("proj-s1")
	if !strings.Contains(s1, `data-dispatch-form="dispatch.move" data-item="proj-s1" data-session="sess-a"`) {
		t.Errorf("proj-s1 move form missing sess-a session (unrelated attached todo hid assignment?): %s", s1)
	}
	if strings.Contains(s1, `value="codex-lead"`) || strings.Contains(s1, `value="solo"`) {
		t.Errorf("proj-s1 move form offered seats outside sess-a: %s", s1)
	}
	if !strings.Contains(s1, `value="worker"`) {
		t.Errorf("proj-s1 move form missing sess-a peer worker: %s", s1)
	}

	rosterOnly := itemSlice("proj-roster-only")
	if strings.Contains(rosterOnly, `data-dispatch-form="dispatch.move"`) || strings.Contains(rosterOnly, `data-dispatch-form="dispatch.finish"`) {
		t.Errorf("roster-only assignee without open work thread must not offer Move or Finish forms: %s", rosterOnly)
	}

	ambig := itemSlice("proj-ambig")
	if strings.Contains(ambig, `data-dispatch-form="dispatch.move"`) || strings.Contains(ambig, `data-dispatch-form="dispatch.finish"`) {
		t.Errorf("ambiguous-session item must not offer Move or Finish forms: %s", ambig)
	}

	base := itemSlice("proj-base")
	if strings.Contains(base, `data-dispatch-form="dispatch.move"`) {
		t.Errorf("single-seat base-root item offered Move to current assignee: %s", base)
	}
	if !strings.Contains(base, "Move unavailable: no other seats in this assignment session.") {
		t.Errorf("single-seat base-root item missing unavailable reason: %s", base)
	}
	if !strings.Contains(base, `data-dispatch-form="dispatch.finish" data-item="proj-base" data-session=""`) {
		t.Errorf("proven base-root item missing base Finish form: %s", base)
	}
	if strings.Contains(base, `value="agy"`) || strings.Contains(base, `value="codex-lead"`) {
		t.Errorf("base-root controls leaked named-session seats: %s", base)
	}
	if strings.Contains(s1, `value="agy"`) {
		t.Errorf("proj-s1 move form offered current assignee agy: %s", s1)
	}
}

// Regression test for PR #2081 review finding 2: dispatch controls belong only
// to Ready (Assign) and In progress (Move/Finish), not Backlog or In review.
func TestDispatchPageLimitsControlsToReadyAndInProgressStages(t *testing.T) {
	now := time.Date(2026, 12, 9, 20, 0, 0, 0, time.UTC)
	readyCard := Card{ID: "bead:proj-ready", Title: "Ready", Authority: "beads", Stage: StageReady, Refs: []Ref{{Kind: RefBead, ID: "proj-ready"}}}
	backlogCard := Card{ID: "bead:proj-backlog", Title: "Backlog", Authority: "beads", Stage: StageBacklog, Refs: []Ref{{Kind: RefBead, ID: "proj-backlog"}}}
	activeCard := Card{ID: "bead:proj-active", Title: "Active", Authority: "beads", Stage: StageInProgress, Owners: []Owner{{Kind: OwnerAgent, Handle: "agy"}}, Refs: []Ref{{Kind: RefBead, ID: "proj-active"}}}
	reviewCard := Card{ID: "bead:proj-review", Title: "Review", Authority: "beads", Stage: StageInReview, Owners: []Owner{{Kind: OwnerAgent, Handle: "agy"}}, Refs: []Ref{{Kind: RefBead, ID: "proj-review"}}}
	model := Model{
		Schema: Schema, Version: "test", GeneratedAt: now, PublishedAt: now, ConfirmedAt: now,
		Config: DefaultConfig(), Projects: emptyProjectSet("empty"),
		Roster: []RosterSession{{Session: "", Agents: []RosterAgent{{RosterEntry: RosterEntry{Handle: "agy"}}}}},
		Columns: []ColumnView{
			{ID: ColumnUnclaimed, Cards: []Card{readyCard, backlogCard}},
			{ID: ColumnInFlight, Cards: []Card{activeCard, reviewCard}},
		},
		Flow: []StageView{
			{ID: StageBacklog, Title: "Backlog", CardIDs: []string{backlogCard.ID}},
			{ID: StageReady, Title: "Ready", CardIDs: []string{readyCard.ID}},
			{ID: StageInProgress, Title: "In progress", CardIDs: []string{activeCard.ID}},
			{ID: StageInReview, Title: "In review", CardIDs: []string{reviewCard.ID}},
		},
	}
	page := buildProjectDispatchPage(model)
	if len(page.Ready) != 1 || page.Ready[0].ID != "proj-ready" {
		t.Fatalf("Ready = %+v, want only proj-ready", page.Ready)
	}
	if len(page.InProgress) != 1 || page.InProgress[0].ID != "proj-active" {
		t.Fatalf("InProgress = %+v, want only proj-active", page.InProgress)
	}
}

// Regression test for PR #2081 review finding: a cross-session todo on the
// deterministic work thread (sender in alpha, recipient in beta, or missing
// resolved local participants) is not a valid local dispatch assignment and
// must withhold Move/Finish controls.
func TestDispatchCrossSessionWorkThreadWithholdsControls(t *testing.T) {
	m := Model{
		Requests: RequestView{
			Recent: []Request{
				{
					Open: true,
					Message: Message{
						Thread:  DispatchThreadID("proj-x1"),
						ID:      "cross-session-opener",
						Kind:    "todo",
						Session: "alpha",
						From:    "lead",
						To:      []string{"worker"},
						Context: map[string]any{"task_ref": "proj-x1"},
						Copies: []MessageCopy{
							{Session: "alpha", Agents: []string{"lead"}},
							{Session: "beta", Agents: []string{"worker"}},
						},
					},
				},
				{
					Open:   true,
					Sender: &Participant{Session: "alpha", Handle: "lead"},
					Recipients: []RequestRecipient{
						{Handle: "worker", Session: "beta", Scoped: true},
					},
					Message: Message{
						Thread:  DispatchThreadID("proj-x2"),
						ID:      "cross-session-opener",
						Kind:    "todo",
						Session: "alpha",
						From:    "lead",
						To:      []string{"worker"},
						Context: map[string]any{"task_ref": "proj-x2"},
					},
				},
			},
		},
	}
	for _, id := range []string{"proj-x1", "proj-x2"} {
		if got := resolveCardDispatch(m, id); got.known {
			t.Fatalf("cross-session request for %s offered local Move/Finish in %q", id, got.session)
		}
	}
}

// Regression test for PR #2089 review finding 2: during an incomplete move
// (original and successor todos both open in one session), Finish is refused
// and Move cannot target a third seat. Offer only a provable resume target
// (or neither control when unprovable) and explain the incomplete move.
func TestDispatchIncompleteMoveWithholdsFinishAndThirdSeat(t *testing.T) {
	t.Run("unprovable order withholds both controls", func(t *testing.T) {
		m := dispatchViewFixture()
		m.Requests.Recent = []Request{
			localAssignmentRequest("proj-a1", "", "lead", "agy"),
			localAssignmentRequest("proj-a1", "", "user", "codex-lead"),
		}
		m.Roster[0].Agents = append(m.Roster[0].Agents, RosterAgent{RosterEntry: RosterEntry{Handle: "third"}})
		var out strings.Builder
		if err := writeLiveHTML(&out, m, "write-token", ""); err != nil {
			t.Fatal(err)
		}
		_, card, ok := strings.Cut(out.String(), `data-dispatch-item="proj-a1"`)
		if !ok {
			t.Fatal("missing card")
		}
		card, _, _ = strings.Cut(card, "</li>")
		if strings.Contains(card, `data-dispatch-form="dispatch.finish"`) || strings.Contains(card, `data-dispatch-form="dispatch.move"`) || strings.Contains(card, `value="third"`) {
			t.Fatalf("unprovable incomplete move offered invalid controls: %s", card)
		}
		if !strings.Contains(card, "Incomplete move") {
			t.Fatalf("incomplete move missing explanation: %s", card)
		}
	})

	t.Run("provable successor offers only resume Move target", func(t *testing.T) {
		m := dispatchViewFixture()
		orig := localAssignmentRequest("proj-a1", "", "lead", "agy")
		orig.Message.ID = "req-orig"
		orig.Message.Created = "2026-12-09T19:00:00Z"
		next := localAssignmentRequest("proj-a1", "", "user", "codex-lead")
		next.Message.ID = "req-next"
		next.Message.Created = "2026-12-09T19:05:00Z"
		next.Message.Context["move_reason"] = "resume handoff"
		m.Requests.Recent = []Request{orig, next}
		m.Roster[0].Agents = append(m.Roster[0].Agents, RosterAgent{RosterEntry: RosterEntry{Handle: "third"}})
		var out strings.Builder
		if err := writeLiveHTML(&out, m, "write-token", ""); err != nil {
			t.Fatal(err)
		}
		_, card, ok := strings.Cut(out.String(), `data-dispatch-item="proj-a1"`)
		if !ok {
			t.Fatal("missing card")
		}
		card, _, _ = strings.Cut(card, "</li>")
		if strings.Contains(card, `data-dispatch-form="dispatch.finish"`) {
			t.Fatalf("incomplete move offered Finish: %s", card)
		}
		if !strings.Contains(card, `data-expect="req-orig"`) || !strings.Contains(card, `data-dispatch-form="dispatch.move"`) || !strings.Contains(card, `value="codex-lead"`) {
			t.Fatalf("incomplete move missing resume Move to codex-lead: %s", card)
		}
		if !strings.Contains(card, `value="resume handoff"`) {
			t.Error("resume Move omitted the recorded reason")
		}
		next.Message.Context["predecessor"] = "unrelated"
		if resolveCardDispatch(m, "proj-a1").known {
			t.Error("resume Move accepted a different recorded predecessor")
		}
		if strings.Contains(card, `value="third"`) || strings.Contains(card, `value="agy"`) {
			t.Fatalf("incomplete move offered non-resume seat: %s", card)
		}
		if !strings.Contains(card, "Incomplete move") {
			t.Fatalf("incomplete move missing explanation: %s", card)
		}
	})
}

func localAssignmentRequest(beadID, session, sender, assignee string) Request {
	return Request{
		Open:       true,
		Sender:     &Participant{Session: session, Handle: sender},
		Recipients: []RequestRecipient{{Handle: assignee, Session: session, Scoped: true}},
		Message: Message{
			ID:      "opener-" + beadID + "-" + assignee,
			Kind:    "todo",
			Session: session,
			Thread:  DispatchThreadID(beadID),
			From:    sender,
			To:      []string{assignee},
			Context: map[string]any{"task_ref": beadID},
			Copies:  []MessageCopy{{Session: session, Agents: []string{sender, assignee}}},
		},
	}
}
