package mirror

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/remote/sessionlog"
)

// base is the time of the first synthetic line; at(n) is n seconds later.
var base = time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)

func at(n int) string { return base.Add(time.Duration(n) * time.Second).Format(time.RFC3339Nano) }

// line is one synthetic transcript line: fields set at the top level, with
// content as message.content.
func line(fields map[string]any, content ...map[string]any) string {
	if content != nil {
		msg, _ := fields["message"].(map[string]any)
		if msg == nil {
			msg = map[string]any{}
		}
		msg["content"] = content
		fields["message"] = msg
	}
	raw, _ := json.Marshal(fields)
	return string(raw)
}

func prompt(uuid, promptID string, ts int, text string) string {
	return line(map[string]any{"type": "user", "uuid": uuid, "promptId": promptID, "timestamp": at(ts), "origin": map[string]any{"kind": "human"}},
		map[string]any{"type": "text", "text": text})
}

func user(promptID string, ts int, extra map[string]any, content ...map[string]any) string {
	f := map[string]any{"type": "user", "uuid": "u-" + at(ts), "promptId": promptID, "timestamp": at(ts)}
	for k, v := range extra {
		f[k] = v
	}
	return line(f, content...)
}

func assistant(id, stop string, ts int, extra map[string]any, content ...map[string]any) string {
	f := map[string]any{"type": "assistant", "uuid": "a-" + at(ts), "timestamp": at(ts), "message": map[string]any{"id": id, "stop_reason": stop}}
	for k, v := range extra {
		f[k] = v
	}
	return line(f, content...)
}

func text(s string) map[string]any { return map[string]any{"type": "text", "text": s} }
func thinking() map[string]any     { return map[string]any{"type": "thinking", "thinking": "…"} }
func tool(name string) map[string]any {
	return map[string]any{"type": "tool_use", "id": "t-" + name, "name": name, "input": map[string]any{}}
}
func result(id string, failed bool) map[string]any {
	return map[string]any{"type": "tool_result", "tool_use_id": id, "content": "x", "is_error": failed}
}

