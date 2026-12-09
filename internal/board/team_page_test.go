package board

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTeamMaskTextPreservesProseAndHidesSecrets(t *testing.T) {
	hash := strings.Repeat("abcdef", 6) + "abcd"
	for _, test := range []struct {
		name, input, want string
	}{
		{name: "ordinary", input: "Implementation complete; Unicode café remains visible.", want: "Implementation complete; Unicode café remains visible."},
		{name: "hexadecimal", input: "Commit " + hash, want: "Commit abcdefabc…"},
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
		Session: "alpha", ID: "team--alpha", Name: "alpha", Repo: "demo-repo", Created: "2026-12-01T09:00:00Z",
		LeadSession: &teamAgentFace{Handle: "captain", Role: "lead", RoleLabel: "Team lead", State: "running", StateWord: "running", Glyph: "●"},
		Agents: []teamAgentFace{
			{Handle: "captain", Role: "lead", RoleLabel: "Team lead", Directory: "~/project", Model: "model-a", State: "running", StateWord: "running", Glyph: "●"},
			{Handle: "coder-1", Role: "coder", RoleLabel: "Coder", State: "unknown", StateWord: "unknown", Glyph: "?", Why: "No presence was recorded"},
		},
		Mission: quote, Conversation: conversation,
	}}}
	spec := ViewSpec{ID: "team", Title: "Team", nav: secondaryNav, page: func(_ *pageData, _ Model) any { return view }}
	inbox := ViewSpec{ID: "inbox", Title: "Inbox", nav: primaryNav, page: func(_ *pageData, model Model) any { return buildInboxPage(model.Inbox, model.GeneratedAt) }}
	data := buildPage(Model{}, "")
	var page bytes.Buffer
	if err := writePage(&page, Model{}, data, viewRegistry{inbox, spec}, pageTemplate); err != nil {
		t.Fatal(err)
	}
	out := page.String()
	position := -1
	for _, fragment := range []string{"id=\"team--alpha\"", "Repo demo-repo", "Team lead captain", "General lead hub", "open since 1 Dec 2026", "<h3>Mission</h3>", "Not in the team record.", "The first message from the lead,", "Mission from the lead", "<h3>Last report to the lead</h3>", "<h3>Agents</h3>", "aria-label=\"Conversation\""} {
		at := strings.Index(out, fragment)
		if at < position {
			t.Fatalf("%q is missing or out of order", fragment)
		}
		position = at
	}
	for _, expected := range []string{"<details class=\"team-more\">", "Show all", "Show less", "Long body &lt;script&gt;not markup&lt;/script&gt;", "Model model-a", "~/project", "Ready with receipts", "aria-label=\"Messages\" tabindex=\"0\" data-team-chat=\"team--alpha\""} {
		if !strings.Contains(out, expected) {
			t.Errorf("rendered Team lacks %q", expected)
		}
	}
	for _, forbidden := range []string{"<form", "<button", "Long body <script>"} {
		if strings.Contains(out, forbidden) {
			t.Errorf("read-only Team rendered %q", forbidden)
		}
	}
	bodyAt := strings.Index(out, "Long body &lt;script&gt;")
	moreAt := strings.Index(out, `<details class="team-more">`)
	if bodyAt < 0 || moreAt < 0 || bodyAt > moreAt || !strings.Contains(out, `class="team-text clamped"`) {
		t.Error("a closed long-message disclosure still contains the whole preview")
	}
	for _, raw := range []string{"question-waiting", "Is this run ready?", "question-answered", "Select a publish path", "Waits for you", "Answered"} {
		if !strings.Contains(out, raw) {
			t.Errorf("rendered owner question lacks %q", raw)
		}
	}
	if strings.Count(out, "<a href=\"#view-inbox\">Answer in the Inbox</a>") != 1 {
		t.Fatal("only the waiting question should link to Inbox")
	}
	var withoutInbox bytes.Buffer
	if err := writePage(&withoutInbox, Model{}, data, viewRegistry{spec}, pageTemplate); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(withoutInbox.String(), ">Answer in the Inbox</a>") {
		t.Fatal("question links to a view that is not shown")
	}
}

func TestTeamTextDistinguishesMissingAndUnreadableRecord(t *testing.T) {
	quote := &TeamQuote{Message: TeamChatMessage{From: "hub", To: []string{"captain"}, Created: "2026-12-08T11:00:00Z"}, Text: "First verified instruction"}
	page := TeamViewPage{Sessions: []TeamSessionPage{
		{ID: "team--alpha", Name: "alpha", RecordReadError: true, Mission: quote, Agents: []teamAgentFace{}, Conversation: TeamConversation{Messages: []TeamChatMessage{}, Threads: []TeamThread{}}},
		{ID: "team--base", Name: "base root", Agents: []teamAgentFace{}, Conversation: TeamConversation{Messages: []TeamChatMessage{}, Threads: []TeamThread{}}},
	}}
	var out strings.Builder
	writeTeam(&out, page)
	for _, fragment := range []string{"open since unavailable", "open since not recorded", "Mission: not in the team record", "The first message from the lead,", "First verified instruction", "The lead has sent the team lead no message yet.", "General lead not recorded", "Last report: none yet"} {
		if !strings.Contains(out.String(), fragment) {
			t.Errorf("text Team lacks %q", fragment)
		}
	}
	if strings.Count(out.String(), "Mission: not in the team record") != 2 {
		t.Fatalf("mission text:\n%s", out.String())
	}
}
