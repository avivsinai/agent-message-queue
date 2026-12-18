package board

import (
	"bytes"
	"encoding/json"
	"fmt"
	stdhtml "html"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

// codersFixture has the same fields as a populated board snapshot: declared
// roles and launch aliases, exact activity, real usage events and directed
// mail. Every path and value is synthetic.
func codersFixture(t *testing.T) (Model, map[string]Message) {
	t.Helper()
	location := time.FixedZone("fixture", -5*60*60)
	now := time.Date(2026, 12, 9, 9, 30, 0, 0, location)
	home := t.TempDir()
	mapping := usage.Mapping{}
	reportSpec := []struct {
		id      string
		model   string
		in, out int64
		age     time.Duration
		session string
		handle  string
	}{
		{"aaaaaaaa-0000-4000-8000-000000000001", "model-fast-1", 2_000_000, 1_000_000, 20 * time.Minute, "alpha", "coder-one"},
		{"bbbbbbbb-0000-4000-8000-000000000002", "model-alt-1", 1_000_000, 0, 48 * time.Hour, "alpha", "coder-one"},
		{"cccccccc-0000-4000-8000-000000000003", "model-unlisted-1", 512, 256, 15 * time.Minute, "alpha", "coder-two"},
		{"dddddddd-0000-4000-8000-000000000004", "model-alt-1", 1_000_000, 0, 10 * time.Minute, "beta", "coder-three"},
		{"eeeeeeee-0000-4000-8000-000000000005", "model-alt-1", 0, 1_000_000, 5 * time.Minute, "alpha", "coder-four"},
	}
	dir := filepath.Join(home, "projects", "-work-demo")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, spec := range reportSpec {
		line := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"sessionId":%q,"cwd":"/work/demo","version":"2.1.300","message":{"id":"event","model":%q,"usage":{"input_tokens":%d,"cache_creation_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"cache_read_input_tokens":0,"output_tokens":%d}}}`,
			now.Add(-spec.age).Format(time.RFC3339), spec.id, spec.model, spec.in, spec.out)
		if err := os.WriteFile(filepath.Join(dir, spec.id+".jsonl"), []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mapping[usage.SessionRef{Harness: usage.Claude, ID: spec.id}] = usage.RosterKey{Session: spec.session, Handle: spec.handle}
	}
	prices := usage.Prices{Models: []usage.Price{
		{Match: "model-fast", Rates: usage.Rates{Input: 1, Output: 2}},
		{Match: "model-alt", Rates: usage.Rates{Input: 1, Output: 2}},
	}}
	report := usage.Read(usage.Config{Homes: map[string][]string{usage.Claude: {home}}, Prices: prices}, now, []string{"/work/demo"}, mapping)
	if len(report.Accounts) != 1 {
		t.Fatalf("fixture accounts = %d, want 1", len(report.Accounts))
	}
	report.Accounts[0].Key = "fixture-account"
	report.Accounts[0].CoveragePartial = true
	for i := range report.Accounts[0].Sessions {
		report.Accounts[0].Sessions[i].FilePath = "/fixture/transcript.jsonl"
	}
	roster := []RosterSession{
		{Session: "alpha", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "lead-alpha", Role: "lead", Model: "unused-model"}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "coder-one", Role: "coder", Model: "fast"}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "coder-two", Role: "coder", Model: "fast"}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "coder-five", Role: "reviewer", Model: "fast"}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "coder-six", Role: "reviewer", Model: "fast"}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "coder-seven"}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "coordinator-alpha", Role: "coordinator", Model: "fast"}},
		}, Quiet: []RosterAgent{{RosterEntry: RosterEntry{Session: "alpha", Handle: "coder-four", Role: "coder", Model: "slow"}}}},
		{Session: "beta", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "beta", Handle: "coder-three", Role: "coder", Model: "slow"}},
			{RosterEntry: RosterEntry{Session: "beta", Handle: "lead-beta", Role: "lead", Model: "slow"}},
		}},
	}
	activity := func(state string) *presence.HookActivity {
		return &presence.HookActivity{State: state, ObservedAt: now.Format(time.RFC3339)}
	}
	stations := []Station{
		{Session: "alpha", Handle: "coder-one", State: StationWorking, StateWhy: "usage observed", HookActivity: activity("running")},
		{Session: "alpha", Handle: "coder-two", State: StationWorking, StateWhy: "usage observed", HookActivity: activity("idle")},
		{Session: "alpha", Handle: "coder-five", State: StationWorking, StateWhy: "usage observed"},
		{Session: "alpha", Handle: "coder-six", State: StationUnknown, StateWhy: "inbox not counted", HookActivity: activity("running")},
		{Session: "alpha", Handle: "coder-seven", State: StationWorking, StateWhy: "live presence observed"},
		{Session: "alpha", Handle: "coder-four", State: StationOff, StateWhy: "no live wake", HookActivity: activity("running")},
		{Session: "beta", Handle: "coder-three", State: StationWorking, StateWhy: "usage observed", HookActivity: activity("finished")},
	}
	model := WithUsage(Model{
		Dir: "/work/demo", Project: "fixture-project", Version: "fixture", GeneratedAt: now, PublishedAt: now, ConfirmedAt: now, Generation: 1,
		Roster: roster, Stations: stations, Sources: []SourceView{{Name: "amq", Status: StatusOK, ObservedAt: now}},
		Asks: []Ask{{Human: true, Kind: "question", From: Participant{Session: "alpha", Handle: "coder-two"}}},
	}, report, mapping)
	message := func(session, coder, lead, subject string, at time.Time) Message {
		return Message{Session: session, From: coder, To: []string{lead}, Thread: coderMessageThread(coder, lead), Subject: subject, Created: at.Format(time.RFC3339Nano), Body: "private fixture body"}
	}
	messages := []Message{
		message("alpha", "coder-one", "lead-alpha", "Review <ready> & deploy", now.Add(-20*time.Minute)),
		message("alpha", "coder-two", "lead-alpha", "Waiting for an answer", now.Add(-15*time.Minute)),
		message("alpha", "coder-four", "lead-alpha", "Work resumed", now.Add(-5*time.Minute)),
		message("beta", "coder-three", "lead-beta", "Deployment complete", now.Add(-48*time.Hour)),
		message("beta", "coder-one", "lead-beta", "Another session must not leak", now),
	}
	out := map[string]Message{}
	for i, msg := range messages {
		out[fmt.Sprintf("message-%d", i)] = msg
	}
	return model, out
}

