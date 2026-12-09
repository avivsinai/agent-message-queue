package usage

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
)

// Each harness reader turns a typed prompt into one prompt event with a
// class, and a turn is that prompt plus its responses: a transcript with an
// owner prompt, two responses, a doorbell prompt and three responses reads
// as one owner turn with the cost of the two and one doorbell turn with the
// cost of the three. Rows that are not typed prompts (tool results, system
// notes, injected context) name no prompt and no turn.
func TestTurnsAreDelimitedByTypedPrompts(t *testing.T) {
	const (
		ownerAt    = "2026-10-22T10:00:00.000Z"
		doorbellAt = "2026-10-22T10:30:00.000Z"
	)
	doorbell := ": AMQ doorbell run amq drain --for-turn then act on actionable mail"

	claudeHome := t.TempDir()
	// Two owner prompts, one doorbell. The second response of the owner
	// turn carries the price of both; the doorbell turn's three responses
	// carry theirs.
	claudeUser := func(at, text string) string {
		return `{"type":"user","timestamp":"` + at + `","sessionId":"aaaaaaaa-0000-4000-8000-000000000001","cwd":"/work/demo","version":"2.1.300","message":{"content":"` + text + `"}}`
	}
	claudeAssistant := func(at, id, cost string) string {
		return `{"type":"assistant","timestamp":"` + at + `","sessionId":"aaaaaaaa-0000-4000-8000-000000000001","cwd":"/work/demo","version":"2.1.300","message":{"id":"` + id + `","model":"claude-sonnet-5-5","usage":{"input_tokens":1,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1,"costUSD":` + cost + `}}}`
	}
	writeFile(t, claudeHome+"/projects/-work-demo/aaaaaaaa-0000-4000-8000-000000000001.jsonl",
		claudeUser(ownerAt, "check the floor"),
		claudeAssistant("2026-10-22T10:01:00.000Z", "msg_a", "0.10"),
		claudeAssistant("2026-10-22T10:02:00.000Z", "msg_b", "0.30"),
		claudeUser(doorbellAt, doorbell),
		claudeAssistant("2026-10-22T10:31:00.000Z", "msg_c", "1.00"),
		claudeAssistant("2026-10-22T10:32:00.000Z", "msg_d", "0.20"),
		claudeAssistant("2026-10-22T10:33:00.000Z", "msg_e", "0.30"),
		claudeUser("2026-10-22T12:01:00.000Z", "future owner prompt"),
		claudeAssistant("2026-10-22T12:01:00.000Z", "msg_future", "4.00"),
		// Not prompts: a tool result row and a system note the harness
		// wrote (the matcher classes the note other, and other rows
		// count in no column).
		`{"type":"user","timestamp":"2026-10-22T10:05:00.000Z","sessionId":"aaaaaaaa-0000-4000-8000-000000000001","cwd":"/work/demo","version":"2.1.300","message":{"content":[{"tool_use_id":"t1","type":"tool_result","content":"ok"}]}}`,
		claudeUser("2026-10-22T10:06:00.000Z", "<task-notification>done</task-notification>"),
	)

	codexHome := t.TempDir()
	codexUser := func(at, text string) string {
		return `{"timestamp":"` + at + `","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"` + text + `"}]}}`
	}
	codexToken := func(at string, total int) string {
		return `{"timestamp":"` + at + `","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":` + fmt.Sprint(total) + `,"cached_input_tokens":0,"output_tokens":0,"total_tokens":` + fmt.Sprint(total) + `},"last_token_usage":{"input_tokens":` + fmt.Sprint(total/2) + `,"cached_input_tokens":0,"output_tokens":0,"total_tokens":` + fmt.Sprint(total/2) + `}}}}`
	}
	writeFile(t, codexHome+"/sessions/2026/10/22/rollout-2026-10-22T09-00-00-cccccccc-0000-4000-8000-000000000003.jsonl",
		`{"timestamp":"2026-10-22T09:00:00.000Z","type":"session_meta","payload":{"id":"cccccccc-0000-4000-8000-000000000003","cwd":"/work/demo","cli_version":"0.163.0","source":"cli"}}`,
		`{"timestamp":"2026-10-22T09:00:01.000Z","type":"turn_context","payload":{"model":"gpt-6.1-terra"}}`,
		codexUser(ownerAt, "check the floor"),
		// The first total is the baseline the deltas rise from, and the
		// reader counts the baseline into the turn that holds it: the
		// owner turn's spend is the first 200 input tokens and the
		// doorbell turn's the last rise of 100.
		codexToken("2026-10-22T10:05:00.000Z", 100),
		codexToken("2026-10-22T10:20:00.000Z", 200),
		codexUser(doorbellAt, doorbell),
		codexToken("2026-10-22T10:35:00.000Z", 300),
		codexUser("2026-10-22T12:01:00.000Z", "future owner prompt"),
		codexToken("2026-10-22T12:01:00.000Z", 400),
		// Not a prompt: the CLI's injected AGENTS row (a "#" row that
		// opens with its fixed text is the harness's, any other "#" row
		// is a person's Markdown heading).
		codexUser("2026-10-22T09:01:00.000Z", "# AGENTS.md instructions for /work/demo"),
	)

	piHome := t.TempDir()
	piUser := func(at, text string) string {
		return `{"type":"message","timestamp":"` + at + `","message":{"role":"user","content":[{"type":"text","text":"` + text + `"}]}}`
	}
	piAssistant := func(id, at string, in, out int, cost string) string {
		return `{"type":"message","id":"` + id + `","timestamp":"` + at + `","message":{"role":"assistant","model":"gpt-6.1-terra","usage":{"input":` + itoa(in) + `,"output":` + itoa(out) + `,"cacheRead":0,"cacheWrite":0,"cost":{"total":` + cost + `}}}}`
	}
	writeFile(t, piHome+"/agent/sessions/--work-demo--/2026-10-22T09-30-00-000Z_eeeeeeee-0000-4000-8000-000000000005.jsonl",
		`{"type":"session","version":3,"id":"eeeeeeee-0000-4000-8000-000000000005","timestamp":"2026-10-22T09:30:00.000Z","cwd":"/work/demo"}`,
		piUser(ownerAt, "check the floor"),
		piAssistant("a1b2c3d4", "2026-10-22T10:10:00.000Z", 100, 50, "0.000024"),
		piUser(doorbellAt, doorbell),
		piAssistant("b5c6d7e8", "2026-10-22T10:40:00.000Z", 10, 5, "0.000036"),
		piUser("2026-10-22T12:01:00.000Z", "future owner prompt"),
		piAssistant("future-b5c6d7e8", "2026-10-22T12:01:00.000Z", 10, 5, "0.000036"),
	)

	wantSince, _ := time.Parse(time.RFC3339, ownerAt)
	for _, tc := range []struct {
		name      string
		harness   string
		home      string
		turns     int
		ownerGot  int
		doorGot   int
		doorCost  float64
		ownerCost float64
	}{
		// Each assistant event prices (1 input*2 + 1 output*10)/1e6 =
		// 0.000012: the doorbell turn's three cost 0.000036, the
		// owner turn's two 0.000024.
		{"claude", Claude, claudeHome, 2, 1, 1, 0.000036, 0.000024},
		// The doorbell turn's rise is 100 uncached input tokens and
		// the owner turn's 100: each prices 0.0001 at the shipped table.
		{"codex", Codex, codexHome, 2, 1, 1, 0.0001, 0.0002},
		{"pi", Pi, piHome, 2, 1, 1, 0.000036, 0.000024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep := Read(Config{Homes: map[string][]string{tc.harness: {tc.home}}, Prices: shipped}, testNow, demoRoots, nil)
			a := rep.Accounts[0]
			if len(a.Sessions) != 1 {
				t.Fatalf("sessions = %d, want 1", len(a.Sessions))
			}
			s := a.Sessions[0]
			tr := s.Turns(testNow.Add(-span), testNow)
			if tr == nil {
				t.Fatal("no turns read from a transcript with typed prompts")
			}
			if !tr.From.Equal(wantSince) {
				t.Fatalf("prompts_since = %v, want %v", tr.From, wantSince)
			}
			if tr.Owner.Turns != tc.ownerGot || tr.Doorbell.Turns != tc.doorGot {
				t.Fatalf("owner/doorbell turns = %d/%d, want %d/%d", tr.Owner.Turns, tr.Doorbell.Turns, tc.ownerGot, tc.doorGot)
			}
			if tc.harness == Pi {
				// The table prices terra independently of its recorded costs.
				if tr.Doorbell.Cost == nil || *tr.Doorbell.Cost != tc.doorCost || tr.Doorbell.CostKind != "catalog estimate" || tr.Doorbell.ListPrice == nil || *tr.Doorbell.ListPrice != 0.000035 || tr.Doorbell.ListPriceKind != ListPrice || tr.Doorbell.Unpriced != 0 {
					t.Fatalf("doorbell native/table figures = %+v, want %v/0.000035", tr.Doorbell.Counts, tc.doorCost)
				}
				if tr.Owner.Cost == nil || *tr.Owner.Cost != tc.ownerCost || tr.Owner.CostKind != "catalog estimate" || tr.Owner.ListPrice == nil || *tr.Owner.ListPrice != 0.00035 || tr.Owner.ListPriceKind != ListPrice || tr.Owner.Unpriced != 0 {
					t.Fatalf("owner native/table figures = %+v, want %v/0.00035", tr.Owner.Counts, tc.ownerCost)
				}
			} else {
				if tr.Doorbell.Cost == nil || *tr.Doorbell.Cost != tc.doorCost || tr.Owner.Cost == nil || *tr.Owner.Cost != tc.ownerCost {
					t.Fatalf("doorbell/owner table costs = %v/%v, want %v/%v", tr.Doorbell.Cost, tr.Owner.Cost, tc.doorCost, tc.ownerCost)
				}
			}
		})
	}
}