// Each row is one transcript shape measured in real sessions, written by
// hand. Fold must report the turn events in order, and the latest post of
// each turn (the value of its last event), in the order the turns first
// reported, must match.
func TestFoldRendersEachMeasuredShape(t *testing.T) {
	const carried = "6f1d2c3b-0000-5000-8000-000000000001"
	envelope := "<cross-session-message from=\"amq-peer\">\nhello\n</cross-session-message>"
	rows := []struct {
		name   string
		lines  []string
		events []string
		posts  []string
		person []bool
	}{{
		name: "closing message with a thinking line, then a text line",
		lines: []string{
			prompt("o1", "p1", 2, "run the tests and fix the failure\nthen commit"),
			assistant("m1", "tool_use", 2, nil, tool("Bash")),
			user("p1", 3, nil, result("t-Bash", false)),
			assistant("m2", "tool_use", 4, nil, tool("Read"), tool("Bash")),
			user("p1", 5, nil, result("t-Read", false)),
			assistant("m3", "end_turn", 70, nil, thinking()),
			assistant("m3", "end_turn", 74, nil, text("Fixed the off-by-one; all tests pass.")),
		},
		events: []string{sessionlog.Opened, sessionlog.Progress, sessionlog.Progress, sessionlog.Ended},
		posts:  []string{"▶ run the tests and fix the failure\n✓ 3 tools (Bash ×2, Read) · 1m12s\nFixed the off-by-one; all tests pass."},
	}, {
		name: "a peer line between the two lines of the closing message",
		lines: []string{
			prompt("o1", "p1", 0, "summarize"),
			assistant("m1", "end_turn", 1, nil, thinking()),
			user("p2", 2, map[string]any{"origin": map[string]any{"kind": "peer", "msg_id": "peer-1"}}, text(envelope)),
			assistant("m1", "end_turn", 3, nil, text("Summary.")),
		},
		events: []string{sessionlog.Opened, sessionlog.Ended, sessionlog.Continued},
		posts:  []string{"▶ summarize\n✓ 3s\nSummary."},
	}, {
		name: "a shell command typed during a turn",
		lines: []string{
			prompt("o1", "p1", 0, "check the build"),
			assistant("m1", "tool_use", 1, nil, tool("Read")),
			user("p9", 2, nil, text("<bash-input>ls</bash-input>")),
			user("p9", 3, nil, text("<bash-stdout>a b</bash-stdout><bash-stderr></bash-stderr>")),
			user("p1", 4, nil, result("t-Read", false)),
			assistant("m2", "end_turn", 6, nil, text("Build is clean.")),
		},
		events: []string{sessionlog.Opened, sessionlog.Ended},
		posts:  []string{"▶ check the build\n✓ 1 tool (Read) · 6s\nBuild is clean."},
	}, {
		name: "a local slash command",
		lines: []string{
			prompt("o1", "p1", 0, "<command-name>/reload-plugins</command-name>\n<command-message>reload-plugins</command-message>"),
			user("p1", 1, nil, text("<local-command-stdout>Reloaded 3 plugins</local-command-stdout>")),
			prompt("o2", "p2", 2, "<command-message>review</command-message>\n<command-name>/review</command-name>\n<command-args>42</command-args>"),
			assistant("m1", "end_turn", 3, nil, text("Looks good.")),
		},
		events: []string{sessionlog.Ended},
		posts:  []string{"▶ /review\n✓ 1s\nLooks good."},
	}, {
		name: "a compaction summary inside a turn",
		lines: []string{
			prompt("o1", "p1", 0, "refactor the parser"),
			assistant("m1", "tool_use", 1, nil, tool("Edit")),
			user("p1", 2, nil, result("t-Edit", false)),
			user("p2", 3, map[string]any{"isCompactSummary": true, "isVisibleInTranscriptOnly": true}, text("This session is being continued from a previous conversation.")),
			assistant("m2", "end_turn", 9, nil, text("Refactored.")),
		},
		events: []string{sessionlog.Opened, sessionlog.Ended},
		posts:  []string{"▶ refactor the parser\n✓ 1 tool (Edit) · 9s\nRefactored."},
	}, {
		name: "a Stop hook that refused the stop",
		lines: []string{
			prompt("o1", "p1", 0, "ship it"),
			assistant("m1", "end_turn", 1, nil, text("Shipped.")),
			user("p1", 2, map[string]any{"isMeta": true}, text("Stop hook feedback: tests were not run")),
			assistant("m2", "tool_use", 3, nil, tool("Bash")),
			user("p1", 4, nil, result("t-Bash", false)),
			assistant("m3", "end_turn", 5, nil, text("Tests pass; shipped.")),
		},
		events: []string{sessionlog.Ended, sessionlog.Progress, sessionlog.Continued},
		posts:  []string{"▶ ship it\n✓ 1 tool (Bash) · 5s\nTests pass; shipped."},
	}, {
		name: "a deny with feedback, then the interrupt text and an answer",
		lines: []string{
			prompt("o1", "p1", 0, "clean the tree"),
			assistant("m1", "tool_use", 1, nil, tool("Bash")),
			user("p1", 2, nil, result("t-Bash", true)),
			user("p1", 2, nil, text("use git clean -n first")),
			user("p1", 2, nil, text("[Request interrupted by user for tool use]")),
			assistant("m2", "end_turn", 3, nil, text("Running a dry run instead.")),
		},
		events: []string{sessionlog.Opened, sessionlog.Progress, sessionlog.Ended},
		posts:  []string{"▶ clean the tree\n✓ 1 tool (Bash) · 3s\nRunning a dry run instead."},
	}, {
		// agent-message-queue-07h review: an interrupted turn kept showing
		// "running" while the session sat idle.
		name: "an interrupt with no answer after it",
		lines: []string{
			prompt("o1", "p1", 0, "run the suite"),
			assistant("m1", "tool_use", 1, nil, tool("Bash")),
			user("p1", 2, nil, text("[Request interrupted by user]")),
		},
		events: []string{sessionlog.Opened, sessionlog.Progress},
		posts:  []string{"▶ run the suite\n✗ interrupted · 1 tool (Bash) · 2s"},
	}, {
		name: "an auto-continuation",
		lines: []string{
			prompt("o1", "p1", 0, "write the report"),
			assistant("m1", "end_turn", 1, nil, text("Part one.")),
			user("p2", 2, map[string]any{"isMeta": true, "origin": map[string]any{"kind": "auto-continuation"}}, text("Continue from where you left off.")),
			assistant("m2", "end_turn", 4, nil, text("Part two.")),
		},
		events: []string{sessionlog.Ended, sessionlog.Ended},
		posts:  []string{"▶ write the report\n✓ 1s\nPart one.", "▶ continued\n✓ 2s\nPart two."},
	}, {
		name: "a scheduled fire",
		lines: []string{
			user("p1", 0, map[string]any{"isMeta": true, "turnOrigin": "scheduled", "scheduledTaskId": "job-1"}, text("check the deploy")),
			assistant("m1", "end_turn", 2, nil, text("Deploy is healthy.")),
		},
		events: []string{sessionlog.Ended},
		posts:  []string{"▶ scheduled task\n✓ 2s\nDeploy is healthy."},
	}, {
		name: "a shell command the model answers",
		lines: []string{
			user("p1", 0, nil, text("<bash-input>make test</bash-input>")),
			user("p1", 1, nil, text("<bash-stdout>FAIL</bash-stdout><bash-stderr></bash-stderr>")),
			assistant("m1", "end_turn", 3, nil, text("The test fails on a nil map.")),
		},
		events: []string{sessionlog.Ended},
		posts:  []string{"▶ shell command\n✓ 3s\nThe test fails on a nil map."},
	}, {
		name: "a prompt that starts with harness markup",
		lines: []string{
			prompt("o1", "p1", 0, "<system-reminder>\nToday is Tuesday.\n</system-reminder>\nfix the build\nplease"),
			assistant("m1", "end_turn", 1, nil, text("Fixed.")),
		},
		events: []string{sessionlog.Ended},
		posts:  []string{"▶ fix the build\n✓ 1s\nFixed."},
	}, {
		// agent-message-queue-6r9 live check: a doorbell turn posted the doorbell text itself.
		name: "a turn the AMQ doorbell started",
		lines: []string{
			prompt("o1", "p1", 0, harness.Doorbell),
			assistant("m1", "end_turn", 2, nil, text("Drained one message.")),
		},
		events: []string{sessionlog.Ended},
		posts:  []string{"▶ AMQ message\n✓ 2s\nDrained one message."},
	}, {
		// The doorbell changed its text; a transcript from an older wake
		// holds the earlier line.
		name: "turns the earlier and the current doorbell started",
		lines: []string{
			prompt("o1", "p1", 0, harness.LegacyDoorbell),
			assistant("m1", "end_turn", 2, nil, text("Drained one message.")),
			prompt("o2", "p2", 3, harness.Doorbell),
			assistant("m2", "end_turn", 5, nil, text("Drained one message.")),
		},
		events: []string{sessionlog.Ended, sessionlog.Ended},
		posts:  []string{"▶ AMQ message\n✓ 2s\nDrained one message.", "▶ AMQ message\n✓ 2s\nDrained one message."},
	}, {
		// agent-message-queue-6r9 review: a native wake sends the doorbell
		// as a peer frame, which posted as a message from another session.
		name: "a doorbell a native wake sent as a peer frame",
		lines: []string{
			user("p1", 0, map[string]any{"uuid": "o1", "isMeta": true, "origin": map[string]any{"kind": "peer", "msg_id": "0d0b0e11-0000-4000-8000-000000000001"}},
				text("<cross-session-message from=\"amq-doorbell\" from-session=\"amq\" from-name=\"amq-wake\" from-mode=\"code\">\n"+harness.Doorbell+"\n</cross-session-message>")),
			assistant("m1", "end_turn", 2, nil, text("Drained one message.")),
		},
		events: []string{sessionlog.Ended},
		posts:  []string{"▶ AMQ message\n✓ 2s\nDrained one message."},
	}, {
		// agent-message-queue-07h design review: Buzz refuses a post with an
		// "@name" that matches no channel member, so the turn was lost.
		name: "a name after @ in the prompt and the answer",
		lines: []string{
			prompt("o1", "p1", 0, "@sam check user@host"),
			assistant("m1", "end_turn", 1, nil, text("Asked @sam.")),
		},
		events: []string{sessionlog.Ended},
		posts:  []string{"▶ @\u2060sam check user@host\n✓ 1s\nAsked @\u2060sam."},
	}, {
		name: "an inline code span with an at name",
		lines: []string{
			prompt("o1", "p1", 0, "show @sam"),
			assistant("m1", "end_turn", 1, nil, text("Run `buzz @scope/pkg` and ask @alice.")),
		},
		events: []string{sessionlog.Ended},
		posts:  []string{"▶ show @\u2060sam\n✓ 1s\nRun `buzz @\u2060scope/pkg` and ask @\u2060alice."},
	}, {
		name: "a fenced code block with an at name",
		lines: []string{
			prompt("o1", "p1", 0, "show @sam"),
			assistant("m1", "end_turn", 1, nil, text("```sh\nbuzz messages send --content @alice\n```\nAsk @sam.")),
		},
		events: []string{sessionlog.Ended},
		posts:  []string{"▶ show @\u2060sam\n✓ 1s\n```sh\nbuzz messages send --content @\u2060alice\n```\nAsk @\u2060sam."},
	}, {
		name: "sidechain lines of a subagent",
		lines: []string{
			prompt("o1", "p1", 0, "find the bug"),
			assistant("m1", "tool_use", 1, nil, tool("Task")),
			user("s1", 2, map[string]any{"isSidechain": true}, text("search for nil maps")),
			assistant("sm1", "end_turn", 3, map[string]any{"isSidechain": true}, tool("Grep"), text("found it")),
			user("p1", 4, nil, result("t-Task", false)),
			assistant("m2", "end_turn", 5, nil, text("The bug is in cache.go.")),
		},
		events: []string{sessionlog.Opened, sessionlog.Ended},
		posts:  []string{"▶ find the bug\n✓ 1 tool (Task) · 5s\nThe bug is in cache.go."},
	}, {
		// Field, 2026-11-09 (Claude Desktop, --native): Buzz showed each
		// answer twice, once in the turn post and once in the carrier's own
		// top-level post. A turn the carrier answered omits its text.
		name: "a Buzz frame absorbed into the running turn",
		lines: []string{
			prompt("o1", "p1", 0, "deploy"),
			assistant("m1", "tool_use", 1, nil, tool("Bash")),
			line(map[string]any{"type": "attachment", "uuid": "q1", "timestamp": at(2),
				"attachment": map[string]any{"type": "queued_command", "prompt": envelope, "origin": map[string]any{"kind": "peer", "msg_id": carried}}}),
			user("p1", 3, nil, result("t-Bash", false)),
			assistant("m2", "end_turn", 4, nil, text("Deployed.")),
		},
		events: []string{sessionlog.Opened, sessionlog.Ended},
		posts:  []string{"▶ deploy\n✓ 1 tool (Bash) · 4s"},
	}, {
		// Field, 2026-10-27: a prompt queued with a pasted image is a list of
		// blocks, and the line did not parse. It folds in as a string does.
		name: "a prompt with an image queued during the turn",
		lines: []string{
			prompt("o1", "p1", 0, "deploy"),
			assistant("m1", "tool_use", 1, nil, tool("Bash")),
			line(map[string]any{"type": "attachment", "uuid": "q1", "timestamp": at(2),
				"attachment": map[string]any{"type": "queued_command", "origin": map[string]any{"kind": "human"}, "prompt": []any{text("[Image #20]"),
					map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}}}}}),
			user("p1", 3, nil, result("t-Bash", false)),
			assistant("m2", "end_turn", 4, nil, text("Deployed.")),
		},
		events: []string{sessionlog.Opened, sessionlog.Ended},
		posts:  []string{"▶ deploy\n✓ 1 tool (Bash) · 4s\nDeployed."},
	}, {
		// Review of the mirror: the closing message's later text block
		// replaced its first, so the post lost the answer's start.
		name: "a closing message with two text blocks",
		lines: []string{
			prompt("o1", "p1", 0, "explain"),
			assistant("m1", "end_turn", 1, nil, text("First part.")),
			assistant("m1", "end_turn", 2, nil, thinking()),
			assistant("m1", "end_turn", 3, nil, text("Second part.")),
		},
		events: []string{sessionlog.Ended, sessionlog.Continued, sessionlog.Continued},
		posts:  []string{"▶ explain\n✓ 3s\nFirst part.\nSecond part."},
	}, {
		// Review of the mirror: a task notification with the ended turn's
		// promptId reopened that turn and folded the new turn into its post.
		name: "a task notification after an ended turn",
		lines: []string{
			prompt("o1", "p1", 0, "ship it"),
			assistant("m1", "end_turn", 1, nil, text("Shipped.")),
			user("p1", 5, map[string]any{"isMeta": true, "origin": map[string]any{"kind": "task-notification"}}, text("<task-notification>build finished</task-notification>")),
			assistant("m2", "end_turn", 7, nil, text("The build passed.")),
		},
		events: []string{sessionlog.Ended, sessionlog.Ended},
		posts:  []string{"▶ ship it\n✓ 1s\nShipped.", "▶ background task finished\n✓ 2s\nThe build passed."},
	}, {
		// Review of the mirror: a doorbell turn that took a Buzz frame
		// still showed "AMQ message", so the owner could not find the answer.
		name: "a Buzz frame absorbed into a doorbell turn",
		lines: []string{
			prompt("o1", "p1", 0, harness.Doorbell),
			assistant("m1", "tool_use", 1, nil, tool("Bash")),
			line(map[string]any{"type": "attachment", "uuid": "q1", "timestamp": at(2),
				"attachment": map[string]any{"type": "queued_command", "prompt": envelope, "origin": map[string]any{"kind": "peer", "msg_id": carried}}}),
			user("p1", 3, nil, result("t-Bash", false)),
			assistant("m2", "end_turn", 4, nil, text("Answered.")),
		},
		events: []string{sessionlog.Opened, sessionlog.Ended},
		posts:  []string{"▶ Buzz\n✓ 1 tool (Bash) · 4s"},
	}, {
		name: "an API error end",
		lines: []string{
			prompt("o1", "p1", 0, "hello"),
			assistant("e1", "stop_sequence", 1, map[string]any{"isApiErrorMessage": true}, text("API Error: 529 overloaded")),
		},
		events: []string{sessionlog.Ended},
		posts:  []string{"▶ hello\n✗ error · 1s\nAPI Error: 529 overloaded"},
	}}
	isCarried := func(id string) bool { return id == carried }
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			var st sessionlog.State
			var kinds, order []string
			posts := map[string]string{}
			for _, raw := range row.lines {
				l, ok := claude.ParseTranscriptLine(raw)
				if !ok {
					t.Fatalf("line does not parse: %s", raw)
				}
				var evs []sessionlog.Event
				st, evs = sessionlog.Fold(st, l, isCarried)
				for _, ev := range evs {
					kinds = append(kinds, ev.Kind)
					if _, seen := posts[ev.Turn.ID]; !seen {
						order = append(order, ev.Turn.ID)
					}
					posts[ev.Turn.ID] = Render(ev.Turn)
				}
			}
			if !slices.Equal(kinds, row.events) {
				t.Fatalf("events = %q; want %q", kinds, row.events)
			}
			var got []string
			for _, id := range order {
				got = append(got, posts[id])
			}
			if !slices.Equal(got, row.posts) {
				t.Fatalf("posts =\n%q\nwant\n%q", got, row.posts)
			}
		})
	}
}