func TestCodersExpireStaleActivity(t *testing.T) {
	for _, harness := range []string{"claude", "codex", "pi", "agy"} {
		model, messages := codersFixture(t)
		model.Roster[0].Agents[1].Harness = harness
		model.Stations[0].HookActivity.ObservedAt = model.GeneratedAt.Add(-FreshnessWindow(model.Config) - time.Minute).Format(time.RFC3339Nano)
		view := readCoders(model, readTeam(model.Roster, model.Stations, model.Usage), messages)
		if len(view.Rows) == 0 {
			t.Fatalf("%s: no coder rows", harness)
		}
		row := view.Rows[0]
		if row.Handle != "coder-one" || row.State != "on" || row.StateClass != "on" || row.Activity != nil {
			t.Fatalf("%s: stale running stayed current: %+v", harness, row)
		}
	}
}

func TestCodersUseDeclaredAliasesAndActualPerSeatModels(t *testing.T) {
	model, messages := codersFixture(t)
	model.Roster[0].Agents = append(model.Roster[0].Agents,
		RosterAgent{RosterEntry: RosterEntry{Session: "alpha", Handle: "alpha-consultant-1", Role: "consultant", Model: "consultant-only"}},
		RosterAgent{RosterEntry: RosterEntry{Session: "alpha", Handle: "alpha-roleless-1", Model: "roleless-only"}},
	)
	model.Stations = append(model.Stations, Station{Session: "alpha", Handle: "alpha-roleless-1", State: StationUnknown})
	view := readCoders(model, readTeam(model.Roster, model.Stations, model.Usage), messages)
	sentAt := model.GeneratedAt.Add(-20 * time.Minute).In(time.Local).Format("15:04")
	if len(view.Rows) != 8 || len(view.Models) != 4 {
		t.Fatalf("view has %d rows and %d models, want 8 and 4", len(view.Rows), len(view.Models))
	}
	handles := make([]string, len(view.Rows))
	states := make([]string, len(view.Rows))
	for i, row := range view.Rows {
		handles[i], states[i] = row.Handle, row.State
	}
	if !slices.Equal(handles, []string{"coder-one", "coder-two", "coder-five", "coder-six", "coder-seven", "alpha-roleless-1", "coder-four", "coder-three"}) {
		t.Fatalf("declared coder roles = %v", handles)
	}
	if !slices.Equal(states, []string{"running", "waits for you", "on", "unknown", "unknown", "unknown", "off", "on"}) {
		t.Fatalf("states = %v", states)
	}
	row := view.Rows[0]
	if row.Handle != "coder-one" || row.ModelAlias != "fast" || !slices.Equal(row.ModelIDs, []string{"model-alt-1", "model-fast-1"}) {
		t.Fatalf("reported models = %+v", row)
	}
	if row.State != "running" || row.LastAt != sentAt || row.TeamLead != "lead-alpha" || row.TeamHref != "" {
		t.Fatalf("activity or last report = %+v", row)
	}
	if !slices.Equal(row.ModelChoices, []string{"fast", "slow", "unused-model"}) || !row.CanChangeModel() {
		t.Fatalf("consultant changed coder model controls = %+v", row)
	}
	fast, slow, unused := view.Models[1], view.Models[3], view.Models[0]
	if roleless := view.Models[2]; roleless.Alias != "roleless-only" || roleless.Used != 1 {
		t.Fatalf("roleless alias left the model table: %+v", roleless)
	}
	if fast.Alias != "fast" || fast.Used != 4 || fast.Cost5h == nil || *fast.Cost5h != 4 || fast.Cost7d == nil || *fast.Cost7d != 5 || fast.Unpriced5h != 768 || fast.Unpriced7d != 768 || !fast.Partial5h || !fast.Partial7d {
		t.Fatalf("fast aggregate = %+v", fast)
	}
	if slow.Used != 2 || slow.Cost5h == nil || *slow.Cost5h != 3 || slow.Cost7d == nil || *slow.Cost7d != 3 {
		t.Fatalf("same alias across teams was not summed: %+v", slow)
	}
	if unused.Alias != "unused-model" || unused.Used != 0 || unused.Cost5h != nil || unused.Cost7d != nil || unused.ModelIDs == nil {
		t.Fatalf("unused model invented a price or id: %+v", unused)
	}
}

