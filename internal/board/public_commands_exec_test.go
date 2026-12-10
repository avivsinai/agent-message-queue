package board

import (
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

// Review of t-leak-argv-root: these commands must execute correctly, not only
// parse. Each runs from a subfolder with all parent routing variables poisoned.
func TestPublicSessionCommandsExecuteAgainstTheirOwnQueue(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "amq-test")
	if out, err := exec.Command("go", "build", "-o", exe, "../../cmd/amq").CombinedOutput(); err != nil {
		t.Fatalf("build amq: %v\n%s", err, out)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	t.Run("settlement", func(t *testing.T) {
		p := newPublicExecProject(t, exe, "s1", "s2")
		first := p.send(t, "s1", "builder", "reviewer", "review_request", "p2p/builder__reviewer", "First session request")
		p.send(t, "s2", "builder", "reviewer", "review_request", "p2p/builder__reviewer", "Wrong session request")
		routed := requestMessage(first, "review_request", "p2p/builder__reviewer", "builder", []string{"reviewer"}, "s1", requestNow.Add(-time.Hour))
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

	t.Run("model error inspection", func(t *testing.T) {
		p := newPublicExecProject(t, exe, "s1", "s2")
		first := p.send(t, "s1", "lead", "worker", "todo", "work", "Inspect the parser")
		update := p.send(t, "s1", "worker", "lead", "status", "work", "Parser is ready.")
		p.send(t, "s2", "lead", "worker", "todo", "work", "Wrong session work")
		firstMessage := requestMessage(first, "todo", "work", "lead", []string{"worker"}, "s1", requestNow.Add(-time.Hour))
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

	t.Run("drain and wake check", func(t *testing.T) {
		p := newPublicExecProject(t, exe, "s1", "s2")
		p.send(t, "s1", "lead", "user", "todo", "owner-mail", "Owner session mail")
		p.send(t, "s2", "lead", "user", "todo", "owner-mail", "Wrong session mail")
		drain, ok := ReadOwnerMail("s1", 1)
		if !ok {
			t.Fatal("drain action is unavailable")
		}
		out, err := p.runPrinted(t, drain.Command, "s2", "")
		if err != nil || !strings.Contains(string(out), "Owner session mail") || strings.Contains(string(out), "Wrong session mail") {
			t.Fatalf("drain command: %v\n%s", err, out)
		}
		wake, ok := WakeCheck("s1", "worker")
		if !ok {
			t.Fatal("wake-check action is unavailable")
		}
		out, err = p.runPrinted(t, wake.Command, "s2", "")
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 6 {
				t.Fatalf("wake check: %v\n%s", err, out)
			}
		}
		if !json.Valid([]byte(strings.TrimSpace(string(out)))) {
			t.Fatalf("wake check did not print JSON: %s", out)
		}
	})
}

func newPublicExecProject(t *testing.T, exe string, sessions ...string) publicExecProject {
	t.Helper()
	dir := t.TempDir()
	base := filepath.Join(dir, ".agent-mail")
	p := publicExecProject{dir: dir, base: base, binDir: t.TempDir()}
	wrapper := "#!/bin/sh\nexec '" + strings.ReplaceAll(exe, "'", "'\\''") + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(p.binDir, "amq"), []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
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
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("amq %s: %v\n%s", args[0], err, out)
	}
	return out
}

func (p publicExecProject) send(t *testing.T, session, from, to, kind, threadID, body string) string {
	t.Helper()
	out := p.amq(t, "send", "--root", filepath.Join(p.base, session), "--me", from, "--to", to, "--kind", kind, "--thread", threadID, "--subject", body, "--body", body, "--json")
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
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	poison := filepath.Join(p.base, poisonSession)
	cmd.Env = []string{
		"HOME=" + os.Getenv("HOME"), "USERPROFILE=" + os.Getenv("USERPROFILE"),
		"PATH=" + p.binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"AMQ_NO_UPDATE_CHECK=1", "AM_ROOT=" + poison, "AM_BASE_ROOT=" + poison,
		"AM_SESSION=wrong", "AM_ROOT_ID=wrong", "AM_BASE_ROOT_ID=wrong",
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