// A cut inside a fence must not render the cut note as code.
func TestCutClosesOpenCodeFence(t *testing.T) {
	input := "```go\n" + strings.Repeat("🙂\n", sessionlog.TextMax) + "```\n"
	got := cut(input)
	if !strings.HasSuffix(got, "\n```\n"+cutNote) {
		t.Fatalf("cut does not close the fence before its note: %q", got[len(got)-100:])
	}
	if !utf8.ValidString(got) {
		t.Fatal("cut returned invalid UTF-8")
	}
	if max := sessionlog.TextMax + len("\n```\n"+cutNote); len(got) > max {
		t.Fatalf("cut length = %d, want at most %d", len(got), max)
	}
}

func TestCutDoesNotTreatInlineBackticksAsAFence(t *testing.T) {
	// A backtick fence's info string has no backtick, so a line that starts
	// with a triple-backtick inline span opens no fence.
	for _, line := range []string{"`inline`", "```foo``` and more"} {
		input := line + "\n" + strings.Repeat("x\n", sessionlog.TextMax)
		got := cut(input)
		if !strings.HasSuffix(got, "\n"+cutNote) || strings.HasSuffix(got, "\n```\n"+cutNote) {
			t.Fatalf("cut added a fence after %q: %q", line, got[len(got)-100:])
		}
	}
}

