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

func TestTeamPageUsesReferenceSectionsAndReadOnlyDisclosures(t *testing.T) {
	report := TeamChatMessage{ID: "report-1", From: "captain", FromRole: "lead", To: []string{"hub"}, Created: "2026-12-08T19:00:00Z"}
	long := TeamChatMessage{ID: "long-1", From: "coder-1", FromRole: "coder", To: []string{"captain"}, Created: "2026-12-08T19:01:00Z", Body: "Long body <script>not markup</script>\n" + strings.Repeat("coding update\n", 10), Badge: "C" + "1", BadgeClass: "coder"}
	view := TeamViewPage{Sessions: []TeamSessionPage{{
		Session: "alpha", ID: "team--alpha", Name: "alpha", RepoKey: "demo-repo", Created: "2026-12-01T09:00:00Z",
		LeadSession: &teamAgentFace{Handle: "captain", Role: "lead", RoleLabel: "Team lead", State: "running", StateWord: "running", Glyph: "●"},
		Agents: []teamAgentFace{
			{Handle: "captain", Role: "lead", RoleLabel: "Team lead", Directory: "~/project", Model: "model-a", State: "running", StateWord: "running", Glyph: "●"},
			{Handle: "coder-1", Role: "coder", RoleLabel: "Coder", State: "unknown", StateWord: "unknown", Glyph: "?", Why: "No presence was recorded"},
		},
		Mission:      TeamMission{Text: "Deliver verified handoffs.", UpdatedAt: "2026-12-08T18:00:00Z"},
		Conversation: TeamConversation{Messages: []TeamChatMessage{long}, Threads: []TeamThread{}, Lead: "captain", LeadStatus: "recorded", LeadCount: 1, Coordinator: "hub", CoordinatorStatus: "recorded", CoordinatorCount: 1, LastReport: &TeamQuote{Message: report, Text: "Ready with receipts"}},
	}}}
	spec := ViewSpec{ID: "team", Title: "Team", nav: secondaryNav, page: func(_ *pageData, _ Model) any { return view }}
	data := buildPage(Model{}, "")
	var page bytes.Buffer
	if err := writePage(&page, Model{}, data, viewRegistry{spec}, pageTemplate); err != nil {
		t.Fatal(err)
	}
	out := page.String()
	position := -1
	for _, fragment := range []string{"id=\"team--alpha\"", "Repo demo-repo", "Team lead captain", "General lead hub", "open since 1 Dec 2026", "<h3>Mission</h3>", "<h3>Last report to the lead</h3>", "<h3>Agents</h3>", "aria-label=\"Conversation\""} {
		at := strings.Index(out, fragment)
		if at < position {
			t.Fatalf("%q is missing or out of order", fragment)
		}
		position = at
	}
	for _, expected := range []string{"<details class=\"team-more\">", "Show all", "Show less", "General lead hub", "Long body &lt;script&gt;not markup&lt;/script&gt;", "Model model-a", "~/project", "Ready with receipts", "aria-label=\"Messages\" tabindex=\"0\" data-team-chat=\"team--alpha\""} {
		if !strings.Contains(out, expected) {
			t.Errorf("rendered Team lacks %q", expected)
		}
	}
	for _, forbidden := range []string{"<form", "<button", "Long body <script>"} {
		if strings.Contains(out, forbidden) {
			t.Errorf("read-only Team rendered %q", forbidden)
		}
	}
}

func TestTeamPageDistinguishesMissingAndUnreadableMission(t *testing.T) {
	page := TeamViewPage{Sessions: []TeamSessionPage{
		{ID: "team--alpha", Name: "alpha", Mission: TeamMission{ReadError: true}, Agents: []teamAgentFace{}, Conversation: TeamConversation{Messages: []TeamChatMessage{}, Threads: []TeamThread{}}},
		{ID: "team--base", Name: "base root", Agents: []teamAgentFace{}, Conversation: TeamConversation{Messages: []TeamChatMessage{}, Threads: []TeamThread{}}},
	}}
	var out strings.Builder
	writeTeam(&out, page)
	for _, fragment := range []string{"Mission: unreadable; not in the team record", "General lead not recorded", "Last report: none yet"} {
		if !strings.Contains(out.String(), fragment) {
			t.Errorf("text Team lacks %q", fragment)
		}
	}
	if strings.Count(out.String(), "Mission: not in the team record") != 1 {
		t.Fatalf("mission text:\n%s", out.String())
	}
}
