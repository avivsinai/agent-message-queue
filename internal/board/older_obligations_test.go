package board

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// The default cutoff hid unresolved requests from every owner face. This
// fixture compares the same projection with the cutoff disabled: no second
// history scan, settlement, or live mail mutation is needed.
func TestOlderUnresolvedObligationsFoldWithoutBecomingCurrent(t *testing.T) {
	older := requestNow.Add(-60 * 24 * time.Hour)
	ownerOld := requestMessage("owner-old", "question", "old-owner", "lead", []string{reservedHuman}, "s1", older)
	ownerCurrent := requestMessage("owner-current", "question", "current-owner", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	liveOld := requestMessage("live-old", "todo", "old-live", "lead", []string{"worker"}, "s1", older)
	offOld := requestMessage("off-old", "todo", "old-off", "lead", []string{"retired-worker"}, "s2", older)
	unknownOld := requestMessage("unknown-old", "todo", "old-unknown", "lead", []string{"unknown-worker"}, "s3", older)
	s := requestSnapshot(ownerOld, ownerCurrent, liveOld, offOld, unknownOld)
	model := s.Project(DefaultConfig(), requestNow, "test")
	model.Stations = []Station{{Session: "s1", Handle: "worker", Wake: StationWake{Live: true}}, {Session: "s2", Handle: "retired-worker", State: StationOff}}
	model.PublishedAt = requestNow
	buildInbox(&model, s, nil, map[string]string{"s1": "/base/s1"}, map[string]bool{"lead": true}, DefaultConfig(), requestNow, 0, projectIdentityCache{})
	publicMessageReferences(&model)
	olderView := model.Inbox.Older
	if olderView == nil || olderView.Total != 4 || len(olderView.Owner) != 1 || olderView.Live != 1 || olderView.OffOrDormant != 1 || olderView.Unknown != 1 {
		t.Fatalf("older obligations = %+v", olderView)
	}
	olderKey := publicMessageKey(ownerOld.Key, testLabelKey)
	if olderView.Owner[0].ID != olderKey || olderView.Owner[0].messageKey != ownerOld.Key || len(olderView.Owner[0].Answer) == 0 {
		t.Fatalf("older owner answer = %+v", olderView.Owner)
	}
	if len(olderView.Agents) != 3 {
		t.Fatalf("agent groups = %+v", olderView.Agents)
	}
	byHandle := map[string]OlderAgent{}
	for _, agent := range olderView.Agents {
		byHandle[agent.Participant.Handle] = agent
	}
	if got := byHandle["worker"]; !got.Live || got.Participant.Session != "s1" || got.Participant.Project != "" {
		t.Fatalf("live participant = %+v", got)
	}
	if got := byHandle["retired-worker"]; got.Live || got.State != OlderSeatOffOrDormant || got.Participant.Session != "s2" || got.Participant.Project != "" {
		t.Fatalf("off participant = %+v", got)
	}
	if got := byHandle["unknown-worker"]; got.Live || got.State != OlderSeatUnknown || got.Participant.Session != "s3" || got.Participant.Project != "" {
		t.Fatalf("unknown participant = %+v", got)
	}
	if len(model.Asks) != 1 || model.Asks[0].Key != publicMessageKey(ownerCurrent.Key, testLabelKey) {
		t.Fatalf("current asks changed: %+v", model.Asks)
	}
	problems, err := Check(model, DefaultConfig(), requestNow)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		if strings.Contains(problem.Text, "old") {
			t.Fatalf("older obligation became a current alert: %+v", problem)
		}
	}

	// A closing answer removes the record on reprojection, rather than
	// leaving a stale actionable row in the folded group.
	plan, textAnswer, err := (AnswerRequest{Action: "answer", Item: olderKey, Text: "Proceed"}).Select(model.Inbox)
	if err != nil || textAnswer != "Proceed" || plan.Obligation.OpenerID != ownerOld.ID {
		t.Fatalf("older answer selection = %+v, %q, %v", plan, textAnswer, err)
	}
	answer := requestMessage("owner-answer", "answer", "old-owner", reservedHuman, []string{"lead"}, "s1", older.Add(time.Minute), "owner-old")
	settled := requestSnapshot(ownerOld, ownerCurrent, liveOld, offOld, unknownOld, answer).Project(DefaultConfig(), requestNow, "test")
	if settled.Inbox.Older == nil || settled.Inbox.Older.Total != 3 || len(settled.Inbox.Older.Owner) != 0 {
		t.Fatalf("settled older owner remained: %+v", settled.Inbox.Older)
	}
	if _, _, err := (AnswerRequest{Action: "answer", Item: ownerOld.Key, Text: "Proceed"}).Select(settled.Inbox); err == nil {
		t.Fatal("settled older question still accepted an answer")
	}

	allCfg := DefaultConfig()
	allCfg.ObligationMaxAge = "0"
	all := s.Project(allCfg, requestNow, "test")
	if len(all.Asks) != 2 || len(all.openWork) != 3 {
		t.Fatalf("zero-cutoff reference: asks=%d open work=%d", len(all.Asks), len(all.openWork))
	}
	if all.Inbox.Older != nil {
		t.Fatalf("disabled cutoff must not create older rows: %+v", all.Inbox.Older)
	}

	// Public JSON and both human faces expose the same folded evidence.
	raw, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), ownerOld.Key) {
		t.Fatal("older obligations published a raw owner message key")
	}
	for _, want := range []string{`"older_obligations"`, `"total":4`, `"handle":"retired-worker"`, `"session":"s2"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("public JSON missing %s", want)
		}
	}
	text, page := renderFaces(t, model)
	for _, face := range []string{text, page} {
		if !strings.Contains(face, "Open before the 14 d obligation window: 4") && !strings.Contains(face, "4 open before the 14 d obligation window") {
			t.Error("face does not name the older total and configured default window")
		}
		for _, want := range []string{ownerOld.Subject, "live agent seats", "off or dormant seats", "unknown seats", "unknown-worker", "off or dormant"} {
			if !strings.Contains(face, want) {
				t.Errorf("face missing %q", want)
			}
		}
	}
	if !strings.Contains(page, `<details class="item-details older-obligations">`) {
		t.Error("Web older-obligation group is not a closed disclosure")
	}
	data := buildPage(model, "")
	data.WriteToken = "live-token"
	var livePage strings.Builder
	if err := writePage(&livePage, model, data, boardViews, loadPageTemplate()); err != nil {
		t.Fatal(err)
	}
	_, olderArticle, ok := strings.Cut(livePage.String(), `<details class="item-details older-obligations">`)
	olderArticle, _, _ = strings.Cut(olderArticle, "</article>")
	if !ok || !strings.Contains(olderArticle, `data-question="`+olderKey+`"`) || !strings.Contains(olderArticle, `class="answer-controls answer-foot"`) {
		t.Fatalf("live older answer controls missing: %s", olderArticle)
	}
	if static := buildInboxPage(model.Inbox, requestNow); static.Older.Owner[0].WriteToken != "" {
		t.Fatalf("static page acquired write authority: %+v", static.Older.Owner[0])
	}
}

// Retained cross-project obligations may carry a newer retained-news
// timestamp than the local opener. Only the reducer's Expired fact selects
// the fold; a second opener-time predicate would omit this record.
func TestOlderObligationSeatRequiresExactLocalParticipant(t *testing.T) {
	local := Station{Handle: "worker", Session: "s1", Wake: StationWake{Live: true}}
	base := Station{Handle: "worker", Session: "", Wake: StationWake{Live: true}}
	cases := []struct {
		name  string
		owner thread.Participant
		want  OlderSeatState
	}{
		{name: "local exact", owner: thread.Participant{Session: "s1", Handle: "worker"}, want: OlderSeatLive},
		{name: "remote cannot inherit local", owner: thread.Participant{Project: "remote", Session: "s1", Handle: "worker"}, want: OlderSeatUnknown},
		{name: "base cannot inherit child", owner: thread.Participant{Handle: "worker"}, want: OlderSeatUnknown},
		{name: "child cannot inherit base", owner: thread.Participant{Session: "s1", Handle: "worker"}, want: OlderSeatUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stations := []Station{local}
			if tc.name == "child cannot inherit base" {
				stations = []Station{base}
			}
			if got := obligationSeatState(stations, Participant{Project: tc.owner.Project, Session: tc.owner.Session, Handle: tc.owner.Handle}); got != tc.want {
				t.Fatalf("state = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOlderObligationUsesExpiredFactWithoutOpenerCutoff(t *testing.T) {
	now := requestNow
	ob := &thread.Obligation{
		Owner:   thread.Participant{Project: "other", Session: "s4", Handle: "remote-worker"},
		Opener:  &thread.Entry{ID: "cross-project-old", Thread: "old-cross", RawTime: now},
		Expired: true,
	}
	ob.Last = &thread.Entry{ID: "cross-project-old", RawTime: now.Add(-15 * 24 * time.Hour)}
	model := Model{obligations: map[string][]*thread.Obligation{"/base#cross-project-old": {ob}}}
	fold := olderObligations(Snapshot{}, nil, &model, nil, nil, DefaultConfig(), projectIdentityCache{})
	if fold == nil || fold.Total != 1 || len(fold.Agents) != 1 || fold.Agents[0].Participant.Project != "other" {
		t.Fatalf("older cross-project fold = %+v", fold)
	}
}