// Review F1: a repeated on switch must not expose a
// protective off to a mirror tick. An unwritable decision timestamp makes the
// old sequence stop after its protective off, without scheduling or sleeps.
func TestRepeatedMirrorOnNeverReadsOff(t *testing.T) {
	t.Setenv(binding.EnvPath, filepath.Join(t.TempDir(), "binding.json"))
	dir, err := DirFor("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := SetMode("alpha", ModeOn); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, switchedFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, switchedFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SetMode("alpha", ModeOn); err == nil {
		t.Fatal("repeated on with an unwritable decision time succeeded")
	}
	if got := ModeOf(dir); got != ModeOn {
		t.Fatalf("failed repeated on switch exposed %s; want on", got)
	}
}

func TestMirrorModeDefaultsOffAndKeepsAStoredChoice(t *testing.T) {
	dir := t.TempDir()
	if got := ModeOf(dir); got != ModeOff {
		t.Fatalf("mode with no stored choice = %s; want %s", got, ModeOff)
	}
	if err := writeMode(dir, ModeOn); err != nil {
		t.Fatal(err)
	}
	if got := ModeOf(dir); got != ModeOn {
		t.Fatalf("stored on mode = %s; want %s", got, ModeOn)
	}
	legacy := t.TempDir()
	if err := os.WriteFile(filepath.Join(legacy, switchedFile), []byte(time.Now().UTC().Format(time.RFC3339)), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ModeOf(legacy); got != ModeOn {
		t.Fatalf("legacy explicit on mode = %s; want %s", got, ModeOn)
	}
}

func TestMirrorModeReadsLegacyPeopleOffAndClearsItOnWrite(t *testing.T) {
	dir := t.TempDir()
	if err := writeMarker(dir, legacyPeopleFile, true); err != nil {
		t.Fatal(err)
	}
	if got := ModeOf(dir); got != ModeOff {
		t.Fatalf("legacy people mode = %s; want off", got)
	}
	if !marker(dir, legacyPeopleFile) {
		t.Fatal("reading legacy people removed its marker")
	}
	if err := writeMode(dir, ModeOn); err != nil {
		t.Fatal(err)
	}
	if marker(dir, legacyPeopleFile) || ModeOf(dir) != ModeOn {
		t.Fatal("the next mode write did not replace legacy people with on")
	}
}

// agent-message-queue-6yqj review: an off decision could install its marker
// after ModeOf's exclusion reads, making legacy switched evidence look like on.
func TestMirrorModeRechecksExclusionsAfterLegacyOn(t *testing.T) {
	for _, exclusion := range []string{offFile, legacyPeopleFile} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, switchedFile), []byte(time.Now().UTC().Format(time.RFC3339)), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := writeMarker(dir, exclusion, true); err != nil {
			t.Fatal(err)
		}
		if got := ModeOf(dir); got != ModeOff {
			t.Fatalf("legacy switched plus %s = %s; want off", exclusion, got)
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, switchedFile), []byte(time.Now().UTC().Format(time.RFC3339)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, offFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := ModeOf(dir); got != ModeOff {
		t.Fatalf("unreadable exclusion marker = %s; want off", got)
	}
}

// agent-message-queue-6yqj review: exposing on before its decision timestamp
// was durable let the same signed decision enable the mirror after a retry.
func TestFailedOnSwitchFencesItsDecision(t *testing.T) {
	t.Setenv(binding.EnvPath, filepath.Join(t.TempDir(), "binding.json"))
	dir, err := DirFor("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, switchedFile), 0o700); err != nil {
		t.Fatal(err)
	}
	decided := time.Now()
	if _, err := setSwitch("alpha", ModeOn, time.Time{}); err == nil {
		t.Fatal("on switch with an unwritable decision time succeeded")
	}
	if got := ModeOf(dir); got != ModeOff {
		t.Fatalf("failed on switch exposed %s; want off", got)
	}
	// CI run 49465777412: Linux observed the protective off mtime just before
	// the decision whose timestamp write failed. Preserve that boundary.
	fence := decided.Add(-time.Nanosecond)
	if err := os.Chtimes(filepath.Join(dir, offFile), fence, fence); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, switchedFile)); err != nil {
		t.Fatal(err)
	}
	applied, err := SwitchMode("alpha", ModeOn, decided)
	if err != nil {
		t.Fatal(err)
	}
	if applied || ModeOf(dir) != ModeOff {
		t.Fatal("the decision whose timestamp write failed enabled on after repair")
	}
}

