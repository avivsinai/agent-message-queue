package board

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestTeamMaskTextPreservesProseAndHidesSecrets(t *testing.T) {
	hash := strings.Repeat("abcdef", 6) + "abcd"
	for _, test := range []struct {
		name, input, want string
	}{
		{name: "ordinary", input: "Implementation complete; Unicode café remains visible.", want: "Implementation complete; Unicode café remains visible."},
		{name: "hexadecimal", input: "Commit " + hash, want: "Commit abcdefabc…"},
		{name: "ordinary hyphenated prose", input: "use disk-cleanup-tool and basic functionality", want: "use disk-cleanup-tool and basic functionality"},
		{name: "webhook host preserved", input: "https://hooks.slack.com/services/T000/B000/" + testenv.FakeToken("", 7), want: "https://hooks.slack.com/[hidden]"},
		{name: "bearer header", input: "Authorization: Bearer " + testenv.FakeToken("", 12), want: "[hidden]"},
		{name: "basic header", input: "Authorization: Basic " + testenv.FakeToken("", 12), want: "[hidden]"},
		{name: "curl bearer header", input: "curl -H 'Authorization: Bearer " + testenv.FakeToken("", 26) + "'", want: "curl -H '[hidden]"},
		{name: "short basic token", input: "basic " + testenv.FakeToken("", 15) + "=", want: "[hidden]"},
		{name: "short bearer token", input: "bearer " + testenv.FakeToken("", 16), want: "[hidden]"},
		{name: "capitalized bearer word", input: "Bearer Authentication", want: "[hidden]"},
		{name: "embedded access key", input: "key_" + testenv.FakeToken("AKIA", 16), want: "key_[hidden]"},
		{name: "access key in base64-like text", input: "prefix_" + testenv.FakeToken("AKIA", 16) + "_suffix", want: "prefix_[hidden]_suffix"},
		{name: "overlong access key", input: testenv.FakeToken("AKIA", 17), want: "[hidden]A"},
		{name: "credential", input: `token="fixture-value"`, want: "[hidden]"},
		{name: "web token", input: "prefix eyJabcdefghij.qrstuv.wxyz", want: "prefix [hidden]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := teamMaskText(test.input); got != test.want {
				t.Fatalf("masked text = %q, want %q", got, test.want)
			}
		})
	}
}

func TestTeamClipRunesPreservesUTF8AndWordBoundaries(t *testing.T) {
	for _, test := range []struct {
		input   string
		limit   int
		want    string
		wantCut bool
	}{
		{input: "one two three", limit: 5, want: "one", wantCut: true},
		{input: "ééé", limit: 2, want: "éé", wantCut: true},
		{input: "éé", limit: 2, want: "éé", wantCut: false},
	} {
		got, cut := teamClipRunes(test.input, test.limit)
		if got != test.want || cut != test.wantCut || !utf8.ValidString(got) {
			t.Errorf("clip(%q, %d) = %q, %v; want %q, %v", test.input, test.limit, got, cut, test.want, test.wantCut)
		}
	}
}

func TestTeamQuoteTextUsesSubjectOrFirst160Runes(t *testing.T) {
	if got := teamQuoteText(TeamChatMessage{Subject: "Start here", Body: "Other text"}); got != "Start here" {
		t.Fatalf("subject quote = %q", got)
	}
	if got := teamQuoteText(TeamChatMessage{Body: strings.Repeat("é", 161)}); got != strings.Repeat("é", 160) {
		t.Fatalf("160-character body quote has %d runes", utf8.RuneCountInString(got))
	}
}

func TestTeamIdleSeatUsesSolidGlyph(t *testing.T) {
	faces := teamAgentFaces([]TeamSeat{{State: StationQuiet}}, time.Now(), time.Hour)
	if len(faces) != 1 || faces[0].Glyph != "●" || faces[0].StateWord != "idle" {
		t.Fatalf("idle Team seat = %+v", faces)
	}
}