func TestCodersFacesShareFactsWithoutBodies(t *testing.T) {
	model, messages := codersFixture(t)
	snapshot := Snapshot{Messages: messages}
	spec, err := SelectView(t.Context(), "coders", snapshot, &model, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := snapshot.FillModel(t.Context(), &model, false); err != nil {
		t.Fatal(err)
	}
	fields, err := json.Marshal(spec.JSONFields(model))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(fields, []byte("private fixture body")) || bytes.Contains(fields, []byte("last_href")) || !bytes.Contains(fields, []byte(`"team_href":"#team/alpha"`)) {
		t.Fatalf("JSON lost its facts or exposed extra data: %s", fields)
	}
	var body struct {
		Models []CoderModel `json:"models"`
	}
	if err := json.Unmarshal(fields, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Models) != 3 || body.Models[1].Cost5h == nil || *body.Models[1].Cost5h != 4 || body.Models[1].Unpriced5h != 768 || !body.Models[1].Partial5h {
		t.Errorf("JSON lost cost coverage: %+v", body.Models)
	}
	sentAt := model.GeneratedAt.Add(-20 * time.Minute).In(time.Local).Format("15:04")
	olderSentAt := model.GeneratedAt.Add(-48 * time.Hour).In(time.Local).Format("Jan 2, 15:04")
	var text bytes.Buffer
	if err := spec.WriteText(&text, model); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Coder | Model | Team | State | Last message to its team lead",
		// This fixture has no native observation, so the requested label is intentional.
		"fast requested · not yet reported / model-alt-1, model-fast-1",
		"Review <ready> & deploy / " + sentAt,
		"Deployment complete / " + olderSentAt,
		"fast | model-alt-1, model-fast-1, model-unlisted-1 | $4.00+ | $5.00+ | 4 coders",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, text.String())
		}
	}
	if strings.Contains(text.String(), "private fixture body") {
		t.Error("text exposed a message body")
	}
	if strings.Contains(text.String(), "Change model") {
		t.Error("read-only text offered an inactive action")
	}
	// This shared-page fixture needs the declared Team target for its checks.
	model.TeamPage = TeamViewPage{Sessions: []TeamSessionPage{{Session: "alpha", ID: teamSessionID("alpha"), Name: "alpha"}}}
	var html bytes.Buffer
	if err := WriteLiveHTML(&html, model); err != nil {
		t.Fatal(err)
	}
	page := html.String()
	start, end := strings.Index(page, `id="view-coders"`), strings.Index(page, `id="view-floor"`)
	if start < 0 || end <= start {
		t.Fatal("registered coders view is absent")
	}
	section := page[start:end]
	if strings.Count(section, `<th scope="col">`) != 5 || strings.Count(section, `>Change model</button>`) != 0 {
		t.Errorf("the five-column table or static control hiding was lost")
	}
	if !strings.Contains(page, `id="team/alpha"`) {
		t.Error("the team link has no existing Team target")
	}
	last := strings.Index(section, `<span class="coders-last">`)
	if last < 0 {
		t.Fatal("last-message subject is missing")
	}
	next := strings.Index(section[last:], "\n") + last
	if strings.Contains(section[last:next], "<a ") {
		t.Errorf("last-message subject is a link: %s", section[last:next])
	}
	for _, want := range []string{
		"waits for you", ">on</span>", ">unknown</span>", "none yet",
		`href="#team/alpha"`,
		"<h2 id=\"coders-models-heading\">Models</h2>",
	} {
		if !strings.Contains(stdhtml.UnescapeString(section), want) {
			t.Errorf("HTML lacks %q", want)
		}
	}
	for _, forbidden := range []string{"private fixture body", "<form", "onclick="} {
		if strings.Contains(section, forbidden) {
			t.Errorf("HTML contains %q", forbidden)
		}
	}
	if strings.Contains(section, "$0.00") {
		t.Error("missing price was changed to $0.00")
	}
	empty, err := json.Marshal(coderFields(nil, nil))
	if err != nil || string(empty) != `{"coders":[],"models":[]}` {
		t.Errorf("empty face = %s, err = %v", empty, err)
	}
}