func TestStampedOffFencesAnOlderSwitchRecord(t *testing.T) {
	t.Setenv(binding.EnvPath, filepath.Join(t.TempDir(), "binding.json"))
	decided := time.Now()
	if err := SetMode("alpha", ModeOff); err != nil {
		t.Fatal(err)
	}
	dir, err := DirFor("alpha")
	if err != nil {
		t.Fatal(err)
	}
	stamp, err := decided.UTC().MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	older, err := decided.Add(-time.Minute).UTC().MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(filepath.Base(dir), switchedFile), older, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(filepath.Base(dir), offFile), stamp, 0o600); err != nil {
		t.Fatal(err)
	}
	applied, err := SwitchMode("alpha", ModeOn, decided)
	if err != nil {
		t.Fatal(err)
	}
	if applied || ModeOf(dir) != ModeOff {
		t.Fatal("the stamped off decision lost to an older switch record")
	}
}

func TestWhitespaceOffRecordFailsClosed(t *testing.T) {
	t.Setenv(binding.EnvPath, filepath.Join(t.TempDir(), "binding.json"))
	if err := SetMode("alpha", ModeOff); err != nil {
		t.Fatal(err)
	}
	dir, err := DirFor("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fsq.WriteStateFile(filepath.Dir(dir), filepath.Join(filepath.Base(dir), offFile), []byte(" "), 0o600); err != nil {
		t.Fatal(err)
	}
	applied, err := SwitchMode("alpha", ModeOn, time.Now().Add(time.Second))
	if err == nil || applied || ModeOf(dir) != ModeOff {
		t.Fatalf("corrupt off record: applied=%v err=%v mode=%s; want refused off", applied, err, ModeOf(dir))
	}
}