func TestTeamAgentFacesExpireStaleActivity(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	activity := func(observed time.Time) *presence.HookActivity {
		return &presence.HookActivity{State: "running", ObservedAt: observed.Format(time.RFC3339Nano)}
	}
	for _, harness := range []string{"claude", "codex", "pi", "agy"} {
		faces := teamAgentFaces([]TeamSeat{
			{Handle: "fresh", Harness: harness, Activity: activity(now.Add(-time.Minute))},
			{Handle: "stale", Harness: harness, Activity: activity(now.Add(-2 * time.Hour))},
		}, now, 30*time.Minute)
		if len(faces) != 2 || faces[0].Activity == nil || faces[1].Activity != nil {
			t.Fatalf("%s: activity freshness differs across Team projection: %+v", harness, faces)
		}
	}
}

func TestTeamPageUsesReferenceSectionsAndReadOnlyDisclosures(t *testing.T) {
	mission := TeamChatMessage{ID: "start-1", Subject: "Mission from the lead", From: "hub", FromRole: "coordinator", To: []string{"captain"}, Created: "2026-12-08T11:00:00Z"}
	report := TeamChatMessage{ID: "report-1", From: "captain", FromRole: "lead", To: []string{"hub"}, Created: "2026-12-08T19:00:00Z"}
	long := TeamChatMessage{ID: "long-1", From: "coder-1", FromRole: "coder", To: []string{"captain"}, Created: "2026-12-08T19:01:00Z", Body: "Long body <script>not markup</script>\n" + strings.Repeat("coding update\n", 10), Badge: "C" + "1", BadgeClass: "coder"}
	quote := &TeamQuote{Message: mission, Text: mission.Subject}
	question := TeamOwnerQuestion{ID: "question-waiting", Title: "Is this run ready?", By: "coder-1", State: "open", StateLabel: "Waits for you", Waiting: true, Created: "2026-12-08T11:30:00Z"}
	answered := TeamOwnerQuestion{ID: "question-answered", Title: "Select a publish path", By: "captain", State: "answered", StateLabel: "Answered", Created: "2026-12-08T12:00:00Z"}
	conversation := TeamConversation{Messages: []TeamChatMessage{mission, long}, Threads: []TeamThread{}, Questions: []TeamOwnerQuestion{question, answered}, Lead: "captain", LeadStatus: "recorded", LeadCount: 1, Coordinator: "hub", CoordinatorStatus: "recorded", CoordinatorCount: 1, Mission: quote, LastReport: &TeamQuote{Message: report, Text: "Ready with receipts"}}
	conversation.events = []TeamTimelineEntry{{Message: &mission}, {Question: &question}, {Question: &answered}, {Message: &long}}
	view := TeamViewPage{Sessions: []TeamSessionPage{{
		Session: "alpha", ID: "team/alpha", Name: "alpha", Repo: "demo-repo", Created: "2026-12-01T09:00:00Z",
		OwnerSendSession: "alpha", OwnerSendHandle: "captain",
		LeadSession: &teamAgentFace{Handle: "captain", Role: "lead", RoleLabel: "Team lead", State: "running", StateWord: "running", Glyph: "●"},
		Agents: []teamAgentFace{
			{Handle: "captain", Role: "lead", RoleLabel: "Team lead", Directory: "~/project", Model: "model-a", State: "running", StateWord: "running", Glyph: "●"},
			{Handle: "coder-1", Role: "coder", RoleLabel: "Coder", Model: "provider/model-a", State: "unknown", StateWord: "unknown", Glyph: "?", Why: "No presence was recorded", Waiting: []TeamOwnerQuestion{question}},
		},
		Mission: quote, Conversation: conversation,
		sessionLaunchView: sessionLaunchView{LaunchState: "Ready to reopen after a restart", ResumeAction: &pageSessionAction{Session: "alpha", Generation: "restart-1", Enabled: true}},
	}, {
		Session: "beta", ID: "team/beta", Name: "beta", Closed: true,
		Conversation:      TeamConversation{Messages: []TeamChatMessage{}, Threads: []TeamThread{}, Questions: []TeamOwnerQuestion{}},
		sessionLaunchView: sessionLaunchView{CloseOutcome: "already_closed", LaunchState: "Closed", ResumeAction: &pageSessionAction{Session: "beta", Enabled: true}},
	}}}
	spec := ViewSpec{ID: "team", Title: "Teams", route: "teams", nav: primaryNav, page: func(_ *pageData, _ Model) any { return view }}
	inbox := ViewSpec{ID: "inbox", Title: "Inbox", nav: primaryNav, page: func(_ *pageData, model Model) any { return buildInboxPage(model.Inbox, model.GeneratedAt) }}
	data := buildPage(Model{}, "")
	var page bytes.Buffer
	if err := writePage(&page, Model{}, data, viewRegistry{inbox, spec}, pageTemplate()); err != nil {
		t.Fatal(err)
	}
	out := page.String()
	if count := strings.Count(out, `<span class="team-index-state">Closed</span>`); count != 1 {
		t.Fatalf("Closed index markers = %d, want only the closed team", count)
	}
	for _, expected := range []string{`<h1 id="heading-teams" data-team-title>alpha</h1>`, `<nav class="team-index" aria-label="Teams">`, `href="#team%2falpha" data-view-link="teams"`, `href="#team%2fbeta" data-view-link="teams"`, `<span class="team-index-state">Closed</span>`, `id="team/beta" data-team-name="beta" data-team-session="beta">`, `<h2 class="team-session-heading">beta <span class="station-word station-unknown"`} {
		if !strings.Contains(out, expected) {
			t.Errorf("selected Team page lacks %q", expected)
		}
	}
	position := -1
	for _, fragment := range []string{"id=\"team/alpha\"", "Repo demo-repo", "team lead captain", "open since Dec 1, 2026", "<h2>Mission</h2>", "Not in the team record.", "The first message from the lead,", "Mission from the lead", "<h2>Last report to the lead</h2>", "<h2>Agents</h2>", "aria-label=\"Conversation\""} {
		at := strings.Index(out, fragment)
		if at < position {
			t.Fatalf("%q is missing or out of order", fragment)
		}
		position = at
	}
	for _, expected := range []string{"<details class=\"team-more\">", "Show all", "Show less", "Long body &lt;script&gt;not markup&lt;/script&gt;", "Coder · model-a (provider/model-a)", "waits for you", "Ready with receipts", "aria-label=\"Messages\" tabindex=\"0\" data-team-chat=\"team/alpha\""} {
		if !strings.Contains(out, expected) {
			t.Errorf("rendered Team lacks %q", expected)
		}
	}
	for _, forbidden := range []string{"<form", "Long body <script>", "~/project", "Activity running", "General lead", "No report among the displayed messages.", "/team#", `data-nav-hook="teams"`, `data-team-session="beta" hidden`} {
		if strings.Contains(out, forbidden) {
			t.Errorf("read-only Team rendered %q", forbidden)
		}
	}
	markup := withoutEmbeddedAssets(out)
	for _, action := range []string{"data-owner-send-form", "data-launch-start", "data-coder-remove"} {
		if strings.Contains(markup, action) {
			t.Errorf("read-only Team rendered owner action %q", action)
		}
	}
	bodyAt := strings.Index(out, "Long body &lt;script&gt;")
	moreAt := strings.Index(out, `<details class="team-more">`)
	if bodyAt < 0 || moreAt < 0 || bodyAt > moreAt || !strings.Contains(out, `class="team-text clamped"`) {
		t.Error("a closed long-message disclosure still contains the whole preview")
	}
	for _, raw := range []string{"question-waiting", "Is this run ready?", "question-answered", "Select a publish path", "Waits for you", "Answered", "waits for you"} {
		if !strings.Contains(out, raw) {
			t.Errorf("rendered owner question lacks %q", raw)
		}
	}
	if strings.Count(out, "<a href=\"#inbox\">Answer in the Inbox</a>") != 1 {
		t.Fatal("only the waiting question should link to Inbox")
	}
	var withoutInbox bytes.Buffer
	if err := writePage(&withoutInbox, Model{}, data, viewRegistry{spec}, pageTemplate()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(withoutInbox.String(), ">Answer in the Inbox</a>") {
		t.Fatal("question links to a view that is not shown")
	}
	var authorized strings.Builder
	if err := writeLiveHTML(&authorized, Model{TeamPage: view}, "fixture-write-authority", ""); err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{`<section class="team-compose owner-send" aria-label="Message alpha">`, `data-owner-send-form data-session="alpha" data-handle="captain"`, `rows="1"`, `placeholder="Message alpha. The lead records it, then passes it on."`, `<span class="team-pill">To: lead</span><input type="hidden" data-owner-send-kind value="todo">`, `class="btn small primary composer-send" type="submit">Send</button>`} {
		if !strings.Contains(authorized.String(), wanted) {
			t.Errorf("authorized Team composer lacks %q", wanted)
		}
	}
	formStart := strings.Index(authorized.String(), `<form class="composer" data-owner-send-form`)
	if formStart < 0 {
		t.Fatal("live Team has no message composer")
	}
	form := authorized.String()[formStart:]
	form = form[:strings.Index(form, "</form>")]
	if strings.Contains(form, "<select") || strings.Contains(authorized.String(), `class="team-compose-heading"`) {
		t.Error("Team exposed a heading outside the card or a message-kind selector")
	}
	if strings.Count(authorized.String(), `<form class="composer" data-owner-send-form`) != 1 || strings.Contains(authorized.String(), "<summary>Message") || strings.Contains(authorized.String(), "Add a coder") || strings.Contains(authorized.String(), "Close team") {
		t.Error("Team rendered an owner action outside its assigned scope")
	}
}

func TestTeamConversationUsesReferenceEmptyText(t *testing.T) {
	model := Model{TeamPage: TeamViewPage{Sessions: []TeamSessionPage{{ID: "team/alpha", Name: "alpha", Conversation: TeamConversation{Messages: []TeamChatMessage{}, Threads: []TeamThread{}, Questions: []TeamOwnerQuestion{}}}}}}
	var out strings.Builder
	if err := WriteHTML(&out, model, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "No messages yet for this team.") {
		t.Error("the reference empty conversation text is missing")
	}
	for _, unwanted := range []string{"No direct messages recorded for these declared team connections.", "No declared seats."} {
		if strings.Contains(out.String(), unwanted) {
			t.Errorf("obsolete conversation text %q remains", unwanted)
		}
	}
}

func TestTeamTextOmitsMissingRecordFacts(t *testing.T) {
	quote := &TeamQuote{Message: TeamChatMessage{From: "hub", To: []string{"captain"}, Created: "2026-12-08T11:00:00Z"}, Text: "First verified instruction"}
	page := TeamViewPage{Sessions: []TeamSessionPage{
		{ID: "team/alpha", Name: "alpha", RecordReadError: true, Mission: quote, Agents: []teamAgentFace{}, Conversation: TeamConversation{Messages: []TeamChatMessage{}, Threads: []TeamThread{}}},
		{ID: "team/base", Name: "base root", Agents: []teamAgentFace{}, Conversation: TeamConversation{Messages: []TeamChatMessage{}, Threads: []TeamThread{{ID: "p2p/hub__captain", Between: []string{"hub", "captain"}}}}},
	}}
	var out strings.Builder
	writeTeam(&out, page)
	for _, fragment := range []string{"no team lead declared", "No messages yet for this team.", "Mission: not in the team record", "The first message from the lead,", "First verified instruction", "The lead has sent the team lead no message yet.", "Last report: none yet"} {
		if !strings.Contains(out.String(), fragment) {
			t.Errorf("text Team lacks %q", fragment)
		}
	}
	if strings.Count(out.String(), "Mission: not in the team record") != 2 {
		t.Fatalf("mission text:\n%s", out.String())
	}
	for _, absent := range []string{"open since unavailable", "open since not recorded", "General lead", "/team#"} {
		if strings.Contains(out.String(), absent) {
			t.Errorf("unsupported record fact %q is printed", absent)
		}
	}
}
