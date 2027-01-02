package board

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type publicExecProject struct {
	dir, base, binDir string
}

// These commands must execute correctly, not only parse. Each runs from a
// subfolder with all parent routing variables poisoned.
func TestPublicSessionCommandsExecuteAgainstTheirOwnQueue(t *testing.T) {
	exe := sharedExecBinary(t, "amq")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	// agent-message-queue-6zyj: keep the foreign cwd below the isolated HOME,
	// away from project .amqrc files above the host's temporary directory.

	t.Run("bead actions", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		p := newPublicExecProject(t, exe, "s1", "s2")
		p.binDir = t.TempDir()
		if err := os.Symlink(exe, filepath.Join(p.binDir, "amq")); err != nil {
			t.Fatal(err)
		}
		bd := "#!/bin/sh\nprintf 'pwd=%s\\nroot=%s\\nactor=%s\\nbeads_dir=%s\\nbeads_db=%s\\n' \"$PWD\" \"${AM_ROOT-}\" \"${AM_ME-}\" \"${BEADS_DIR-}\" \"${BEADS_DB-}\"\nprintf 'arg=%s\\n' \"$@\"\n"
		if err := os.WriteFile(filepath.Join(p.binDir, "bd"), []byte(bd), 0o700); err != nil {
			t.Fatal(err)
		}
		known := map[string]string{"demo-r1": "open"}
		sessionRoot := filepath.Join(p.base, "s1")
		canonicalSessionRoot, err := filepath.EvalSymlinks(sessionRoot)
		if err != nil {
			t.Fatal(err)
		}
		canonicalProject, err := filepath.EvalSymlinks(p.dir)
		if err != nil {
			t.Fatal(err)
		}
		privateDB := filepath.Join(p.dir, "private\n\u0085", "grandparent", "beads.db")
		item := Item{Ref: Ref{Kind: RefBead, ID: "demo-r1"}, Namespace: privateDB}
		show, showOK := ShowBeadProject(sessionRoot, "s1", item, privateDB, known)
		claim, claimOK := ClaimBeadProject(sessionRoot, "s1", item, privateDB, known)
		if !showOK || !claimOK {
			t.Fatal("project bead actions are unavailable")
		}
		actions := []struct {
			name, wantArg string
			action        Action
		}{{name: "show", wantArg: "arg=show\n", action: show}, {name: "claim", wantArg: "arg=update\n", action: claim}}
		for _, tc := range actions {
			for _, value := range append([]string{tc.action.Command}, tc.action.Argv...) {
				if strings.Contains(value, p.dir) || strings.Contains(value, privateDB) {
					t.Fatalf("public bead action exposes its project or database: %+v", tc.action)
				}
			}
		}
		foreign := filepath.Join(home, "foreign")
		rawConfig, err := json.Marshal(map[string]string{"root": p.base})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".amqrc"), rawConfig, 0o600); err != nil {
			t.Fatal(err)
		}
		nested := filepath.Join(p.dir, "nested", "copy-location")
		nestedBeads := filepath.Join(p.dir, "sub", ".beads")
		for _, tc := range []struct{ name, dir string }{
			{name: "hostile beads environment", dir: nested},
			{name: "unrelated directory with global config", dir: foreign},
			{name: "nested beads directory", dir: nestedBeads},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if err := os.MkdirAll(tc.dir, 0o700); err != nil {
					t.Fatal(err)
				}
				for _, action := range actions {
					out, err := p.runPrintedBeadAt(t, action.action.Command, tc.dir, "builder")
					if err != nil {
						t.Fatalf("%s failed: %v\n%s", action.name, err, out)
					}
					for _, want := range []string{"pwd=" + canonicalProject + "\n", "actor=builder\n", "beads_dir=\n", "beads_db=\n", action.wantArg} {
						if !strings.Contains(string(out), want) {
							t.Errorf("%s output lacks %q:\n%s", action.name, want, out)
						}
					}
					if !strings.Contains(string(out), "root="+sessionRoot+"\n") && !strings.Contains(string(out), "root="+canonicalSessionRoot+"\n") {
						t.Errorf("%s selected another queue:\n%s", action.name, out)
					}
				}
			})
		}
		if out, err := p.runPrintedBeadAt(t, claim.Command, nested, ""); err == nil {
			t.Fatalf("claim without AM_ME succeeded:\n%s", out)
		}
		seatClaim := claimCommandForSeat(Card{Actions: []Action{claim}}, "builder")
		out, err := p.runPrintedBeadAt(t, seatClaim, foreign, "")
		if err != nil || !strings.Contains(string(out), "actor=builder\n") || !strings.Contains(string(out), "pwd="+canonicalProject+"\n") || !strings.Contains(string(out), "arg=update\n") || strings.Contains(string(out), "arg=sh\n") {
			t.Fatalf("seat claim lost its identity or arguments: %v\n%s", err, out)
		}
	})

	t.Run("settlement", func(t *testing.T) {
		t.Parallel()
		p := newPublicExecProject(t, exe, "s1", "s2")
		first := p.send(t, "s1", "builder", "reviewer", "review_request", "p2p/builder__reviewer", "First session request")
		p.send(t, "s2", "builder", "reviewer", "review_request", "p2p/builder__reviewer", "Wrong session request")
		routed := requestMessage(first, "review_request", "p2p/builder__reviewer", "builder", []string{"reviewer"}, "s1", requestNow.Add(-time.Hour))
		routed.Root, routed.Copies[0].Root = filepath.Join(p.base, "s1"), filepath.Join(p.base, "s1")
		snapshot := requestSnapshot(routed)
		snapshot.Tasks["bead-x"] = Task{ID: "bead-x", Title: "closed bead", Attachments: []string{routed.Key}, Fact: Item{Ref: Ref{Kind: "bead", ID: "x"}, State: StateDone}}
		request := snapshot.RequestView(requestNow).Recent[0]
		if request.SettleCommand == "" {
			t.Fatalf("resolved request has no settlement command: %+v", request)
		}
		out, err := p.runPrinted(t, request.SettleCommand, "s2", "")
		if err != nil {
			t.Fatalf("settle command: %v\n%s", err, out)
		}
		for session, wantDone := range map[string]bool{"s1": true, "s2": false} {
			entries := p.thread(t, session, "p2p/builder__reviewer")
			done := false
			for _, entry := range entries {
				if entry.Kind == format.KindStatus && entry.From == "reviewer" {
					done = true
				}
			}
			if done != wantDone {
				t.Fatalf("%s done marker = %t, want %t; entries=%+v", session, done, wantDone, entries)
			}
		}
	})

	t.Run("answered question read", func(t *testing.T) {
		t.Parallel()
		p := newPublicExecProject(t, exe, "s1", "s2")
		questionID := p.send(t, "s1", "lead", "user", "question", "publish", "Owner question")
		raw := p.amq(t, "send", "--root", filepath.Join(p.base, "s1"), "--me", "user", "--to", "lead", "--kind", "answer", "--thread", "publish", "--refs", questionID, "--body", "Owner answer", "--json")
		var sent struct{ ID string }
		if err := json.Unmarshal(raw, &sent); err != nil || sent.ID == "" {
			t.Fatalf("answer response = %s, error %v", raw, err)
		}
		p.send(t, "s2", "lead", "user", "question", "publish", "Wrong session question")
		question := requestMessage(questionID, "question", "publish", "lead", []string{"user"}, "s1", requestNow.Add(-time.Hour))
		question.Root = filepath.Join(p.base, "s1")
		answer := requestMessage(sent.ID, "answer", "publish", "user", []string{"lead"}, "s1", requestNow, questionID)
		items := answeredItems(map[string]Message{question.Key: question, answer.Key: answer}, nil, requestNow, projectIdentityCache{}, testLabelKey, nil)
		if len(items) != 1 || items[0].Read == nil {
			t.Fatalf("answered items = %+v", items)
		}
		out, err := p.runPrinted(t, items[0].Read.Command, "s2", "")
		if err != nil {
			t.Fatalf("answered read command: %v\n%s", err, out)
		}
		var entries []thread.Entry
		if err := json.Unmarshal(out, &entries); err != nil || len(entries) != 2 || entries[0].ID != questionID || entries[1].ID != sent.ID || strings.Contains(string(out), "Wrong session question") {
			t.Fatalf("answered read selected the wrong session: %s, error %v", out, err)
		}
	})

	t.Run("owner withdrawal", func(t *testing.T) {
		t.Parallel()
		p := newPublicExecProject(t, exe, "s1", "s2")
		id := p.send(t, "s1", "lead", "worker", "todo", "work", "Owner withdrawal")
		p.send(t, "s2", "lead", "worker", "todo", "work", "Wrong session withdrawal")
		ask := openWorkAsk{Key: "/base#" + id, Owner: Participant{Session: "s1", Handle: "worker"}, Thread: "work", Requester: "lead", root: filepath.Join(p.base, "s1")}
		problem := Problem{Request: ask.Key}
		indexWithdrawals([]openWorkAsk{ask})[ask.Owner].advise(&problem, newProjectIdentityCache())
		text, command := problem.Text, problem.fix
		if command == "" || text != "; withdraw (owner): "+command+" ("+projectFolderHint+")" {
			t.Fatalf("withdrawal text = %q, command = %q", text, command)
		}
		out, err := p.runPrinted(t, command, "s2", "")
		if err != nil {
			t.Fatalf("withdrawal command: %v\n%s", err, out)
		}
		for session, want := range map[string]bool{"s1": true, "s2": false} {
			entries := p.thread(t, session, "work")
			settled := false
			for _, entry := range entries {
				if entry.From == thread.HumanHandle && slices.Contains(entry.Labels, "settled-through") {
					settled = true
				}
			}
			if settled != want {
				t.Fatalf("%s withdrawal = %t, want %t; entries=%+v", session, settled, want, entries)
			}
		}
	})

	t.Run("model error inspection", func(t *testing.T) {
		t.Parallel()
		p := newPublicExecProject(t, exe, "s1", "s2")
		first := p.send(t, "s1", "lead", "worker", "todo", "work", "Inspect the parser")
		update := p.send(t, "s1", "worker", "lead", "status", "work", "Parser is ready.")
		p.send(t, "s2", "lead", "worker", "todo", "work", "Wrong session work")
		firstMessage := requestMessage(first, "todo", "work", "lead", []string{"worker"}, "s1", requestNow.Add(-time.Hour))
		firstMessage.Root, firstMessage.Copies[0].Root = filepath.Join(p.base, "s1"), filepath.Join(p.base, "s1")
		updateMessage := requestMessage(update, "status", "work", "worker", []string{"lead"}, "s1", requestNow, first)
		updateMessage.Body = "Parser is ready."
		snapshot := requestSnapshot(firstMessage, updateMessage)
		snapshot.Generation, snapshot.PublishedAt = 1, requestNow
		amq := &snapshot.Input.Results[0].Result
		amq.AMQ.Sessions = []SessionInfo{{Name: "s1"}, {Name: "s2"}}
		amq.AMQ.Conversations = []Conversation{{Session: "s1", Handle: "worker", Provider: usage.Pi, ID: "seat", SessionFile: "transcript", State: "ready"}}
		amq.Roster = []RosterEntry{{Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live"}}
		snapshot.Usage = &UsageView{ModelStops: map[string]usage.PiModelStop{"transcript": {SessionID: "seat", Detail: "HTTP 503"}}}
		cfg := DefaultConfig()
		problems, err := Check(snapshot.ProjectCheck(cfg, requestNow, Freshness{}), cfg, requestNow)
		if err != nil {
			t.Fatal(err)
		}
		var problem Problem
		for _, candidate := range problems {
			if candidate.Kind == ProblemSeatModelError {
				problem = candidate
			}
		}
		if problem.Kind != ProblemSeatModelError {
			t.Fatalf("model-error problem is missing: %+v", problems)
		}
		inspect := printedInspectCommand(t, problem.Text, "inspect: ")
		out, err := p.runPrinted(t, inspect, "s2", "")
		if err != nil || !strings.Contains(string(out), "Parser is ready.") || strings.Contains(string(out), "Wrong session work") {
			t.Fatalf("model-error thread inspection: %v\n%s", err, out)
		}
		modelChange := ownerThreadCheck(p.base, "s1", "work")
		out, err = p.runPrinted(t, modelChange, "s2", "")
		if err != nil || !strings.Contains(string(out), "Parser is ready.") || strings.Contains(string(out), "Wrong session work") {
			t.Fatalf("model-change thread inspection: %v\n%s", err, out)
		}

		open := printedInspectCommand(t, problem.noticeText, "Open requests: 1; inspect: ")
		out, err = p.runPrinted(t, open, "s2", "")
		if err != nil || !strings.Contains(string(out), "Inspect the parser") || strings.Contains(string(out), "Wrong session work") {
			t.Fatalf("model-error open-request inspection: %v\n%s", err, out)
		}
	})

	t.Run("model swap does not inherit the target session", func(t *testing.T) {
		t.Parallel()
		p := newPublicExecProject(t, exe, "s1", "s2")
		body := modelErrorNoticeBody("worker stopped", Model{BaseRoot: p.base}, Station{Session: "s1", Handle: "worker"})
		_, rest, found := strings.Cut(body, "Model swap: ")
		command, _, ok := strings.Cut(rest, "\n")
		if !found || !ok || command == "" {
			t.Fatalf("model-swap command is missing: %q", body)
		}
		out, err := p.runPrinted(t, command, "s2", "")
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 6 || strings.Contains(string(out), "caller_in_target_session") {
			t.Fatalf("model swap inherited AM_SESSION: %v\n%s", err, out)
		}
		foreign := newPublicExecProject(t, exe, "s1")
		out, err = p.runPrintedAt(t, command, foreign.dir, "s2", "")
		if !errors.As(err, &exit) || exit.ExitCode() != 3 || !strings.Contains(string(out), "run this from the project folder, or the board is stale: refresh it") {
			t.Fatalf("foreign-project model swap: %v\n%s", err, out)
		}
	})

	t.Run("named session message", func(t *testing.T) {
		t.Parallel()
		p := newPublicExecProject(t, exe, "s1", "s2")
		action, ok := MessageAgent(p.base, "s1", "worker")
		if !ok {
			t.Fatal("message action is unavailable")
		}
		out, err := p.runPrinted(t, action.Command, "s2", "Named session mail")
		if err != nil {
			t.Fatalf("named-session message: %v\n%s", err, out)
		}
		for session, want := range map[string]int{"s1": 1, "s2": 0} {
			raw := p.amq(t, "list", "--root", filepath.Join(p.base, session), "--me", "worker", "--new", "--json")
			start := strings.Index(string(raw), "[")
			if start < 0 {
				t.Fatalf("%s worker mail has no JSON: %s", session, raw)
			}
			var entries []json.RawMessage
			if err := json.Unmarshal(raw[start:], &entries); err != nil || len(entries) != want {
				t.Fatalf("%s worker mail = %s, want %d; error %v", session, raw, want, err)
			}
		}
	})

	t.Run("named session inbox wake check", func(t *testing.T) {
		t.Parallel()
		p := newPublicExecProject(t, exe, "s1", "s2")
		item := dialogOwnerItem(filepath.Join(p.base, "s1"), RosterAgent{RosterEntry: RosterEntry{Session: "s1", Handle: "worker", Dialog: &RosterDialog{State: "open", OpenedAt: requestNow.Add(-time.Hour).Format(time.RFC3339)}}}, requestNow, DefaultConfig())
		if item == nil || item.Read == nil {
			t.Fatal("named-session prompt has no wake check")
		}
		out, err := p.runPrinted(t, item.Read.Command, "s2", "")
		var exit *exec.ExitError
		if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 6) {
			t.Fatalf("inbox wake check: %v\n%s", err, out)
		}
		if !json.Valid([]byte(strings.TrimSpace(string(out)))) {
			t.Fatalf("inbox wake check did not print JSON: %s", out)
		}
	})

	t.Run("model error hand back", func(t *testing.T) {
		t.Parallel()
		p := newPublicExecProject(t, exe, "s1", "s2")
		for _, session := range []string{"s1", "s2"} {
			p.amq(t, "dispatch", "assign", "bead-x", "--root", filepath.Join(p.base, session), "--me", "lead", "--to", "worker", "--tracker", "none", "--subject", "Move this work", "--body", "Work")
		}
		work := []openWorkAsk{{BeadID: "bead-x", BeadTitle: "Move this work", Requester: "lead", root: filepath.Join(p.base, "s1")}}
		text := modelErrorHandBackCommands(work, Station{Session: "s1", Handle: "worker"})
		_, command, ok := strings.Cut(text, ": ")
		if !ok || command == "" {
			t.Fatalf("hand-back command is missing: %q", text)
		}
		command = strings.Replace(command, "<replacement-seat>", "reviewer", 1)
		out, err := p.runPrinted(t, command, "s2", "")
		if err != nil {
			t.Fatalf("model-error hand-back: %v\n%s", err, out)
		}
		for session, want := range map[string]bool{"s1": true, "s2": false} {
			moved := false
			entries := p.thread(t, session, format.DispatchThreadID("bead-x"))
			for _, entry := range entries {
				if slices.Contains(entry.To, "reviewer") {
					moved = true
				}
			}
			if moved != want {
				t.Fatalf("%s hand-back = %t, want %t; entries=%+v", session, moved, want, entries)
			}
		}
	})

	t.Run("named session answer action", func(t *testing.T) {
		t.Parallel()
		p := newPublicExecProject(t, exe, "s1", "s2")
		opener := p.send(t, "s1", "lead", "user", "todo", "work", "Complete this in s1")
		p.send(t, "s2", "lead", "user", "todo", "work", "Wrong session request")
		facts := &ObligationFacts{
			OpenerID: opener, Thread: "work", OwnerSession: "s1",
			Destination:    &Destination{Handle: "lead", Session: "s1"},
			CompletionKind: format.KindStatus, CompletionLabels: []string{"done"}, AcknowledgeKind: format.KindStatus,
		}
		actions, _, reason := AnswerActions(facts, nil, filepath.Join(p.base, "s1"))
		if len(actions) == 0 || reason != "" {
			t.Fatalf("answer actions = %+v, reason %q", actions, reason)
		}
		acknowledge := ""
		for _, action := range actions {
			if strings.Contains(action.Label, "acknowledge") {
				acknowledge = action.Command
			}
		}
		if !strings.Contains(acknowledge, "--kind status --notify passive") {
			t.Fatalf("acknowledgement command = %q, want explicit passive intent", acknowledge)
		}
		out, err := p.runPrinted(t, actions[0].Command, "s2", "Completed in s1")
		if err != nil {
			t.Fatalf("named-session answer action: %v\n%s", err, out)
		}
		for session, want := range map[string]bool{"s1": true, "s2": false} {
			completed := false
			entries := p.thread(t, session, "work")
			for _, entry := range entries {
				if entry.From == "user" && entry.Kind == format.KindStatus && strings.TrimSpace(entry.Body) == "Completed in s1" {
					completed = true
				}
			}
			if completed != want {
				t.Fatalf("%s completion = %t, want %t; entries=%+v", session, completed, want, entries)
			}
		}
	})

	t.Run("drain and wake check", func(t *testing.T) {
		t.Parallel()
		p := newPublicExecProject(t, exe, "s1", "s2")
		p.send(t, "s1", "lead", "user", "todo", "owner-mail", "Owner session mail")
		p.send(t, "s2", "lead", "user", "todo", "owner-mail", "Wrong session mail")
		sessions, ok := SessionList(p.base, "s1")
		if !ok {
			t.Fatal("session-list action is unavailable")
		}
		out, err := p.runPrinted(t, sessions.Command, "s2", "")
		if err != nil || !json.Valid([]byte(strings.TrimSpace(string(out)))) || !strings.Contains(string(out), "s1") {
			t.Fatalf("session-list command: %v\n%s", err, out)
		}
		drain, ok := ReadOwnerMail(filepath.Join(p.base, "s1"), "s1", 1)
		if !ok {
			t.Fatal("drain action is unavailable")
		}
		out, err = p.runPrinted(t, drain.Command, "s2", "")
		if err != nil || !strings.Contains(string(out), "Owner session mail") || strings.Contains(string(out), "Wrong session mail") {
			t.Fatalf("drain command: %v\n%s", err, out)
		}
		p.send(t, "s1", "lead", "user", "todo", "owner-mail", "Mail that must stay")
		foreign := newPublicExecProject(t, exe, "s1")
		out, err = p.runPrintedAt(t, drain.Command, foreign.dir, "s2", "")
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 3 || !strings.Contains(string(out), "run this from the project folder, or the board is stale: refresh it") {
			t.Fatalf("foreign-project drain: %v\n%s", err, out)
		}
		for name, project := range map[string]publicExecProject{"origin": p, "foreign": foreign} {
			raw := project.amq(t, "list", "--root", filepath.Join(project.base, "s1"), "--me", "user", "--new", "--json")
			var entries []json.RawMessage
			if err := json.Unmarshal(raw, &entries); err != nil {
				t.Fatal(err)
			}
			want := 0
			if name == "origin" {
				want = 1
			}
			if len(entries) != want {
				t.Fatalf("%s queue after foreign drain = %s", name, raw)
			}
		}

		wake, ok := WakeCheck(filepath.Join(p.base, "s1"), "s1", "worker")
		if !ok {
			t.Fatal("wake-check action is unavailable")
		}
		out, err = p.runPrinted(t, wake.Command, "s2", "")
		if err != nil {
			if !errors.As(err, &exit) || exit.ExitCode() != 6 {
				t.Fatalf("wake check: %v\n%s", err, out)
			}
		}
		if !json.Valid([]byte(strings.TrimSpace(string(out)))) {
			t.Fatalf("wake check did not print JSON: %s", out)
		}
	})

	t.Run("base root drain and wake check", func(t *testing.T) {
		t.Parallel()
		p := newPublicExecProject(t, exe, "s1")
		p.send(t, "", "lead", "user", "todo", "owner-mail", "Base root mail")
		p.send(t, "s1", "lead", "user", "todo", "owner-mail", "Session mail")
		drain, ok := ReadOwnerMail(p.base, "", 1)
		if !ok {
			t.Fatal("base-root drain action is unavailable")
		}
		out, err := p.runPrinted(t, drain.Command, "s1", "")
		if err != nil || !strings.Contains(string(out), "Base root mail") || strings.Contains(string(out), "Session mail") {
			t.Fatalf("base-root drain command: %v\n%s", err, out)
		}
		wake, ok := WakeCheck(p.base, "", "worker")
		if !ok {
			t.Fatal("base-root wake-check action is unavailable")
		}
		out, err = p.runPrinted(t, wake.Command, "s1", "")
		var exit *exec.ExitError
		if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 6) {
			t.Fatalf("base-root wake check: %v\n%s", err, out)
		}
		if !json.Valid([]byte(strings.TrimSpace(string(out)))) {
			t.Fatalf("base-root wake check did not print JSON: %s", out)
		}
	})
}

