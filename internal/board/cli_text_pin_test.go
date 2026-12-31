package board

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// cliTextPinFaces renders the terminal and JSON faces that name harnesses,
// accounts, missions and team leads, from production builders: usage.Read
// and WithUsage for usage, newStation for seats, and Snapshot.Project with
// the team view for teams.
func cliTextPinFaces(t *testing.T) map[string]string {
	t.Helper()
	now := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	userHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", userHome)

	// A Claude home under the user's folder, with one current weekly window
	// beside the reader's own unknown limit, and a Codex home whose rollout
	// carries a rate limit report in the shape Codex writes, with null
	// primary and secondary windows and no credit balance.
	home := filepath.Join(userHome, ".claude")
	const sid = "aaaaaaaa-0000-4000-8000-000000000001"
	line := `{"type":"assistant","timestamp":"` + now.Add(-time.Hour).Format(time.RFC3339Nano) + `","sessionId":"` + sid +
		`","cwd":"/work/demo","version":"2.1.300","message":{"id":"msg_ok","model":"claude-opus-5-5","usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":500}}}`
	writeClaudeFile(t, home, sid, line)
	codexHome := filepath.Join(userHome, ".codex")
	const codexID = "cccccccc-0000-4000-8000-000000000003"
	at := now.Add(-time.Hour).Format(time.RFC3339Nano)
	rollout := filepath.Join(codexHome, "sessions", "2026", "12", "08", "rollout-2026-12-08T19-00-00-"+codexID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(rollout), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rollout, []byte(`{"timestamp":"`+at+`","type":"session_meta","payload":{"id":"`+codexID+`","cwd":"/work/demo","cli_version":"0.163.0","source":"cli"}}`+"\n"+
		`{"timestamp":"`+at+`","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":0,"output_tokens":0,"total_tokens":100}},"rate_limits":{"limit_id":"codex","limit_name":null,"primary":null,"secondary":null,"credits":{"has_credits":false,"unlimited":false,"balance":null},"plan_type":"plus","rate_limit_reached_type":null}}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	usageCfg := usage.DefaultConfig(home)
	usageCfg.Homes = map[string][]string{usage.Claude: {home}, usage.Codex: {codexHome}}
	rep := usage.Read(usageCfg, now, []string{"/work/demo"}, nil)
	used, resets := 40.0, now.Add(48*time.Hour)
	for i := range rep.Accounts {
		if rep.Accounts[i].Harness != usage.Claude {
			continue
		}
		// The live login, as plan limits mark the home that last answered.
		rep.Accounts[i].Kind, rep.Accounts[i].Active = usage.KindSubscription, true
		rep.Accounts[i].Limits = append(rep.Accounts[i].Limits,
			usage.Limit{Kind: "window", Name: "seven_day", UsedPercent: &used, ResetsAt: &resets, AsOf: now.Add(-time.Minute), Source: "claude-statusline"})
	}

	// Team alpha has a mission from its coordinator and a question that
	// waits on the owner; beta has no lead; gamma has two.
	start := teamTestEntry("start-1", "hub", "captain", 1, "Coordinate verified handoffs")
	start.Subject = "Bootstrap team"
	waiting := teamTestEntry("question-waiting", "builder", "user", 2, "May the demo proceed?")
	waiting.Kind, waiting.Subject = "question", "Is this run ready?"
	state := teamEvidenceFixture(t, "alpha", start, waiting)
	for _, session := range []string{"alpha", "beta", "gamma"} {
		writeTeamRecordAt(t, state.BaseRoot, session, "", "2026-12-01T09:00:00Z")
	}
	m := state.Project(cfg, now, "test")
	m.Project = "field-demo"
	agent := func(session, handle, role, harness string) RosterAgent {
		return RosterAgent{RosterEntry: RosterEntry{Session: session, Handle: handle, Role: role, Harness: harness, ValidHandle: true, Counted: true,
			LastSentAt: now.Add(-time.Hour), LastReadAt: now.Add(-time.Hour)}}
	}
	m.Roster = []RosterSession{
		{Session: "alpha", Agents: []RosterAgent{agent("alpha", "hub", "coordinator", "claude"), agent("alpha", "captain", "lead", "claude"),
			agent("alpha", "builder", "coder", "codex"), agent("alpha", "pi-1", "coder", "pi")}},
		{Session: "beta", Agents: []RosterAgent{agent("beta", "gem", "coder", "agy")}},
		{Session: "gamma", Agents: []RosterAgent{agent("gamma", "lead-a", "lead", "cursor"), agent("gamma", "lead-b", "lead", "grok")}},
	}
	for _, session := range m.Roster {
		for _, a := range session.Agents {
			m.Stations = append(m.Stations, newStation(&m, a, false, now, cfg, now))
		}
	}
	m = WithUsage(withTestLabelKeyModel(m), rep, nil)
	m.GeneratedAt, m.PublishedAt = now, now

	faces := map[string]string{}
	for _, view := range []string{"floor", "cost", "home"} {
		var out strings.Builder
		if err := WriteViewText(&out, m, view); err != nil {
			t.Fatal(err)
		}
		faces[view+" text"] = out.String()
	}
	// With machine history on, the cost text names where its figures come
	// from. A seat with no prompt rows names its harness in the status turn
	// note.
	history := m
	history.MachineHistory = &MachineHistory{Enabled: true}
	var cost strings.Builder
	if err := WriteViewText(&cost, history, "cost"); err != nil {
		t.Fatal(err)
	}
	faces["history cost text"] = cost.String()
	turns := m
	unmeasured := *m.Usage
	unmeasured.TurnCoverage = []string{"agy"}
	turns.Usage = &unmeasured
	status, err := boardViews.lookup("status")
	if err != nil {
		t.Fatal(err)
	}
	encodedStatus, err := json.MarshalIndent(status.JSONFields(turns), "", " ")
	if err != nil {
		t.Fatal(err)
	}
	faces["status json"] = string(encodedStatus)
	var overview strings.Builder
	if err := WriteText(&overview, m); err != nil {
		t.Fatal(err)
	}
	faces["overview text"] = overview.String()
	spec, err := SelectView(context.Background(), "team", state, &m, true)
	if err != nil {
		t.Fatal(err)
	}
	var team strings.Builder
	if err := spec.WriteText(&team, m); err != nil {
		t.Fatal(err)
	}
	faces["team text"] = team.String()
	encoded, err := json.MarshalIndent(spec.JSONFields(m), "", " ")
	if err != nil {
		t.Fatal(err)
	}
	faces["team json"] = string(encoded)
	return faces
}

// Scripts and agents read the terminal and JSON faces, so provider names,
// the quota line's account, the team lead notes and the mission line stay
// byte-identical to the released board; plain names are for the page only.
// Each row is a whole line of the released output, or its start where the
// rest is a local clock time.
func TestTerminalFacesKeepReleasedWords(t *testing.T) {
	faces := cliTextPinFaces(t)
	for _, row := range []struct {
		face, line string
		prefix     bool
	}{
		{face: "floor text", line: "    ?  · hub · Claude Code · now: no owned work · inbox empty · no wake"},
		{face: "floor text", line: "    ?  · builder · Codex · now: no owned work · inbox empty · no wake"},
		{face: "floor text", line: "    ?  · pi-1 · pi · now: no owned work · inbox empty · no wake"},
		{face: "floor text", line: "    ?  · gem · agy · now: no owned work · inbox empty · no wake"},
		{face: "floor text", line: "    ?  · lead-a · cursor · now: no owned work · inbox empty · no wake"},
		{face: "floor text", line: "    ?  · lead-b · grok · now: no owned work · inbox empty · no wake"},
		{face: "overview text", line: "    hub · ?  · active 1 h ago (sent) · Claude Code · inbox empty · no wake · now: no owned work"},
		{face: "overview text", line: "    gem · ?  · active 1 h ago (sent) · agy · inbox empty · no wake · now: no owned work"},
		{face: "overview text", line: "anthropic (~/.claude) · window quota · 60% left, resets ", prefix: true},
		{face: "cost text", line: "quota: anthropic (~/.claude) · window quota · 60% left, resets ", prefix: true},
		{face: "cost text", line: "    anthropic (~/.claude) [anthropic@~/.claude] · active · read 1 min ago: No pre-limit quota reading (terminal status line not wired; use AMQ claude-print or pipe Claude rate_limit_event lines to amq-board statusline) · window 60% left, resets ", prefix: true},
		{face: "cost text", line: "    openai (~/.codex) [openai@~/.codex] · inactive: Codex did not report its 5 h and weekly limits."},
		{face: "cost text", line: "    claude-opus-5-5 (Claude Code, subscription estimate · not billed): $0.01"},
		{face: "team text", line: "      no lead recorded"},
		{face: "team text", line: "      2 leads: ambiguous"},
		{face: "team text", line: "  The first message from the lead, ", prefix: true},
		{face: "team text", line: "  The lead has sent the team lead no message yet."},
		{face: "team text", line: "    builder · Coder · question-waiting: Is this run ready? · waits for you"},
		{face: "team json", line: `    "lead_note": "no lead recorded",`},
		{face: "team json", line: `    "lead_note": "2 leads: ambiguous",`},
		{face: "home text", line: "  Is this run ready? (question, from builder in alpha, ", prefix: true},
		{face: "history cost text", line: "Without local-history totals, lower seat/model costs use account facts and status lines."},
		{face: "status json", line: `  "turns_note": "A mail alert delivered by a hook into a running turn starts no turn and is not counted. Not measured: sessions of no listed seat whose records hold no prompt rows (agy).",`, prefix: true},
	} {
		found := false
		for _, line := range strings.Split(faces[row.face], "\n") {
			if line == row.line || row.prefix && strings.HasPrefix(line, row.line) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s lost the released line %q:\n%s", row.face, row.line, faces[row.face])
		}
	}
}

// The Inbox text and JSON faces keep the released sender label, with the
// base root named, and the released summary, with the local project folder
// as written. Only the page names the sender without base-root words and
// the folder by its label.
func TestInboxFacesKeepReleasedSenderAndText(t *testing.T) {
	ask := requestMessage("base-question", "question", "work", "lead", []string{reservedHuman}, "", requestNow.Add(-time.Hour))
	ask.Body = "Inspect /work/private/report.go\n[image: /work/private/evidence.png]"
	s := requestSnapshot(ask)
	m := s.Project(DefaultConfig(), requestNow, "test")
	spec, err := SelectView(context.Background(), "inbox", s, &m, true)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	if err := spec.WriteText(&text, m); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "\n  subject base-question · from lead in base root · 1 h\n") {
		t.Errorf("inbox text lost the released sender line:\n%s", text.String())
	}
	encoded, err := json.Marshal(spec.JSONFields(m))
	if err != nil {
		t.Fatal(err)
	}
	var face struct {
		Inbox struct {
			Items []struct {
				From    string `json:"from"`
				Summary string `json:"summary"`
			} `json:"items"`
		} `json:"inbox"`
	}
	if err := json.Unmarshal(encoded, &face); err != nil {
		t.Fatal(err)
	}
	if len(face.Inbox.Items) != 1 || face.Inbox.Items[0].From != "lead in base root" ||
		face.Inbox.Items[0].Summary != "Inspect /work/private/report.go [picture attached]" {
		t.Errorf("inbox JSON lost the released sender or summary: %s", encoded)
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page.String(), "base root") || !strings.Contains(page.String(), "Inspect "+projectLabel(m.Project, m.Dir)+"/private/report.go") {
		t.Errorf("Inbox page lost its own words:\n%s", page.String())
	}
}

// On a stale board the Floor text and the status text and JSON keep the
// released not-known line. The page's out-of-date line has no "staleness"
// word, so the page says "the notice above".
func TestStaleFacesKeepReleasedNotKnownLine(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	m := healthFixture(now)
	m.PublishedAt = now.Add(-72 * time.Hour)
	MarkStale(&m)
	const released = "Problems are not known. See the staleness notice above."
	for _, view := range []string{"floor", "status"} {
		var out strings.Builder
		if err := WriteViewText(&out, m, view); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "\n  "+released+"\n") {
			t.Errorf("%s text lost the released line %q:\n%s", view, released, out.String())
		}
	}
	status, err := boardViews.lookup("status")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(status.JSONFields(m))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"unavailable":"`+released+`"`) {
		t.Errorf("status JSON lost the released line: %s", encoded)
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page.String(), released) || !strings.Contains(page.String(), "Problems are not known. See the notice above.") {
		t.Errorf("stale page lost its own not-known words")
	}
}
