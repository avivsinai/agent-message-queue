package board

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestLiveSessionWithoutLaunchBindingIsNotClosedLaunch(t *testing.T) {
	var session SessionInfo
	if err := json.Unmarshal([]byte(`{"name":"ordinary","path":"/fixture/.agent-mail/ordinary","agents":["worker","user"],"close":{"outcome":"already_closed","binding":"absent"}}`), &session); err != nil {
		t.Fatal(err)
	}
	model := Build(Input{
		Config: DefaultConfig(),
		Now:    time.Now(),
		Results: []NamedResult{{Name: "amq", Result: Result{
			Status: StatusOK,
			AMQ:    &AMQContext{Sessions: []SessionInfo{session}},
			Roster: []RosterEntry{{Session: "ordinary", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", PresenceStatus: "active"}},
		}}},
	})
	for _, launch := range model.LaunchSessions {
		if launch.Name == "ordinary" {
			t.Fatalf("a live session without a launch binding became a managed launch: %+v", launch)
		}
	}
	for _, session := range buildFloorPage(model, time.Now(), model.FlowCards()).Sessions {
		if len(session.Stations) == 0 {
			t.Fatalf("launch-only session created an empty Floor group: %+v", session)
		}
	}
}

func TestUnboundSessionKeepsLaunchEvidenceOnlyWithoutLiveSeats(t *testing.T) {
	now := time.Now().UTC()
	oneSecondBeforeClose := now.Add(-time.Second)
	oneHourAfterClose := now.Add(time.Hour)
	for _, test := range []struct {
		name, presenceSource, presenceStatus string
		ageSeconds                           float64
		closedAt, presenceAt, observedAt     *time.Time
		wantReopen                           bool
	}{
		{name: "live seat", presenceSource: "notifier_live", presenceStatus: "active"},
		{name: "inactive closed team", presenceStatus: "unknown", wantReopen: true},
		{name: "presence at close", presenceSource: "recent_activity", presenceStatus: "active", closedAt: &now, wantReopen: true},
		{name: "presence older than close", presenceSource: "recent_activity", presenceStatus: "active", ageSeconds: 2, closedAt: &oneSecondBeforeClose, wantReopen: true},
		{name: "presence newer than close", presenceSource: "recent_activity", presenceStatus: "active", closedAt: &oneSecondBeforeClose},
		{name: "presence file older than close with delayed read", presenceSource: "recent_activity", presenceStatus: "active", closedAt: &now, presenceAt: &oneSecondBeforeClose, observedAt: &oneHourAfterClose, wantReopen: true},
		{name: "recent presence without close timestamp", presenceSource: "recent_activity", presenceStatus: "active"},
		{name: "finished presence without close timestamp", presenceSource: "recent_activity", presenceStatus: "finished"},
		{name: "live notifier at close", presenceSource: "notifier_live", presenceStatus: "active", closedAt: &now},
	} {
		t.Run(test.name, func(t *testing.T) {
			readAt := now
			if test.observedAt != nil {
				readAt = *test.observedAt
			}
			var presenceAt time.Time
			if test.presenceAt != nil {
				presenceAt = *test.presenceAt
			}
			model := Build(Input{Config: DefaultConfig(), Now: now, Results: []NamedResult{{Name: "amq", Result: Result{
				Status: StatusOK, ObservedAt: readAt,
				AMQ: &AMQContext{
					Sessions:      []SessionInfo{{Name: "ordinary", Agents: []string{"worker", "user"}, Close: &LaunchCloseState{Outcome: "already_closed", Binding: "absent", ClosedAt: test.closedAt}}},
					Conversations: []Conversation{{Session: "ordinary", Handle: "worker", ID: "saved-worker", Source: "launch", State: "ready"}},
				},
				Roster: []RosterEntry{{Session: "ordinary", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: test.presenceSource, PresenceStatus: test.presenceStatus, PresenceAgeSeconds: test.ageSeconds, PresenceAt: presenceAt}},
			}}}})
			var managed *SessionInfo
			for i := range model.LaunchSessions {
				if model.LaunchSessions[i].Name == "ordinary" {
					managed = &model.LaunchSessions[i]
				}
			}
			if test.wantReopen != (managed != nil) {
				t.Fatalf("managed-launch publication = %+v, want Reopen %t", managed, test.wantReopen)
			}
			var page sessionLaunchView
			if managed != nil {
				applyLaunchState(&page, *managed, model.Conversations)
			}
			if !test.wantReopen && (page.LaunchState == "Closed" || page.ResumeAction != nil) {
				t.Fatalf("live unbound session advertised Resume: %+v", page)
			}
			if test.wantReopen && (page.ResumeAction == nil || !page.ResumeAction.Enabled) {
				t.Fatalf("closed team lost saved launch conversations: %+v", page)
			}
			for _, session := range buildFloorPage(model, now, model.FlowCards()).Sessions {
				if len(session.Stations) == 0 {
					t.Fatalf("launch-only session created an empty Floor group: %+v", session)
				}
			}
		})
	}
}

func TestCloseStopWarningIncludesNoHookClaudeSignal(t *testing.T) {
	got := closeStopWarning("live", []Conversation{
		{Session: "live", Source: "launch", Provider: launch.ClaudeProvider},
	})
	if got != launch.ClaudeStopWarning {
		t.Fatalf("warning=%q", got)
	}
}

func TestTeamRendersLaunchActionsAndKnownBlockReason(t *testing.T) {
	model := Model{
		Stations: []Station{{Session: "live", Handle: "leader", Role: "lead"}},
		LaunchSessions: []SessionInfo{
			{Name: "vacant", Close: &LaunchCloseState{Outcome: "would_close", Generation: "g-vacant"}},
			{Name: "live", Close: &LaunchCloseState{Outcome: "action_required", Generation: "g-live", Reason: "seat_live_or_unverified"}},
			{Name: "closed", Agents: []string{"lead"}, Close: &LaunchCloseState{Outcome: "already_closed"}},
			{Name: "reboot", Close: &LaunchCloseState{Outcome: "action_required", Generation: "g-reboot"}, Reboot: &LaunchRebootState{Status: "eligible", Generation: "g-reboot"}},
		},
		Conversations: []Conversation{
			{Session: "closed", Handle: "lead", ID: "saved-conversation", Source: "launch", State: "ready"},
			{Session: "live", Handle: "coder", Provider: "codex", Source: "launch", State: "ready"},
		},
	}
	model.TeamPage = TeamViewPage{Sessions: []TeamSessionPage{
		{Session: "vacant", ID: "team/vacant", Name: "vacant"},
		{Session: "live", ID: "team/live", Name: "live"},
		{Session: "closed", ID: "team/closed", Name: "closed"},
		{Session: "reboot", ID: "team/reboot", Name: "reboot"},
	}}
	leads := publishedLeadHandles(model)
	for i := range model.TeamPage.Sessions {
		page := &model.TeamPage.Sessions[i]
		page.sessionLaunchView = sessionLaunchView{LeadHandle: leads[page.Session]}
		applyLaunchState(&page.sessionLaunchView, model.LaunchSessions[i], model.Conversations)
	}
	data := buildPage(model, "")
	data.WriteToken = "owner-token"
	var page strings.Builder
	if err := writePage(&page, model, data, boardViews, loadPageTemplate()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"session-launch", `data-session="vacant"`, ">Close team<", "Ask the team lead to close the team", `data-stop-warning="Codex seats get a stop signal. Text typed but not sent is lost."`, ">Resume team<", "Ready to close", "Closed", "Ready to reopen after a restart"} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("Team does not contain %q", want)
		}
	}
	if strings.Contains(page.String(), "ZgotmplZ") {
		t.Fatal("launch action payload was rejected by html/template")
	}
	for _, raw := range []string{"Action_required", "Would_close", "Already_closed", "Close Preview Unavailable"} {
		if strings.Contains(page.String(), raw) {
			t.Errorf("Team exposes raw state wording %q", raw)
		}
	}
	data.WriteToken = ""
	page.Reset()
	if err := writePage(&page, model, data, boardViews, loadPageTemplate()); err != nil {
		t.Fatal(err)
	}
	markup, _, _ := strings.Cut(page.String(), "<script")
	if strings.Contains(markup, "Ask the team lead to close") || strings.Contains(markup, "data-launch-start") {
		t.Fatal("read-only Team rendered owner action controls")
	}
}