func TestCodersUseConfiguredPageAnchors(t *testing.T) {
	for _, test := range []struct {
		name  string
		pages []string
		want  string
	}{
		{"Team visible", []string{"coders", "team"}, "#team/alpha"},
		{"Floor visible without Team", []string{"coders", "floor"}, "#floor-alpha"},
		{"No target visible", []string{"coders"}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			m, messages := codersFixture(t)
			m.Config.Pages = test.pages
			if err := (Snapshot{Messages: messages}).FillModel(t.Context(), &m, false); err != nil {
				t.Fatal(err)
			}
			if m.Coders.Rows[0].TeamHref != test.want {
				t.Fatalf("link = %q, want %q", m.Coders.Rows[0].TeamHref, test.want)
			}
			var page bytes.Buffer
			if err := WriteLiveHTML(&page, m); err != nil {
				t.Fatal(err)
			}
			if test.want == "" {
				if strings.Contains(page.String(), `<a href="#team`) || strings.Contains(page.String(), `<a href="#floor`) {
					t.Error("a hidden view received a link")
				}
			} else if !strings.Contains(page.String(), `href="`+test.want+`"`) {
				t.Error("selected view did not receive the local link")
			}
		})
	}
}

func TestCodersEmptyAndPartialFacts(t *testing.T) {
	var text strings.Builder
	writeCoders(&text, CodersView{})
	if !strings.HasSuffix(text.String(), "Models\n  not recorded\n") || strings.Contains(text.String(), "Alias |") {
		t.Fatalf("empty catalogue has an unexplained table: %s", text.String())
	}
	row := CoderRow{TeamName: "alpha"}
	if got := coderModelText(row); got != "not set / not recorded" {
		t.Errorf("empty model = %q", got)
	}
	if got := coderLastText(row); got != "none yet" {
		t.Errorf("empty last message = %q", got)
	}
	m, messages := codersFixture(t)
	m.Sources = []SourceView{
		{Name: "amq", Status: StatusDegraded, ReadFailed: true, Detail: "session list <failed>"},
		{Name: "amq-history", Status: StatusDegraded, Partial: true, Coverage: Coverage{Detail: "history export timed out"}},
	}
	if err := (Snapshot{Messages: messages}).FillModel(t.Context(), &m, false); err != nil {
		t.Fatal(err)
	}
	view := *m.Coders
	if !slices.Equal(view.ReadNotes, []string{"AMQ not fully read: session list <failed>.", "Last messages not read: history export timed out."}) {
		t.Fatalf("source notes = %v", view.ReadNotes)
	}
	m.Coders = nil
	spec, err := SelectView(t.Context(), "coders", Snapshot{Messages: messages}, &m, false)
	if err != nil {
		t.Fatal(err)
	}
	var textOut strings.Builder
	if err := spec.WriteText(&textOut, m); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(textOut.String(), "== Coders and models ==\nAMQ not fully read: session list <failed>.\nLast messages not read: history export timed out.\n") {
		t.Errorf("text lost source notes: %s", textOut.String())
	}
	encoded, err := json.Marshal(spec.JSONFields(m))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		ReadNotes []string `json:"read_notes"`
	}
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(document.ReadNotes, view.ReadNotes) {
		t.Errorf("JSON lost source notes: %s", encoded)
	}
	var html bytes.Buffer
	if err := WriteLiveHTML(&html, m); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html.String(), "<failed>") {
		t.Error("source error was inserted as markup")
	}
	page := stdhtml.UnescapeString(html.String())
	for _, note := range view.ReadNotes {
		if !strings.Contains(page, note) {
			t.Errorf("HTML lost source note %q", note)
		}
	}
}

