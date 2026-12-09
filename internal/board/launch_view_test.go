package board

import (
	"strings"
	"testing"
	"time"
)

func TestFloorRendersLaunchActionsAndKnownBlockReason(t *testing.T) {
	model := Model{
		Stations: []Station{{Session: "live", Handle: "leader", Role: "lead"}},
		LaunchSessions: []SessionInfo{
			{Name: "vacant", Close: &LaunchCloseState{Outcome: "would_close", Generation: "g-vacant"}},
			{Name: "live", Close: &LaunchCloseState{Outcome: "action_required", Generation: "g-live", Reason: "seat_live_or_unverified"}},
			{Name: "closed", Agents: []string{"lead"}, Close: &LaunchCloseState{Outcome: "already_closed"}},
		},
		Conversations: []Conversation{{Session: "closed", Handle: "lead", ID: "saved-conversation", Source: "launch", State: "ready"}},
	}
	data := buildPage(model, "")
	data.WriteToken = "owner-token"
	var page strings.Builder
	if err := writePage(&page, model, data, boardViews, loadPageTemplate()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"session-launch", `data-session="vacant"`, ">Close<", "Ask the lead to close", "waiting for the team to exit", ">Reopen<"} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("Floor does not contain %q", want)
		}
	}
	if strings.Contains(page.String(), "ZgotmplZ") {
		t.Fatal("launch action payload was rejected by html/template")
	}
	data.WriteToken = ""
	page.Reset()
	if err := writePage(&page, model, data, boardViews, loadPageTemplate()); err != nil {
		t.Fatal(err)
	}
	markup, _, _ := strings.Cut(page.String(), "<script")
	if strings.Contains(markup, "Ask the lead to close") || strings.Contains(markup, "data-launch-start") {
		t.Fatal("read-only Floor rendered owner action controls")
	}
}

func TestFloorLaunchActionsFollowPublishedEligibility(t *testing.T) {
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
	floor := buildFloorPage(model, time.Now())
	byName := map[string]pageFloorSession{}
	for _, session := range floor.Sessions {
		byName[session.Session] = session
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
	if reboot := byName["reboot"]; reboot.ResumeAction == nil || !reboot.ResumeAction.Enabled || reboot.ResumeAction.Generation != "g-reboot" {
		t.Fatalf("reboot action = %+v", reboot)
	}
	if missing := byName["missing"]; missing.ResumeAction == nil || missing.ResumeAction.Enabled || missing.ResumeAction.Reason == "" {
		t.Fatalf("missing conversation action = %+v", missing)
	}
	if unknown := byName["unknown"]; unknown.CloseAction == nil || unknown.CloseAction.Enabled || unknown.CloseAction.Reason == "" {
		t.Fatalf("unknown action = %+v", unknown)
	}
}