// ClearState keeps exactly the files a mode switch writes, so a new mode
// file that ClearState does not know fails here, not as a lost mode.
func TestClearStateKeepsOnlyTheMode(t *testing.T) {
	t.Setenv(binding.EnvPath, filepath.Join(t.TempDir(), "binding.json"))
	names := func(dir string) []string {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range entries {
			out = append(out, e.Name())
		}
		return out
	}
	state := func(dir string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, "posted"), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{"state.json", "progress.json", filepath.Join("posted", "t1.json")} {
			if err := os.WriteFile(filepath.Join(dir, f), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	for _, m := range []Mode{ModeOff, ModeOn} {
		name := "chose-" + string(m)
		if err := SetMode(name, m); err != nil {
			t.Fatal(err)
		}
		chosen, _ := DirFor(name)
		mode := names(chosen)
		state(chosen)
		if err := ClearState(chosen); err != nil {
			t.Fatal(err)
		}
		if got := names(chosen); !slices.Equal(got, mode) || ModeOf(chosen) != m {
			t.Fatalf("left %v, mode %s; want %v, %s", got, ModeOf(chosen), mode, m)
		}
	}

	never, _ := DirFor("beta") // never switched: nothing to keep
	state(never)
	if err := ClearState(never); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(never); !os.IsNotExist(err) {
		t.Fatalf("a directory with no mode stayed: %v", err)
	}
}
