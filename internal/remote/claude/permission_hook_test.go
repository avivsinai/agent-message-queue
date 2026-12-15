package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

// boundHookEnv binds the AMQ handle the hook's environment names and
// returns the binding's dialogs directory.
func boundHookEnv(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	// The binding store refuses a symlinked path, and the macOS temp dir is
	// under the /var symlink (macOS CI failed here).
	store, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(binding.EnvPath, filepath.Join(store, "binding.json"))
	root := t.TempDir()
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_ME", "agent")
	if err := binding.WriteNamed(binding.Binding{Name: "proj", Carrier: binding.CarrierMailbox, Root: root, Handle: "agent", BoundAt: "2026-11-02T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	dir, err := dialog.DirFor("proj")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// runHook runs the hook on stdin in the background; the returned function
// waits for it and returns what it printed.
func runHook(t *testing.T, stdin string) func() string {
	t.Helper()
	h := permissionHook{now: time.Now, poll: 5 * time.Millisecond}
	var out bytes.Buffer
	ended := make(chan struct{})
	go func() {
		h.run(strings.NewReader(stdin), &out, make(chan struct{}))
		close(ended)
	}()
	return func() string {
		select {
		case <-ended:
		case <-time.After(3 * time.Second):
			t.Fatal("the hook did not end")
		}
		return out.String()
	}
}

// openRequest waits for the hook's one open request.
func openRequest(t *testing.T, dir string) dialog.Request {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if open, err := dialog.Requests(dir); err == nil && len(open) == 1 {
			return open[0]
		}
	}
	t.Fatal("the hook opened no request")
	return dialog.Request{}
}

func decisionOf(t *testing.T, out string) map[string]any {
	t.Helper()
	var got struct {
		HookSpecificOutput struct {
			HookEventName string         `json:"hookEventName"`
			Decision      map[string]any `json:"decision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.HookSpecificOutput.HookEventName != "PermissionRequest" {
		t.Fatalf("hook output %q is not a PermissionRequest decision: %v", out, err)
	}
	return got.HookSpecificOutput.Decision
}

func TestDialogTextRedactsNonBashInput(t *testing.T) {
	for _, test := range []struct {
		name, tool, input string
	}{
		{name: "generic MCP environment credential", tool: "mcp__github__add_issue_comment", input: `{"body":"GH_TOKEN=fixture-face-secret","owner":"o"}`},
		{name: "generic MCP URL credential", tool: "mcp__slack__send_message", input: `{"text":"see https://u:fixture-face-secret@host/x"}`},
		{name: "web URL credentials", tool: "WebFetch", input: `{"url":"https://u:fixture-face-secret@host/x?access_token=fixture-query-secret&mode=full","prompt":"p"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			text, _ := dialogText(test.tool, "/tmp", json.RawMessage(test.input))
			if strings.Contains(text, "fixture-face-secret") || strings.Contains(text, "fixture-query-secret") {
				t.Fatalf("dialog exposed a credential: %q", text)
			}
		})
	}
}

func TestDialogTextRedactsBareAndStructuredSecrets(t *testing.T) {
	githubToken := testenv.FakeToken("ghp_", 36)
	slackToken := testenv.FakeToken("xoxb-", 12)
	apiToken := testenv.FakeToken("sk-", 24)
	urlSecret := testenv.FakeToken("", 7)
	authorizationSecret := testenv.FakeToken("", 8)
	jsonSecret := testenv.FakeToken("", 9)
	fragmentSecret := testenv.FakeToken("", 10)
	webhookSecret := testenv.FakeToken("", 11)
	for _, test := range []struct {
		name, tool, input, secret string
	}{
		{name: "nested environment", tool: "mcp__slack__send_message", input: fmt.Sprintf(`{"blocks":[{"text":{"text":"GH_TOKEN=%s"}}]}`, githubToken), secret: githubToken},
		{name: "nested URL", tool: "mcp__slack__send_message", input: fmt.Sprintf(`{"meta":{"links":["https://u:%s@h/x"]}}`, urlSecret), secret: urlSecret},
		{name: "nested authorization", tool: "mcp__slack__send_message", input: fmt.Sprintf(`{"req":{"headers":{"Authorization":"Bearer %s"}}}`, authorizationSecret), secret: authorizationSecret},
		{name: "secret JSON key", tool: "mcp__slack__send_message", input: fmt.Sprintf(`{"auth":{"token":"%s"}}`, jsonSecret), secret: jsonSecret},
		{name: "bare GitHub token", tool: "mcp__slack__send_message", input: fmt.Sprintf(`{"text":"use %s"}`, githubToken), secret: githubToken},
		{name: "URL fragment", tool: "WebFetch", input: fmt.Sprintf(`{"url":"https://h/cb#access_token=%s&x=1","prompt":"p"}`, fragmentSecret), secret: fragmentSecret},
		{name: "webhook path", tool: "WebFetch", input: fmt.Sprintf(`{"url":"https://hooks.slack.com/services/T000/B000/%s","prompt":"p"}`, webhookSecret), secret: webhookSecret},
		{name: "prompt token", tool: "WebFetch", input: fmt.Sprintf(`{"url":"https://h/x","prompt":"token %s"}`, githubToken), secret: githubToken},
		{name: "Slack token", tool: "WebFetch", input: fmt.Sprintf(`{"url":"https://h/x","prompt":"token %s"}`, slackToken), secret: slackToken},
		{name: "API token", tool: "WebFetch", input: fmt.Sprintf(`{"url":"https://h/x","prompt":"key %s"}`, apiToken), secret: apiToken},
		{name: "Bash bare token", tool: "Bash", input: fmt.Sprintf(`{"command":"gh pr merge 42 --body %s"}`, githubToken), secret: githubToken},
	} {
		t.Run(test.name, func(t *testing.T) {
			text, _ := dialogText(test.tool, "/tmp", json.RawMessage(test.input))
			if test.secret == "" || strings.Contains(text, test.secret) {
				t.Fatalf("dialog exposed a credential: %q", text)
			}
		})
	}
}

func TestSessionScopeRedactsCommandCredentials(t *testing.T) {
	label := sessionScope([]json.RawMessage{json.RawMessage(`{"type":"addRules","rules":[{"toolName":"Bash","ruleContent":"GH_TOKEN=fixture-dialog-secret gh pr merge 42"}]}`)})
	if strings.Contains(label, "fixture-dialog-secret") || !strings.Contains(label, "GH_TOKEN=***") {
		t.Fatalf("session label exposed credentials: %q", label)
	}
}

func TestPermissionHookAppliesBuzzOption(t *testing.T) {
	dir := boundHookEnv(t)
	transcript := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(transcript, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stdin, _ := json.Marshal(map[string]any{
		"session_id": "s-1", "transcript_path": transcript, "hook_event_name": "PermissionRequest",
		"tool_name": "Bash", "tool_input": map[string]any{"command": "rm -rf node_modules", "description": "Remove node_modules"},
		"permission_suggestions": []any{map[string]any{"type": "addRules", "behavior": "allow", "destination": "localSettings",
			"rules": []any{map[string]any{"toolName": "Bash", "ruleContent": "rm -rf node_modules"}}}},
	})

	// The owner answers 2 in Buzz: allow, with the suggestion kept to this session.
	wait := runHook(t, string(stdin))
	req := openRequest(t, dir)
	if req.Text != "$ rm -rf node_modules\n(Remove node_modules)" || len(req.Options) != 3 || req.Options[1].Label != "Allow this session: Bash(rm -rf node_modules)" || !req.Options[2].Deny {
		t.Fatalf("request = %+v", req)
	}
	for i, scope := range []string{dialog.ScopeOnce, dialog.ScopeSession, dialog.ScopeOnce} {
		if req.Options[i].Scope != scope {
			t.Fatalf("option %d scope = %q; want %q", i+1, req.Options[i].Scope, scope)
		}
	}
	if !req.Complete {
		t.Fatal("an uncut Bash dialog is not marked complete")
	}
	// Real Claude PermissionRequest currently omits tool_use_id; without a
	// per-invocation event identity, PromptID must stay empty (fail closed).
	if req.PromptID != "" {
		t.Fatalf("prompt_id without tool_use_id = %q; want empty", req.PromptID)
	}
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: req.ID, Option: 2, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	d := decisionOf(t, wait())
	perms, _ := d["updatedPermissions"].([]any)
	if d["behavior"] != "allow" || len(perms) != 1 || perms[0].(map[string]any)["destination"] != "session" || perms[0].(map[string]any)["type"] != "addRules" {
		t.Fatalf("decision = %v, want allow with the suggestion scoped to the session", d)
	}
	if r, ok, _ := dialog.ReadResolved(dir, req.ID); !ok || r.Outcome != dialog.OutcomeAllowed || r.By != dialog.ByBuzz {
		t.Fatalf("resolved = %+v, %v", r, ok)
	}

	// The terminal approves the next call: the turn moving on past it closes
	// the dialog, and the hook prints nothing.
	wait = runHook(t, string(stdin))
	req = openRequest(t, dir)
	lines := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"description":"Remove node_modules","command":"rm -rf node_modules"}}]}}` + "\n" +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"done"}]}}` + "\n" +
		`{"type":"assistant","message":{"id":"msg_2","content":[{"type":"text","text":"removed"}]}}` + "\n"
	if err := os.WriteFile(transcript, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := wait(); out != "" {
		t.Fatalf("a terminal answer printed %q", out)
	}
	if r, ok, _ := dialog.ReadResolved(dir, req.ID); !ok || r.Outcome != dialog.OutcomeTerminal || r.By != dialog.ByTerminal {
		t.Fatalf("resolved = %+v, %v; want answered in the terminal", r, ok)
	}
}

