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
		Stage:     StageBacklog,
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
		Columns: []ColumnView{
			{ID: ColumnUnclaimed, Cards: []Card{readyCard}},
			{ID: ColumnInFlight, Cards: []Card{activeCard}},
		},
		Flow: []StageView{
			{ID: StageBacklog, Title: "Backlog", CardIDs: []string{readyCard.ID}},
			{ID: StageInProgress, Title: "In progress", CardIDs: []string{activeCard.ID}},
		},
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
			name:     "move",
			body:     `{"action":"dispatch.move","action_id":"` + actionID + `","item":"proj-a1","handle":"codex-lead","reason":"rebalancing"}`,
			wantCode: http.StatusOK,
			wantText: `"assignee":"codex-lead"`,
		},
		{
			name:     "finish with pr",
			body:     `{"action":"dispatch.finish","action_id":"` + actionID + `","item":"proj-a1","pr":"2070"}`,
			wantCode: http.StatusOK,
			wantText: `"bus_closed":true`,
		},
		{
			name:     "finish with disposition",
			body:     `{"action":"dispatch.finish","action_id":"` + actionID + `","item":"proj-a1","disposition":"wontfix","reason":"superseded"}`,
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
			body:     `{"action":"dispatch.finish","action_id":"` + actionID + `","item":"proj-a1","pr":"2070","disposition":"done","reason":"both"}`,
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "finish disposition requires reason",
			body:     `{"action":"dispatch.finish","action_id":"` + actionID + `","item":"proj-a1","disposition":"wontfix"}`,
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
	if len(got) != 5 {
		t.Fatalf("submitted %d requests, want 5", len(got))
	}
	var decoded AnswerResult
	if err := json.Unmarshal(post(`{"action":"dispatch.finish","action_id":"`+actionID+`","item":"proj-a1"}`).Body.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Reason != "finish requires a verified merged PR and merge commit" {
		t.Fatalf("refusal reason = %q", decoded.Reason)
	}
}