func TestCoderLastAtUsesTheLocalClock(t *testing.T) {
	old := time.Local
	time.Local = time.FixedZone("viewer", -5*60*60)
	t.Cleanup(func() { time.Local = old })
	last := &CoderLastMessage{At: "2026-12-09T14:10:00Z"}
	if got := coderLastAt(last, time.Date(2026, 12, 9, 16, 0, 0, 0, time.UTC)); got != "09:10" {
		t.Fatalf("local sent time = %q, want 09:10", got)
	}
	if got := coderLastAt(last, time.Date(2027, 1, 1, 16, 0, 0, 0, time.UTC)); got != "Dec 9, 09:10" {
		t.Fatalf("local older sent time = %q, want Dec 9, 09:10", got)
	}
}

func TestCoderNameKeepsItsTableCellRole(t *testing.T) {
	// A table cell rendered as a block loses the row's shared alignment.
	for _, rule := range strings.Split(codersCSS, "}") {
		if strings.Contains(rule, ".coders-name") && strings.Contains(rule, "display: block") {
			t.Errorf("coder table cell must not be a block: %s", strings.TrimSpace(rule))
		}
	}
}

func TestCoderStateKeepsEvidencePrecedence(t *testing.T) {
	waitingActivity := &presence.HookActivity{State: "waiting"}
	for _, test := range []struct {
		name string
		seat TeamSeat
		wait bool
		want string
	}{
		{"off wins", TeamSeat{State: StationOff, Activity: waitingActivity}, true, "off"},
		{"question waits", TeamSeat{State: StationWorking}, true, "waits for you"},
		{"dialog waits", TeamSeat{State: StationDialog}, false, "waits for you"},
		{"reported wait", TeamSeat{State: StationWorking, Activity: waitingActivity}, false, "waits for you"},
		{"incomplete questions", TeamSeat{State: StationWorking, Activity: &presence.HookActivity{State: "running"}}, false, "running"},
		{"reported activity", TeamSeat{State: StationWorking, Activity: &presence.HookActivity{State: "running"}}, false, "running"},
		{"no reported activity", TeamSeat{State: StationWorking}, false, "on"},
		{"unknown presence before activity", TeamSeat{State: StationUnknown, Activity: waitingActivity}, false, "waits for you"},
		{"unknown presence", TeamSeat{State: StationUnknown, Activity: &presence.HookActivity{State: "running"}}, false, "unknown"},
		{"missing Station stays off", TeamSeat{Role: "coder", State: StationOff}, false, "off"},
		{"no declared role stays unknown", TeamSeat{State: StationWorking}, false, "unknown"},
		{"no declared role does not hide a question", TeamSeat{State: StationWorking}, true, "waits for you"},
		{"no declared role does not hide off", TeamSeat{State: StationOff}, false, "off"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.name != "no declared role stays unknown" && test.name != "no declared role does not hide a question" && test.name != "no declared role does not hide off" {
				test.seat.Role = "coder"
			}
			got, class := coderState(test.seat, test.wait)
			if got != test.want {
				t.Errorf("state = %q, class %q; want %q", got, class, test.want)
			}
		})
	}
}