// A line that only contains the doorbell's words is not a doorbell: the
// matcher takes a line the wake typed, exact or as a queued prefix.
func TestWakePromptMatcherTakesOnlyTheWakeLine(t *testing.T) {
	yes := []string{
		": AMQ doorbell run amq drain --for-turn then act on actionable mail",
		": AMQ doorbell run amq drain --include-body then act on it",
		"  : AMQ doorbell run amq drain --include-body then act on it  ",
		"AMQ messages may be pending; run amq drain --include-body",
		// The harness's own Stop-hook feedback envelope, as a live
		// transcript records it: the wake's line rides after the command
		// quote's colon. The command name is quoted free text, not a list
		// the matcher holds: "Stop", "SessionStart:startup" and
		// "SessionStart:compact" are all seen in the wild.
		"<task-notification>\n<summary>Stop hook feedback</summary>\n</task-notification>\n<system-reminder>\nStop hook blocking error from command \"Stop\": : AMQ doorbell run amq drain --include-body then act on it\n\n</system-reminder>",
		"<task-notification>\n<summary>Stop hook feedback</summary>\n</task-notification>\n<system-reminder>\nStop hook blocking error from command \"SessionStart:compact\": : AMQ doorbell run amq drain --for-turn then act on actionable mail\n\n</system-reminder>",
	}
	no := []string{
		"",
		"check the floor",
		"as I said about the \"AMQ doorbell run amq drain --include-body then act on it\" (many times) doorbells",
		"AMQ messages may be pending; run amq drain --include-body, but first finish",
		"the doorbell run amq drain --for-turn then act on actionable mail",
		// A quoted-key fragment inside ordinary prose is not the hook's
		// envelope: the person quoted a transcript field's shape. Field
		// defect x36b.7 review round 3, point 1.
		"Please explain the transcript field \"example\": : AMQ doorbell run amq drain --for-turn then act on actionable mail and why it was logged.",
		// The envelope's opening must be the row's own: prose that holds
		// the fragment later is the person's.
		"about the envelope <task-notification>\n<summary>Stop hook feedback</summary>\n</task-notification>\n<system-reminder>\nStop hook blocking error from command \"Stop\": : AMQ doorbell run amq drain --for-turn then act on actionable mail\n\n</system-reminder>",
	}
	for _, s := range yes {
		if c := harness.WakeTurnClass(s); c != harness.Doorbell {
			t.Errorf("WakeTurnClass(%q) = %q, want doorbell", s, c)
		}
	}
	for _, s := range no {
		if c := harness.WakeTurnClass(s); c == harness.Doorbell {
			t.Errorf("WakeTurnClass(%q) = doorbell, want not a doorbell", s)
		}
	}
}