func TestTeamAskRequiresOnePublishedLead(t *testing.T) {
	for _, test := range []struct {
		name, secondRole, want string
	}{
		{name: "one lead", secondRole: "coder", want: "leader"},
		{name: "two leads", secondRole: "lead"},
	} {
		t.Run(test.name, func(t *testing.T) {
			model := Model{
				Stations:       []Station{{Session: "live", Handle: "leader", Role: "lead"}, {Session: "live", Handle: "coder", Role: test.secondRole}},
				LaunchSessions: []SessionInfo{{Name: "live", Close: &LaunchCloseState{Outcome: "action_required", Generation: "g-live", Reason: "seat_live_or_unverified"}}},
			}
			page := sessionLaunchView{LeadHandle: publishedLeadHandles(model)["live"]}
			applyLaunchState(&page, model.LaunchSessions[0], model.Conversations)
			if page.LeadHandle != test.want || page.CloseAction.LeadHandle != test.want {
				t.Fatalf("Team lead handoff = %+v", page)
			}
		})
	}
}

func TestTeamLaunchActionsFollowPublishedEligibility(t *testing.T) {
	model := Model{
		Stations: []Station{{Session: "live", Handle: "leader", Role: "lead"}},
		LaunchSessions: []SessionInfo{
			{Name: "live", Close: &LaunchCloseState{Outcome: "action_required", Generation: "g-live", Reason: "seat_live_or_unverified"}},
			{Name: "vacant", Close: &LaunchCloseState{Outcome: "would_close", Generation: "g-vacant"}},
			{Name: "closed", Agents: []string{"lead", "coder", "user"}, Close: &LaunchCloseState{Outcome: "already_closed"}},
			{Name: "reboot", Close: &LaunchCloseState{Outcome: "action_required", Generation: "g-reboot"}, Reboot: &LaunchRebootState{Status: "eligible", Generation: "g-reboot"}},
			{Name: "missing", Agents: []string{"lead"}, Close: &LaunchCloseState{Outcome: "already_closed"}},
			{Name: "unknown", Close: &LaunchCloseState{Outcome: "unknown", Reason: "close_preview_unavailable"}},
		},
		Conversations: []Conversation{
			{Session: "closed", Handle: "lead", ID: "old-lead", Source: "launch", State: "ready"},
			{Session: "closed", Handle: "coder", ID: "old-coder", Source: "launch", State: "ready"},
		},
	}
	leads := publishedLeadHandles(model)
	byName := map[string]sessionLaunchView{}
	for _, launch := range model.LaunchSessions {
		page := sessionLaunchView{LeadHandle: leads[launch.Name]}
		applyLaunchState(&page, launch, model.Conversations)
		byName[launch.Name] = page
	}
	if live := byName["live"]; live.CloseAction == nil || live.CloseAction.Enabled || live.CloseAction.LeadHandle != "leader" || live.ResumeAction != nil {
		t.Fatalf("live action = %+v", live)
	}
	if vacant := byName["vacant"]; vacant.CloseAction == nil || !vacant.CloseAction.Enabled || vacant.CloseAction.Generation != "g-vacant" || vacant.ResumeAction != nil {
		t.Fatalf("vacant action = %+v", vacant)
	}
	if closed := byName["closed"]; closed.ResumeAction == nil || !closed.ResumeAction.Enabled || closed.ResumeAction.Generation != "" || closed.CloseAction != nil {
		t.Fatalf("closed action = %+v", closed)
	}
	if reboot := byName["reboot"]; reboot.ResumeAction == nil || !reboot.ResumeAction.Enabled || reboot.ResumeAction.Generation != "g-reboot" || reboot.LaunchState != "Ready to reopen after a restart" || reboot.CloseAction != nil {
		t.Fatalf("reboot action = %+v", reboot)
	}
	if closed := byName["closed"]; closed.LaunchState != "Closed" {
		t.Fatalf("closed state text = %q", closed.LaunchState)
	}
	if missing := byName["missing"]; missing.ResumeAction == nil || missing.ResumeAction.Enabled || missing.ResumeAction.Reason == "" {
		t.Fatalf("missing conversation action = %+v", missing)
	}
	if unknown := byName["unknown"]; unknown.CloseAction == nil || unknown.CloseAction.Enabled || unknown.CloseAction.Reason == "" {
		t.Fatalf("unknown action = %+v", unknown)
	}
}