func TestCoderWithoutRoleKeepsStrongState(t *testing.T) {
	for _, test := range []struct {
		state StationState
		wait  bool
		want  string
	}{
		{StationWorking, true, "waits for you"},
		{StationOff, false, "off"},
	} {
		teams := TeamView{Sessions: []TeamSession{{Session: "alpha", Agents: []TeamSeat{
			{Session: "alpha", Handle: "lead-alpha", Role: "lead"},
			{Session: "alpha", Handle: "fay", State: test.state},
		}}}}
		model := Model{GeneratedAt: time.Date(2026, 12, 9, 9, 30, 0, 0, time.UTC), Sources: []SourceView{{Name: "amq", Status: StatusOK}}}
		if test.wait {
			model.Asks = []Ask{{Human: true, Kind: "question", From: Participant{Session: "alpha", Handle: "fay"}}}
		}
		view := readCoders(model, teams, nil)
		if len(view.Rows) != 1 || view.Rows[0].State != test.want {
			t.Errorf("empty role hid %q: %+v", test.want, view.Rows)
		}
	}
}

func TestCoderTeamHrefUsesRegisteredTeamView(t *testing.T) {
	withTeam := viewRegistry{{ID: "team"}}
	view := CodersView{Rows: []CoderRow{{Session: "alpha", TeamLead: "lead-alpha", Last: &CoderLastMessage{Subject: "Ready"}}}}
	linkCoders(&view, withTeam.HasView)
	if view.Rows[0].TeamHref != "#team/alpha" {
		t.Errorf("team link = %q", view.Rows[0].TeamHref)
	}
	for _, test := range []struct {
		views   viewRegistry
		session string
		want    string
	}{
		{nil, "alpha", ""},
		{nil, "", ""},
		{boardViews, "alpha", "#team/alpha"},
		{boardViews, "", "#team/base"},
		{viewRegistry{{ID: "floor"}}, "alpha", "#floor-alpha"},
		{viewRegistry{{ID: "floor"}}, "", "#floor--base"},
		{withTeam, "alpha", "#team/alpha"},
		{withTeam, "", "#team/base"},
		{viewRegistry{{ID: "decisions"}}, "alpha", ""},
	} {
		if got := coderTeamHref(test.views.HasView, test.session); got != test.want {
			t.Errorf("link = %q, want %q", got, test.want)
		}
	}
}

func TestCodertoLeadLinkRequiresOneDeclaredLead(t *testing.T) {
	activity := &presence.HookActivity{State: "idle"}
	teams := TeamView{Sessions: []TeamSession{{Session: "alpha", Agents: []TeamSeat{
		{Session: "alpha", Handle: "lead-one", Role: "lead"},
		{Session: "alpha", Handle: "lead-two", Role: "lead"},
		{Session: "alpha", Handle: "coder", Role: "coder", Activity: activity},
	}}}}
	message := Message{Session: "alpha", From: "coder", To: []string{"lead-one"}, Thread: "p2p/coder__lead-one", Subject: "Do not guess the lead", Created: "2026-12-09T09:00:00Z"}
	view := readCoders(Model{GeneratedAt: time.Date(2026, 12, 9, 9, 30, 0, 0, time.UTC), Sources: []SourceView{{Name: "amq", Status: StatusOK}}}, teams, map[string]Message{"message": message})
	if len(view.Rows) != 1 || view.Rows[0].TeamLead != "" || view.Rows[0].Last != nil {
		t.Fatalf("ambiguous lead was guessed: %+v", view.Rows)
	}
}