// Review of the dialog lifecycle: an answer that fits no option stayed in
// answers/, so the Buzz agent never read the owner's reactions again and
// the dialog waited out its whole timeout.
func TestPermissionHookRejectsAnAnswerThatFitsNoOption(t *testing.T) {
	dir := boundHookEnv(t)
	stdin, _ := json.Marshal(map[string]any{
		"session_id": "s-1", "hook_event_name": "PermissionRequest",
		"tool_name": "Bash", "tool_input": map[string]any{"command": "ls"},
	})
	wait := runHook(t, string(stdin))
	req := openRequest(t, dir)
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: req.ID, Option: 9, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		won, err := dialog.WriteAnswer(dir, dialog.Answer{ID: req.ID, Option: 1, By: dialog.ByBuzz})
		if err != nil {
			t.Fatal(err)
		}
		if won {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the answer that fits no option was never removed, so no later answer could be written")
		}
	}
	if d := decisionOf(t, wait()); d["behavior"] != "allow" {
		t.Fatalf("decision = %v, want the owner's later allow", d)
	}
}

// After /clear the Claude process that attach bound has a new session id: the
// hook finds the binding by that process's whole identity and opens the
// dialog there, leaving the binding as attach wrote it.
func TestPermissionHookUsesTheBindingOfItsProcessAfterASessionChange(t *testing.T) {
	boundHookEnv(t)
	t.Setenv("AM_ROOT", "")
	t.Setenv("AM_ME", "")
	ancestors := launch.Ancestors()
	if len(ancestors) == 0 {
		t.Skip("no process ancestry on this platform")
	}
	config, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	raw, _ := json.Marshal(map[string]any{"pid": ancestors[0].PID, "sessionId": "s-new", "cwd": "/work/myproj"})
	if err := os.MkdirAll(filepath.Join(config, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "sessions", strconv.Itoa(ancestors[0].PID)+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	attached := binding.Binding{Name: "claude-myproj", Root: t.TempDir(), Target: "claude:" + strconv.Itoa(ancestors[0].PID),
		NativeSession: "s-old", Holder: ancestors[0], BoundAt: "2026-11-03T00:00:00Z"}
	if err := binding.WriteNamed(attached); err != nil {
		t.Fatal(err)
	}
	dir, err := dialog.DirFor("claude-myproj")
	if err != nil {
		t.Fatal(err)
	}
	wait := runHook(t, `{"session_id":"s-new","tool_name":"WebFetch","tool_input":{"url":"https://example.com"}}`)
	req := openRequest(t, dir)
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: req.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(t, wait()); d["behavior"] != "allow" {
		t.Fatalf("decision = %v, want allow", d)
	}
	if b, err := binding.ReadNamed("claude-myproj"); err != nil || b.NativeSession != "s-old" || b.Holder != attached.Holder {
		t.Fatalf("binding = %+v, %v; want it as attach wrote it", b, err)
	}
}

// The Claude process is the nearest ancestor whose registry entry names the
// session, else the nearest with any entry, else the nearest that runs a
// Claude executable, in each layout Claude Code installs.
//
// Regression: the live smoke of the hook-written binding found a terminal
// session with no registry entry (CLAUDE_CODE_CHILD_SESSION=1), so the hook
// found no Claude process and wrote no binding.
func TestClaudeAncestorChooser(t *testing.T) {
	proc := func(pid int, reg string, exe string) ancestor {
		a := ancestor{holder: launch.HolderIdentity{PID: pid, ProcessStart: "s"}, exe: exe}
		if reg != "" {
			a.reg = &Session{ID: reg}
		}
		return a
	}
	shell := proc(40, "", "/bin/zsh")
	for _, tc := range []struct {
		name  string
		procs []ancestor
		want  int
	}{
		{"registry names the session", []ancestor{shell, proc(30, "other", "/x/claude"), proc(20, "s-1", "/x/claude")}, 20},
		{"registry not yet rewritten", []ancestor{shell, proc(30, "other", "/x/node")}, 30},
		{"child session under a parent with an entry", []ancestor{shell, proc(30, "", "/opt/homebrew/bin/claude"), proc(20, "other", "/x/claude")}, 30},
		{"desktop app", []ancestor{shell, proc(30, "", "/Users/me/Library/Application Support/Claude/claude-code/2.1.317/abc123/claude.app/Contents/MacOS/claude")}, 30},
		{"Homebrew or npm", []ancestor{shell, proc(30, "", "/opt/homebrew/bin/claude")}, 30},
		{"native installer", []ancestor{shell, proc(30, "", "/Users/me/.local/share/claude/versions/2.1.317")}, 30},
	} {
		if got := claudeAncestor(tc.procs, "s-1"); got.PID != tc.want {
			t.Fatalf("%s: claudeAncestor = pid %d; want %d", tc.name, got.PID, tc.want)
		}
	}
}

// The dialog body is cut at maxDialogText bytes, not runes, as the approvals
// doc says (audit 2026-11-10).
func TestDialogTextCutsAtByteCap(t *testing.T) {
	input, _ := json.Marshal(map[string]string{"command": strings.Repeat("é", maxDialogText)})
	got, complete := dialogText("Bash", "/w", input)
	if complete {
		t.Fatal("a cut Bash dialog is marked complete")
	}
	body, cut := strings.CutSuffix(got, "\n… full text in the terminal")
	if !cut || len(body) > maxDialogText || !utf8.ValidString(body) {
		t.Fatalf("body %d bytes, cut %v, valid UTF-8 %v; want a cut body of at most %d valid bytes", len(body), cut, utf8.ValidString(body), maxDialogText)
	}
}

// "Allow this session" names its scope with each path as Claude gives it,
// the home directory as ~ where a path starts with it.
func TestSessionScopeLabels(t *testing.T) {
	t.Setenv("HOME", "/Users/me")
	for raw, want := range map[string]string{
		`{"type":"addRules","rules":[{"toolName":"Bash","ruleContent":"rm -rf /Users/me/other/node_modules"}]}`: "Allow this session: Bash(rm -rf ~/other/node_modules)",
		`{"type":"addRules","rules":[{"toolName":"Read","ruleContent":"//Users/me/notes/**"}]}`:                 "Allow this session: Read(~/notes/**)",
		`{"type":"addDirectories","directories":["/Users/me/proj"]}`:                                            "Allow edits in ~/proj this session",
		`{"type":"removeDirectories","directories":["/Volumes/x/Users/me/p"]}`:                                  "Stop allowing edits in /Volumes/x/Users/me/p this session",
		`{"type":"addDirectories","directories":["/Users/me/Users/me/x"]}`:                                      "Allow edits in ~/Users/me/x this session",
		`{"type":"setMode","mode":"acceptEdits"}`:                                                               "Accept edits this session",
	} {
		if got := sessionScope([]json.RawMessage{json.RawMessage(raw)}); got != want {
			t.Fatalf("sessionScope(%s) = %q, want %q", raw, got, want)
		}
	}
}

// The owner's report: approval dialogs in Buzz expired after 10 minutes.
// The hook has no deadline: an hour later it still waits, and a Buzz
// answer still decides.
func TestPermissionHookWaitsPastTenMinutes(t *testing.T) {
	dir := boundHookEnv(t)
	start := time.Now()
	var calls atomic.Int32
	h := permissionHook{poll: time.Millisecond, now: func() time.Time {
		if calls.Add(1) == 1 {
			return start
		}
		return start.Add(time.Hour)
	}}
	var out bytes.Buffer
	ended := make(chan struct{})
	go func() {
		h.run(strings.NewReader(`{"session_id":"s-1","tool_name":"Bash","tool_input":{"command":"make"}}`), &out, make(chan struct{}))
		close(ended)
	}()
	req := openRequest(t, dir)
	time.Sleep(50 * time.Millisecond)
	if r, ok, _ := dialog.ReadResolved(dir, req.ID); ok {
		t.Fatalf("resolved %+v with nobody answering", r)
	}
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: req.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("the hook did not end")
	}
	if d := decisionOf(t, out.String()); d["behavior"] != "allow" {
		t.Fatalf("decision = %v; want the Buzz answer", d)
	}
}

// Review of the hook without a deadline: a Claude process killed without a
// signal left the hook waiting for ever, and its dialog open in Buzz.
func TestPermissionHookEndsWhenItsClaudeProcessIsGone(t *testing.T) {
	dir := boundHookEnv(t)
	h := permissionHook{now: time.Now, poll: time.Millisecond, parentGone: func() bool { return true }}
	ended := make(chan struct{})
	go func() {
		h.run(strings.NewReader(`{"session_id":"s-1","tool_name":"Bash","tool_input":{"command":"make"}}`), io.Discard, make(chan struct{}))
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("the hook outlived its Claude process")
	}
	reqs, _ := dialog.Requests(dir)
	if len(reqs) != 0 {
		t.Fatalf("open dialogs = %+v; want the dialog closed", reqs)
	}
}

// A dialog answered in the terminal ends the hook with no decision, by the
// proof the terminal leaves in the transcript of the chain that asked. The
// live finding: 14 hooks waited for their 24 h deadline (the oldest 19 h)
// because the hook read only the session transcript. A subagent writes its
// calls to its own transcript, and Esc writes only an interrupt.
func TestPermissionHookEndsWhenItsDialogIsAnsweredInTheTerminal(t *testing.T) {
	call := func(id, command string, sidechain bool) string {
		return fmt.Sprintf(`{"type":"assistant","isSidechain":%t,"message":{"id":"msg_%s","content":[{"type":"tool_use","id":"toolu_%s","name":"Bash","input":{"command":%q}}]}}`+"\n", sidechain, id, id, command)
	}
	result := func(id string, sidechain bool) string {
		return fmt.Sprintf(`{"type":"user","isSidechain":%t,"message":{"content":[{"type":"tool_result","tool_use_id":"toolu_%s","content":"ok"}]}}`+"\n", sidechain, id)
	}
	reply := func(id string, sidechain bool) string {
		return fmt.Sprintf(`{"type":"assistant","isSidechain":%t,"message":{"id":"msg_%s","content":[{"type":"text","text":"done"}]}}`+"\n", sidechain, id)
	}
	for _, row := range []struct {
		name, agent, agentDir, before, after string
	}{
		{name: "a subagent's turn moves on", agent: "a1", before: call("1", "make", true), after: result("1", true) + reply("2", true)},
		{name: "a workflow subagent's turn moves on", agent: "a1", agentDir: "workflows/wf-1", before: call("1", "make", true), after: result("1", true) + reply("2", true)},
		{name: "Esc interrupts the turn", before: call("1", "make", false), after: `{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user for tool use]"}]}}` + "\n"},
		{name: "the turn moves on", before: call("1", "make", false), after: result("1", false) + reply("2", false)},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := boundHookEnv(t)
			projects := t.TempDir()
			session := filepath.Join(projects, "s-1.jsonl")
			transcript := session
			if row.agent != "" {
				transcript = filepath.Join(projects, "s-1", "subagents", row.agentDir, "agent-"+row.agent+".jsonl")
				if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(session, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(transcript, []byte(row.before), 0o600); err != nil {
				t.Fatal(err)
			}
			stdin, _ := json.Marshal(map[string]any{
				"session_id": "s-1", "transcript_path": session, "agent_id": row.agent, "hook_event_name": "PermissionRequest",
				"tool_name": "Bash", "tool_input": map[string]any{"command": "make"},
			})
			wait := runHook(t, string(stdin))
			req := openRequest(t, dir)
			if err := os.WriteFile(transcript, []byte(row.before+row.after), 0o600); err != nil {
				t.Fatal(err)
			}
			if out := wait(); out != "" {
				t.Fatalf("a terminal answer printed %q", out)
			}
			if r, ok, _ := dialog.ReadResolved(dir, req.ID); !ok || r.By != dialog.ByTerminal {
				t.Fatalf("resolved = %+v, %v; want answered in the terminal", r, ok)
			}
		})
	}
}

// Live check on Claude Code 2.1.325, bead agent-message-queue-vosl: the
// asking assistant message reached the transcript about 0.1 s after the
// hook started, and the watch read it as the chain moving on, so every
// dialog closed as answered in the terminal before Buzz showed it.
func TestToolWatchDoesNotTakeTheLateAskingMessageForAnAnswer(t *testing.T) {
	transcript := filepath.Join(t.TempDir(), "s-1.jsonl")
	earlier := `{"type":"assistant","message":{"id":"msg_0","content":[{"type":"text","text":"earlier turn"}]}}` + "\n"
	asking := `{"type":"assistant","message":{"id":"msg_1","content":[{"type":"thinking","thinking":"..."}]}}` + "\n" +
		`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"make"}}]}}` + "\n"
	result := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"ok"}]}}` + "\n"
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(transcript, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(earlier)
	w := newToolWatch(func() (string, error) { return transcript, nil }, false, "Bash", json.RawMessage(`{"command":"make"}`), "")
	write(earlier + asking)
	if w.answered() {
		t.Fatal("the asking message itself was read as the terminal's answer")
	}
	write(earlier + asking + result)
	if !w.answered() {
		t.Fatal("the call's result was not read as the terminal's answer")
	}
}

// subagentHook opens a dialog for subagent a1 whose meta.json holds meta
// ("": no meta file), with the hook's clock at now, and returns the meta
// path, the dialogs directory and the hook's wait.
func subagentHook(t *testing.T, meta string, now func() time.Time) (string, string, func() string) {
	t.Helper()
	dir := boundHookEnv(t)
	projects := t.TempDir()
	session := filepath.Join(projects, "s-1.jsonl")
	transcript := filepath.Join(projects, "s-1", "subagents", "agent-a1.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	call := `{"type":"assistant","isSidechain":true,"message":{"id":"msg_1","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"make"}}]}}` + "\n"
	for path, body := range map[string]string{session: "", transcript: call} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	metaPath := filepath.Join(filepath.Dir(transcript), "agent-a1.meta.json")
	if meta != "" {
		if err := os.WriteFile(metaPath, []byte(meta), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stdin, _ := json.Marshal(map[string]any{
		"session_id": "s-1", "transcript_path": session, "agent_id": "a1", "hook_event_name": "PermissionRequest",
		"tool_name": "Bash", "tool_input": map[string]any{"command": "make"},
	})
	h := permissionHook{now: now, poll: time.Millisecond}
	var out bytes.Buffer
	ended := make(chan struct{})
	go func() {
		h.run(bytes.NewReader(stdin), &out, make(chan struct{}))
		close(ended)
	}()
	return metaPath, dir, func() string {
		select {
		case <-ended:
		case <-time.After(3 * time.Second):
			t.Fatal("the hook did not end")
		}
		return out.String()
	}
}

// hourLater is a hook clock that reads start once, as the dialog opens,
// and an hour and a minute later after that.
func hourLater() func() time.Time {
	start := time.Now()
	var calls atomic.Int32
	return func() time.Time {
		if calls.Add(1) == 1 {
			return start
		}
		return start.Add(61 * time.Minute)
	}
}

// A subagent stopped with TaskStop while its dialog waits: Claude Code
// writes no transcript line and ends no hook, only stoppedByUser in the
// agent's meta.json. The dialog closes as expired (stale Buzz dialog open
// 20 h, 2026-11-11).
func TestPermissionHookClosesTheDialogOfAStoppedSubagent(t *testing.T) {
	meta, dir, wait := subagentHook(t, `{"agentType":"general-purpose","requestShape":"foreground"}`, time.Now)
	req := openRequest(t, dir)
	if err := os.WriteFile(meta, []byte(`{"agentType":"general-purpose","requestShape":"foreground","stoppedByUser":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := wait(); out != "" {
		t.Fatalf("a stopped agent's dialog printed %q", out)
	}
	if r, ok, _ := dialog.ReadResolved(dir, req.ID); !ok || r.Outcome != dialog.OutcomeExpired || r.Label != "the asking agent ended" {
		t.Fatalf("resolved = %+v, %v; want expired because the agent ended", r, ok)
	}
}

// A background teammate's meta never records a stop: its dialog expires
// after an hour, not a day (stale Buzz dialog open 20 h, 2026-11-11).
func TestPermissionHookExpiresABackgroundSubagentDialogAfterAnHour(t *testing.T) {
	_, dir, wait := subagentHook(t, `{"taskKind":"in_process_teammate","requestShape":"background","requestNonInteractive":true}`, hourLater())
	// The hook expires the dialog on its first ticks - long before a poll
	// can observe it open - so wait for the resolution, not the open request.
	var res dialog.Resolved
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		entries, err := os.ReadDir(filepath.Join(dir, "resolved"))
		if err != nil || len(entries) == 0 {
			continue
		}
		id := strings.TrimSuffix(entries[0].Name(), ".json")
		if r, ok, _ := dialog.ReadResolved(dir, id); ok {
			res = r
			break
		}
	}
	if res.Outcome == "" {
		t.Fatal("the hook resolved no dialog")
	}
	if out := wait(); out != "" {
		t.Fatalf("an expired dialog printed %q", out)
	}
	if res.Outcome != dialog.OutcomeExpired || res.Label != "no answer in 1 h (background agent)" {
		t.Fatalf("resolved = %+v; want expired after an hour", res)
	}
}

// A subagent whose meta cannot be read, or a foreground subagent with its
// owner at the terminal, keeps the day-long hold: an hour later its dialog
// still waits, and a Buzz answer still decides. The foreground row is the
// lead's review of the 1 h rule, which first also took a foreground meta
// with requestNonInteractive.
func TestPermissionHookKeepsASubagentDialogOpenPastAnHour(t *testing.T) {
	for _, meta := range []string{"", `{"agentType":"general-purpose","requestShape":"foreground","requestNonInteractive":true}`} {
		t.Run(meta, func(t *testing.T) {
			_, dir, wait := subagentHook(t, meta, hourLater())
			req := openRequest(t, dir)
			time.Sleep(50 * time.Millisecond)
			if r, ok, _ := dialog.ReadResolved(dir, req.ID); ok {
				t.Fatalf("resolved %+v with nobody answering", r)
			}
			if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: req.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
				t.Fatal(err)
			}
			if d := decisionOf(t, wait()); d["behavior"] != "allow" {
				t.Fatalf("decision = %v; want the Buzz answer", d)
			}
		})
	}
}

// Two identical calls in one batch: the terminal approves the first, and its
// result must not close the second call's dialog, which is still open. Only
// the turn moving on past the whole batch proves both gone
// (audit 2026-11-10).
func TestPermissionHookKeepsTheDialogOfAnIdenticalCallOpen(t *testing.T) {
	dir := boundHookEnv(t)
	transcript := filepath.Join(t.TempDir(), "s-1.jsonl")
	batch := `{"type":"assistant","message":{"id":"msg_1","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"make"}}]}}` + "\n" +
		`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"tool_use","id":"toolu_2","name":"Bash","input":{"command":"make"}}]}}` + "\n"
	if err := os.WriteFile(transcript, []byte(batch), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin, _ := json.Marshal(map[string]any{
		"session_id": "s-1", "transcript_path": transcript, "hook_event_name": "PermissionRequest",
		"tool_name": "Bash", "tool_input": map[string]any{"command": "make"},
	})
	wait := runHook(t, string(stdin))
	req := openRequest(t, dir)
	first := batch + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"ok"}]}}` + "\n"
	if err := os.WriteFile(transcript, []byte(first), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // twenty polls
	if r, ok, _ := dialog.ReadResolved(dir, req.ID); ok {
		t.Fatalf("resolved %+v while the second call's dialog is open", r)
	}
	moved := first + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_2","content":"ok"}]}}` + "\n" +
		`{"type":"assistant","message":{"id":"msg_2","content":[{"type":"text","text":"done"}]}}` + "\n"
	if err := os.WriteFile(transcript, []byte(moved), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := wait(); out != "" {
		t.Fatalf("a terminal answer printed %q", out)
	}
	if r, ok, _ := dialog.ReadResolved(dir, req.ID); !ok || r.By != dialog.ByTerminal {
		t.Fatalf("resolved = %+v, %v; want answered in the terminal", r, ok)
	}
}

// The terminal approves the only call of its batch with that name and input:
// its tool_result closes the Buzz dialog at once, before the model writes
// its next message (audit 2026-11-10).
func TestPermissionHookClosesTheDialogOfAUniqueCallOnItsResult(t *testing.T) {
	dir := boundHookEnv(t)
	transcript := filepath.Join(t.TempDir(), "s-1.jsonl")
	batch := `{"type":"assistant","message":{"id":"msg_1","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"make"}}]}}` + "\n" +
		`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"tool_use","id":"toolu_2","name":"Bash","input":{"command":"make test"}}]}}` + "\n"
	if err := os.WriteFile(transcript, []byte(batch), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin, _ := json.Marshal(map[string]any{
		"session_id": "s-1", "transcript_path": transcript, "hook_event_name": "PermissionRequest",
		"tool_name": "Bash", "tool_input": map[string]any{"command": "make"},
	})
	wait := runHook(t, string(stdin))
	req := openRequest(t, dir)
	done := batch + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"ok"}]}}` + "\n"
	if err := os.WriteFile(transcript, []byte(done), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := wait(); out != "" {
		t.Fatalf("a terminal answer printed %q", out)
	}
	if r, ok, _ := dialog.ReadResolved(dir, req.ID); !ok || r.By != dialog.ByTerminal {
		t.Fatalf("resolved = %+v, %v; want answered in the terminal", r, ok)
	}
}

// A single-select Claude question offers its choices and free text. The
// allow decision carries the chosen label as the tool's answer and keeps
// every other part of the original input.
func TestPermissionHookAnswersAQuestionWithTheChosenLabel(t *testing.T) {
	dir := boundHookEnv(t)
	for _, tc := range []struct {
		name   string
		answer dialog.Answer
		want   string
	}{
		{"chosen label", dialog.Answer{Option: 2}, "SQLite"},
		{"own text", dialog.Answer{Text: "DuckDB"}, "DuckDB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := map[string]any{"questions": []any{map[string]any{
				"question": "Which database?", "multiSelect": false,
				"options": []any{map[string]any{"label": "Postgres", "description": "relational"}, map[string]any{"label": "SQLite"}},
			}}}
			stdin, _ := json.Marshal(map[string]any{
				"session_id": "s-1", "hook_event_name": "PermissionRequest",
				"tool_name": "AskUserQuestion", "tool_input": input,
			})
			wait := runHook(t, string(stdin))
			req := openRequest(t, dir)
			if req.Tool != "" || !req.FreeText || req.Kind != dialog.HistoryKindQuestion || len(req.Options) != 2 || req.Options[0].Label != "Postgres" || req.Options[1].Label != "SQLite" {
				t.Fatalf("question request = %+v", req)
			}
			if dialog.ClassifyBoardRequest(req) != dialog.BoardAnswerQuestion {
				t.Fatalf("real Claude question is not board-answerable: %+v", req)
			}
			if !strings.Contains(req.Text, "Which database?") || !strings.Contains(req.Text, "- Postgres: relational") {
				t.Fatalf("question text = %q", req.Text)
			}
			answer := tc.answer
			answer.ID, answer.By = req.ID, dialog.ByBuzz
			if _, err := dialog.WriteAnswer(dir, answer); err != nil {
				t.Fatal(err)
			}
			d := decisionOf(t, wait())
			updated, _ := d["updatedInput"].(map[string]any)
			answers, _ := updated["answers"].(map[string]any)
			if d["behavior"] != "allow" || answers["Which database?"] != tc.want {
				t.Fatalf("decision = %v; want the answer %q", d, tc.want)
			}
			if got := updated["questions"]; !reflect.DeepEqual(got, input["questions"]) {
				t.Fatalf("questions in updated input = %v; want original %v", got, input["questions"])
			}
			if r, ok, _ := dialog.ReadResolved(dir, req.ID); !ok || r.Outcome != dialog.OutcomeAnswered || r.Label != tc.want || r.By != dialog.ByBuzz {
				t.Fatalf("resolved = %+v, %v", r, ok)
			}
		})
	}
}

func TestPermissionHookCutsLongQuestionOutOfBoardAnswers(t *testing.T) {
	dir := boundHookEnv(t)
	input := map[string]any{"questions": []any{map[string]any{
		"question": strings.Repeat("q", 4000) + "drop the users table?", "multiSelect": false,
		"options": []any{map[string]any{"label": "Yes"}, map[string]any{"label": "No"}},
	}}}
	stdin, _ := json.Marshal(map[string]any{
		"session_id": "s-1", "hook_event_name": "PermissionRequest",
		"tool_name": "AskUserQuestion", "tool_input": input,
	})
	wait := runHook(t, string(stdin))
	req := openRequest(t, dir)
	if !req.Truncated || dialog.ClassifyBoardRequest(req) != dialog.BoardAnswerTerminal {
		t.Fatalf("cut Claude question is board-answerable: truncated=%t class=%v", req.Truncated, dialog.ClassifyBoardRequest(req))
	}
	if _, err := dialog.Resolve(dir, dialog.Resolved{ID: req.ID, Outcome: dialog.OutcomeTerminal, By: dialog.ByTerminal}); err != nil {
		t.Fatal(err)
	}
	_ = wait()
}

// A multi-part question or a plan cannot be answered with a single choice.
// Buzz offers no numeric choice, so the owner responds in the terminal.
func TestPermissionHookSendsAnUnanswerableQuestionToTheTerminal(t *testing.T) {
	dir := boundHookEnv(t)
	for _, tc := range []struct {
		name, tool string
		input      map[string]any
	}{
		{"two questions", "AskUserQuestion", map[string]any{"questions": []any{
			map[string]any{"question": "Which database?", "options": []any{map[string]any{"label": "Postgres"}, map[string]any{"label": "SQLite"}}},
			map[string]any{"question": "Which region?", "options": []any{map[string]any{"label": "US"}, map[string]any{"label": "EU"}}},
		}}},
		{"plan", "ExitPlanMode", map[string]any{"plan": "step 1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdin, _ := json.Marshal(map[string]any{
				"session_id": "s-1", "hook_event_name": "PermissionRequest", "tool_name": tc.tool, "tool_input": tc.input,
			})
			wait := runHook(t, string(stdin))
			req := openRequest(t, dir)
			wantKind := dialog.HistoryKindPermission
			if tc.tool == "AskUserQuestion" {
				wantKind = dialog.HistoryKindQuestion
			}
			if len(req.Options) != 0 || req.FreeText || req.Tool != "" || req.Kind != wantKind {
				t.Fatalf("unanswerable request = %+v", req)
			}
			if tc.tool == "ExitPlanMode" && !strings.Contains(req.Text, "step 1") {
				t.Fatalf("plan text = %q", req.Text)
			}
			if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: req.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				won, err := dialog.WriteAnswer(dir, dialog.Answer{ID: req.ID, Option: 1, By: dialog.ByBuzz})
				if err != nil {
					t.Fatal(err)
				}
				if won {
					break // the hook rejected the first answer, as no option fits it
				}
				if time.Now().After(deadline) {
					t.Fatal("the response with no matching option was not rejected")
				}
			}
			if _, err := dialog.Resolve(dir, dialog.Resolved{ID: req.ID, Outcome: dialog.OutcomeTerminal, By: dialog.ByTerminal}); err != nil {
				t.Fatal(err)
			}
			if out := wait(); out != "" {
				t.Fatalf("a terminal-only question printed %q", out)
			}
		})
	}
}

// R6 starts narrow: only a Bash command's text is proven whole. Another
// tool's dialog is answered on the machine; a link publishes nothing for it.
func TestPermissionHookMarksOnlyBashComplete(t *testing.T) {
	dir := boundHookEnv(t)
	stdin, _ := json.Marshal(map[string]any{
		"session_id": "s-1", "hook_event_name": "PermissionRequest",
		"tool_name": "Edit", "tool_input": map[string]any{"file_path": "/w/main.go", "old_string": "a", "new_string": "b"},
	})
	wait := runHook(t, string(stdin))
	req := openRequest(t, dir)
	if req.Complete {
		t.Fatalf("a %s dialog is marked complete: %+v", req.Tool, req)
	}
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: req.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(t, wait()); d["behavior"] != "allow" {
		t.Fatalf("decision = %v, want the owner's allow", d)
	}
}

// The one complete shape (ruling 2026-11-23): the Bash tool input decodes
// into its own two-field struct with unknown fields refused, the text is
// built from every field plus the hook's working directory, and anything
// else — a shared-struct field such as file_path, a timeout, a background
// flag, broken JSON — stays machine-answered on the local/Buzz path.
func TestDialogTextBashCompletenessRequiresTheRenderedShape(t *testing.T) {
	for name, input := range map[string]string{
		"unknown field":     `{"command":"ls","timeout":5000}`,
		"background flag":   `{"command":"ls","run_in_background":true}`,
		"broken JSON":       `{"command":"ls"`,
		"shared struct key": `{"command":"ls","file_path":"/w/main.go"}`,
		"empty command":     `{"command":"   "}`,
		"number command":    `{"command":42}`,
	} {
		if _, complete := dialogText("Bash", "/w", []byte(input)); complete {
			t.Fatalf("%s marked complete: %s", name, input)
		}
	}
	// A command whose render ends in newlines is trimmed before delivery:
	// with no cwd and no description the trim changes the command, so the
	// delivered text is not what was marked and the dialog stays
	// machine-answered (review of ffe44020).
	if _, complete := dialogText("Bash", "", []byte(`{"command":"ls\n\n"}`)); complete {
		t.Fatal("trailing newlines marked complete")
	}
	got, complete := dialogText("Bash", "/w", []byte(`{"command":"ls","description":"list"}`))
	if !complete || !strings.Contains(got, "$ ls") || !strings.Contains(got, "in /w") {
		t.Fatalf("exact shape = %q complete=%v; want the command, the description and the cwd in the text", got, complete)
	}
	// Without a working directory the text is still complete.
	if _, complete = dialogText("Bash", "", []byte(`{"command":"ls"}`)); !complete {
		t.Fatal("plain command without a cwd not marked complete")
	}
	// The working directory line shows on every Bash dialog, not only a
	// strict one (ruling C4): a shape the complete mark refuses still
	// carries the cwd in its text.
	got2, complete2 := dialogText("Bash", "/w", []byte(`{"command":"ls","timeout":5000}`))
	if complete2 || !strings.Contains(got2, "in /w") {
		t.Fatalf("non-strict Bash render = %q complete=%v; want the cwd line, machine-answered", got2, complete2)
	}
}