// A session that spent but read no prompt rows is not measured, not zero.
func TestSessionWithoutPromptsIsNotMeasured(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home+"/projects/-work-demo/aaaaaaaa-0000-4000-8000-000000000001.jsonl",
		claudeLineJSON("2.1.300", "msg_a"))
	rep := Read(Config{Homes: map[string][]string{Claude: {home}}}, testNow, demoRoots, nil)
	s := rep.Accounts[0].Sessions[0]
	if !s.Counted() {
		t.Fatal("the session's spend was not counted")
	}
	if s.HasPrompts() {
		t.Fatal("a session with no user rows read a prompt")
	}
	if tr := s.Turns(testNow.Add(-span), testNow); tr != nil {
		t.Fatalf("a session without prompts read turns: %+v", tr)
	}
}

// Every ruled shape of a turn-starting row lands in one of the three
// classes, per harness: a native wrapped doorbell, a queued doorbell, an
// owner with an image, an owner that starts with "<", a slash command,
// a Claude stop-hook delivery, a Codex "#" row, a pi plain-string row and
// a pi image row.
func TestTurnStartingRowShapesClassAndCount(t *testing.T) {
	const (
		firstAt  = "2026-10-22T10:00:00.000Z"
		secondAt = "2026-10-22T11:00:00.000Z"
	)
	// jq quotes a content string the way the transcript holds it.
	jq := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	db := ": AMQ doorbell run amq drain --for-turn then act on actionable mail"
	legacy := ": AMQ doorbell run amq drain --include-body then act on it"
	wrapped := "<cross-session-message from=\"amq-doorbell\" from-session=\"amq\" from-name=\"amq-wake\" from-mode=\"code\">\n" + db + "\n</cross-session-message>"
	// The Stop-hook delivery, the envelope Claude Code writes for one
	// (from a live transcript): the task-notification wrapper, then the
	// system-reminder that names the blocking error, with the wake's line
	// after the command quote's colon.
	hooked := "<task-notification>\n<summary>Stop hook feedback</summary>\n</task-notification>\n<system-reminder>\nStop hook blocking error from command \"Stop\": " + legacy + "\n\n</system-reminder>"

	home := t.TempDir()
	sid := "aaaaaaaa-0000-4000-8000-000000000001"
	u := func(at, content string) string {
		return `{"type":"user","timestamp":"` + at + `","sessionId":"` + sid + `","cwd":"/work/demo","version":"2.1.300","message":{"content":` + content + `}}`
	}
	a := func(at, id string) string {
		return `{"type":"assistant","timestamp":"` + at + `","sessionId":"` + sid + `","cwd":"/work/demo","version":"2.1.300","message":{"id":"` + id + `","model":"claude-sonnet-5-5","usage":{"input_tokens":1,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1}}}`
	}
	writeFile(t, home+"/projects/-work-demo/"+sid+".jsonl",
		u(firstAt, jq("plain owner")),
		a("2026-10-22T10:01:00.000Z", "m1"),
		// Native wrapped doorbell: the tag around the wake's line.
		u("2026-10-22T10:10:00.000Z", `[{"type":"text","text":`+jq(wrapped)+`}]`),
		a("2026-10-22T10:11:00.000Z", "m2"),
		// Queued doorbell: the wake's line with more text joined.
		u("2026-10-22T10:20:00.000Z", jq(db+"\n\nand another thing")),
		a("2026-10-22T10:11:30.000Z", "m3"),
		// Owner with an image beside the text.
		u("2026-10-22T10:20:30.000Z", `[{"type":"text","text":"look"},{"type":"image","source":{}}]`),
		a("2026-10-22T10:12:00.000Z", "m4"),
		// Owner whose text starts with "<".
		u("2026-10-22T10:30:00.000Z", jq("<b>bold</b> please")),
		a("2026-10-22T10:31:00.000Z", "m5"),
		// A slash command a person typed.
		u("2026-10-22T10:40:00.000Z", jq("<command-name>/compact</command-name>")),
		a("2026-10-22T10:41:00.000Z", "m6"),
		// The Stop-hook delivery: prose, then the wake's line after a
		// quoted key.
		u("2026-10-22T11:00:00.000Z", jq(hooked)),
		a("2026-10-22T11:01:00.000Z", "m6b"),
		// A plain doorbell.
		u("2026-10-22T11:10:00.000Z", jq(db)),
		a("2026-10-22T11:11:00.000Z", "m7"),
		// A system note: other.
		u("2026-10-22T11:20:00.000Z", jq("<task-notification>build finished</task-notification>")),
		a("2026-10-22T11:21:00.000Z", "m8"),
		// A caveat row: other.
		u("2026-10-22T11:30:00.000Z", jq("Caveat: the messages below were generated")),
		a("2026-10-22T11:31:00.000Z", "m9"),
		// A prompt that QUOTES the wake's line mid-text is the
		// person's: the matcher looks only at the start of the text.
		u("2026-10-22T11:40:00.000Z", jq("please look at this\n"+legacy+"\nthanks")),
		a("2026-10-22T11:41:00.000Z", "m10"),
	)
	rep := Read(Config{Homes: map[string][]string{Claude: {home}}, Prices: shipped}, testNow, demoRoots, nil)
	s := rep.Accounts[0].Sessions[0]
	tr := s.Turns(testNow.Add(-span), testNow)
	if tr == nil {
		t.Fatal("no turns from a transcript with typed rows")
	}
	// owner: plain, image, bold-tag, slash command, quoted wake line;
	// doorbell: wrapped, queued, stop-hook, plain; other: task notice,
	// caveat.
	if tr.Owner.Turns != 5 || tr.Doorbell.Turns != 4 || tr.OtherTurns != 2 {
		t.Fatalf("owner/doorbell/other = %d/%d/%d, want 5/4/2", tr.Owner.Turns, tr.Doorbell.Turns, tr.OtherTurns)
	}

	codexHome := t.TempDir()
	cu := func(at, text string) string {
		tb, _ := json.Marshal(text)
		return `{"timestamp":"` + at + `","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":` + string(tb) + `}]}}`
	}
	writeFile(t, codexHome+"/sessions/2026/10/22/rollout-2026-10-22T09-00-00-cccccccc-0000-4000-8000-000000000003.jsonl",
		`{"timestamp":"2026-10-22T09:00:00.000Z","type":"session_meta","payload":{"id":"cccccccc-0000-4000-8000-000000000003","cwd":"/work/demo","cli_version":"0.163.0","source":"cli"}}`,
		cu(firstAt, "owner one"),
		cu("2026-10-22T10:10:00.000Z", db+"\n\nqueued extra"),
		cu("2026-10-22T11:00:00.000Z", "# AGENTS.md instructions for /work/demo"),
		cu("2026-10-22T11:10:00.000Z", db),
		// A person's Markdown heading: owner.
		cu("2026-10-22T11:20:00.000Z", "# my heading\nplease do x"),
		// An image-only row: the person's, owner.
		`{"timestamp":"2026-10-22T11:30:00.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"see"},{"type":"input_image","image_url":"x"}]}}`,
		`{"timestamp":"2026-10-22T11:40:00.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_image","image_url":"x"}]}}`,
	)
	rep = Read(Config{Homes: map[string][]string{Codex: {codexHome}}, Prices: shipped}, testNow, demoRoots, nil)
	s = rep.Accounts[0].Sessions[0]
	if tr = s.Turns(testNow.Add(-span), testNow); tr == nil {
		t.Fatal("no codex turns")
	}
	// owner: plain, queued-with-extra (the wake line opens it), the
	// "#" heading, the image-only row; doorbell: queued, plain;
	// other: the AGENTS row.
	if tr.Owner.Turns != 4 || tr.Doorbell.Turns != 2 || tr.OtherTurns != 1 {
		t.Fatalf("codex owner/doorbell/other = %d/%d/%d, want 4/2/1", tr.Owner.Turns, tr.Doorbell.Turns, tr.OtherTurns)
	}

	piHome := t.TempDir()
	pu := func(at, content string) string {
		return `{"type":"message","timestamp":"` + at + `","message":{"role":"user","content":` + content + `}}`
	}
	writeFile(t, piHome+"/agent/sessions/--work-demo--/2026-10-22T09-30-00-000Z_eeeeeeee-0000-4000-8000-000000000005.jsonl",
		`{"type":"session","version":3,"id":"eeeeeeee-0000-4000-8000-000000000005","timestamp":"2026-10-22T09:30:00.000Z","cwd":"/work/demo"}`,
		// A plain-string row pi records for a typed prompt.
		pu(firstAt, `"plain string owner"`),
		// A text block row carrying the wake's line with text joined.
		pu("2026-10-22T10:10:00.000Z", `[{"type":"text","text":"`+db+`\n\nqueued"}]`),
		// An image-only row is the person's too: a prompt that starts
		// a turn, counted in owner.
		pu("2026-10-22T11:00:00.000Z", `[{"type":"image"}]`),
	)
	rep = Read(Config{Homes: map[string][]string{Pi: {piHome}}, Prices: shipped}, testNow, demoRoots, nil)
	s = rep.Accounts[0].Sessions[0]
	if tr = s.Turns(testNow.Add(-span), testNow); tr == nil {
		t.Fatal("no pi turns")
	}
	// owner: the plain string and the image-only row; doorbell: the
	// queued wake line.
	if tr.Owner.Turns != 2 || tr.Doorbell.Turns != 1 {
		t.Fatalf("pi owner/doorbell = %d/%d, want 2/1", tr.Owner.Turns, tr.Doorbell.Turns)
	}
}