func newPublicExecProject(t *testing.T, exe string, sessions ...string) publicExecProject {
	t.Helper()
	dir := t.TempDir()
	base := filepath.Join(dir, ".agent-mail")
	// CI 48923585558: a concurrent fork could inherit a wrapper's open
	// write descriptor and cause ETXTBSY. The shared amq is already built.
	p := publicExecProject{dir: dir, base: base, binDir: filepath.Dir(exe)}
	p.amq(t, "init", "--root", base, "--agents", "builder,lead,reviewer,user,worker")
	if err := os.WriteFile(filepath.Join(dir, ".amqrc"), []byte(`{"root":".agent-mail"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, session := range sessions {
		p.amq(t, "session", "create", session)
	}
	return p
}

func (p publicExecProject) amq(t *testing.T, args ...string) []byte {
	t.Helper()
	cmd := exec.Command(filepath.Join(p.binDir, "amq"), args...)
	cmd.Dir = p.dir
	cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "USERPROFILE=" + os.Getenv("USERPROFILE"), "PATH=" + os.Getenv("PATH"), "AMQ_NO_UPDATE_CHECK=1"}
	if !slices.Contains(args, "--root") {
		cmd.Env = append(cmd.Env, "AM_ROOT="+p.base)
	}
	// Review finding: advisory stderr corrupted JSON parsed from CombinedOutput.
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("amq %s: %v\n%s\n%s", args[0], err, out, stderr.Bytes())
	}
	return out
}

func (p publicExecProject) send(t *testing.T, session, from, to, kind, threadID, body string) string {
	t.Helper()
	args := []string{"send", "--root", filepath.Join(p.base, session), "--me", from, "--to", to, "--kind", kind, "--thread", threadID, "--subject", body, "--body", body, "--json"}
	if kind == format.KindStatus {
		args = append(args, "--notify", format.NotifyPassive)
	}
	out := p.amq(t, args...)
	var sent struct{ ID string }
	if err := json.Unmarshal(out, &sent); err != nil || sent.ID == "" {
		t.Fatalf("send response = %s, error %v", out, err)
	}
	return sent.ID
}

func (p publicExecProject) thread(t *testing.T, session, threadID string) []thread.Entry {
	t.Helper()
	out := p.amq(t, "thread", "--root", filepath.Join(p.base, session), "--id", threadID, "--include-body", "--json")
	var entries []thread.Entry
	if err := json.Unmarshal(out, &entries); err != nil {
		t.Fatalf("thread response = %s, error %v", out, err)
	}
	return entries
}

func (p publicExecProject) runPrinted(t *testing.T, command, poisonSession, stdin string) ([]byte, error) {
	t.Helper()
	dir := filepath.Join(p.dir, "nested", "copy-location")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return p.runPrintedAt(t, command, dir, poisonSession, stdin)
}

func (p publicExecProject) runPrintedAt(t *testing.T, command, dir, poisonSession, stdin string) ([]byte, error) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	poison := filepath.Join(p.base, poisonSession)
	cmd.Env = []string{
		"HOME=" + os.Getenv("HOME"), "USERPROFILE=" + os.Getenv("USERPROFILE"),
		"PATH=" + p.binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"AMQ_NO_UPDATE_CHECK=1", "AMQ_GLOBAL_ROOT=" + poison, "AM_ROOT=" + poison, "AM_BASE_ROOT=" + poison,
		"AM_SESSION=wrong", "AM_ROOT_ID=wrong", "AM_BASE_ROOT_ID=wrong",
	}
	return cmd.CombinedOutput()
}

func (p publicExecProject) runPrintedBeadAt(t *testing.T, command, dir, seat string) ([]byte, error) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = dir
	poison := filepath.Join(p.base, "s2")
	cmd.Env = []string{
		"HOME=" + os.Getenv("HOME"), "USERPROFILE=" + os.Getenv("USERPROFILE"),
		"PATH=" + p.binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"AMQ_NO_UPDATE_CHECK=1", "AMQ_GLOBAL_ROOT=" + poison, "AM_ROOT=" + poison, "AM_BASE_ROOT=" + poison,
		"AM_SESSION=wrong", "AM_ROOT_ID=wrong", "AM_BASE_ROOT_ID=wrong",
		"BEADS_DIR=" + filepath.Join(p.dir, "other", ".beads"), "BEADS_DB=" + filepath.Join(p.dir, "other.db"),
	}
	if seat != "" {
		cmd.Env = append(cmd.Env, "AM_ME="+seat)
	}
	return cmd.CombinedOutput()
}

func printedInspectCommand(t *testing.T, text, marker string) string {
	t.Helper()
	_, rest, ok := strings.Cut(text, marker)
	if !ok {
		t.Fatalf("inspection marker %q is missing from %q", marker, text)
	}
	command, _, ok := strings.Cut(rest, " ("+projectFolderHint+")")
	if !ok || command == "" {
		t.Fatalf("inspection command is missing its display boundary: %q", text)
	}
	return command
}
