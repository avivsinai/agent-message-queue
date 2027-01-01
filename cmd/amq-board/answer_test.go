package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const actionHost = "127.0.0.1:4321"

type answerFixture struct {
	t           *testing.T
	handler     http.Handler
	home        string
	model       board.Model
	log         bytes.Buffer
	key, opener string
	rootDir     string
	// projectDir is the scratch project directory the fixture runs its amq
	// commands in; tests exec printed commands there instead of the
	// package directory, which sits below a checkout with an .amqrc.
	projectDir   string
	run          func(...string) []byte
	env          board.Env
	store        board.Store
	actor        string
	sourceRoster []board.RosterEntry
	environment  []string
	useAMQRead   bool
	// Most action tests retain real env/thread/send commands while dedicated
	// context-pin and validator-failure tests exercise route drift itself.
	staticRouteValidation bool
	// reviewedEvent binds the fake audit question to a real CLI-sent review.
	reviewedEvent string
}

func buildAnswerCLI(t *testing.T) string {
	t.Helper()
	buildAMQTestBinary()
	if amqTestExe == "" {
		t.Fatal("shared amq test binary did not build")
	}
	return amqTestExe
}

func configureSingleWorkerLaunch(t *testing.T, projectDir string) {
	t.Helper()
	configDir := filepath.Join(projectDir, ".amq")
	if err := os.MkdirAll(filepath.Join(configDir, "roles"), 0o700); err != nil {
		t.Fatal(err)
	}
	role := []byte(`{"schema":1,"adapter":"claude","command":["claude"],"resume_policy":"resume"}`)
	if err := os.WriteFile(filepath.Join(configDir, "roles", "lead.json"), role, 0o600); err != nil {
		t.Fatal(err)
	}
	config, _ := json.Marshal(map[string]any{"schema": 1, "default_session": "source", "agents": []map[string]any{{"handle": "worker", "role": "lead"}}})
	if err := os.WriteFile(filepath.Join(configDir, "launch.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	local, _ := json.Marshal(launch.LocalConfig{Schema: launch.LocalConfigSchema, LauncherPreference: []string{launch.LauncherTMux, launch.LauncherCommands}})
	if err := os.WriteFile(filepath.Join(configDir, "launch.local.json"), local, 0o600); err != nil {
		t.Fatal(err)
	}
}

func clearBoardOwnerIdentity(t *testing.T) {
	t.Helper()
	for _, key := range boardOwnerIdentityEnvironment {
		if _, set := os.LookupEnv(key); set {
			t.Setenv(key, "")
		}
		_ = os.Unsetenv(key)
	}
}

func boardTestPathWithoutProviders(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return os.Getenv("SystemRoot") + `\System32`
	}
	tools := t.TempDir()
	if tmux, err := exec.LookPath("tmux"); err == nil {
		if err := os.Symlink(tmux, filepath.Join(tools, "tmux")); err != nil {
			t.Fatal(err)
		}
	}
	return tools + string(os.PathListSeparator) + "/usr/bin:/bin:/usr/sbin:/sbin"
}

func boardTestEnvironmentWithoutProviders(t *testing.T) []string {
	t.Helper()
	environment := []string{}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !strings.EqualFold(key, "PATH") {
			environment = append(environment, entry)
		}
	}
	return append(environment, "PATH="+boardTestPathWithoutProviders(t))
}

var answerSessionProvisionMu sync.Mutex

func provisionAnswerSession(t *testing.T, base, name string, agents []string, launchRoster ...[]string) {
	t.Helper()
	answerSessionProvisionMu.Lock()
	defer answerSessionProvisionMu.Unlock()
	identity, err := fsq.SnapshotDeliveryRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	baseRoot, err := fsq.OpenDeliveryRoot(base, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = baseRoot.Close() }()
	root, err := baseRoot.CreateDirectChildExclusive(name, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := root.EnsureRootDirs(); err != nil {
		t.Fatal(err)
	}
	for _, agent := range agents {
		if err := root.EnsureAgentDirs(agent); err != nil {
			t.Fatal(err)
		}
	}
	if len(launchRoster) > 0 {
		cfg := config.Config{Version: format.CurrentVersion, CreatedUTC: time.Now().UTC().Format(time.RFC3339), Agents: launchRoster[0]}
		if err := config.WriteConfigOn(root, cfg, false); err != nil {
			t.Fatal(err)
		}
	}
}

func provisionAnswerQueue(t *testing.T, root string, agents []string) {
	t.Helper()
	mailboxes := slices.Clone(agents)
	if !slices.Contains(mailboxes, "user") {
		mailboxes = append(mailboxes, "user")
	}
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	for _, agent := range mailboxes {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	roster := slices.Clone(agents)
	slices.Sort(roster)
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: format.CurrentVersion, CreatedUTC: time.Now().UTC().Format(time.RFC3339), Agents: roster}, false); err != nil {
		t.Fatal(err)
	}
}

func newAnswerFixtureMode(t *testing.T, exe, replyStartedURL string, decision bool, baseMode bool, scenario string, opts ...func(*answerFixture)) *answerFixture {
	t.Helper()
	clearBoardOwnerIdentity(t)
	home := t.TempDir()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("init scratch project: %v: %s", err, out)
	}
	base := filepath.Join(dir, ".agent-mail")
	runner := execRunner{amqExe: exe, amqEnv: []string{"HOME=" + home, "USERPROFILE=" + home, "PATH=" + boardTestPathWithoutProviders(t), "SystemRoot=" + os.Getenv("SystemRoot"), "AM_ROOT=" + base, "AMQ_NO_UPDATE_CHECK=1"}}
	if replyStartedURL != "" {
		// Only the disconnect case interposes a signal before forwarding to the real CLI.
		runner.amqExe, err = os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		runner.amqEnv = append(runner.amqEnv, "AMQ_BOARD_TEST_FORWARD_TO="+exe, "AMQ_BOARD_TEST_REPLY_STARTED="+replyStartedURL, "GORACE=atexit_sleep_ms=0")
	}
	env := newEnv(dir, runner)
	ctx := t.Context()
	f := &answerFixture{home: home, t: t}
	f.run = func(args ...string) []byte {
		t.Helper()
		out, err := runner.Run(ctx, dir, append([]string{"amq"}, args...))
		if err != nil {
			t.Fatalf("amq %s: %v", args[0], err)
		}
		return out
	}
	sourceOnlyWorker := scenario == "session_only_roster"
	agents := "asker,user,worker"
	initialAgents := agents
	if sourceOnlyWorker {
		initialAgents = "asker,user"
	}
	provisionAnswerQueue(t, base, strings.Split(initialAgents, ","))
	if err := os.WriteFile(filepath.Join(dir, ".amqrc"), []byte(`{"root":".agent-mail"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if sourceOnlyWorker {
		if err := os.Mkdir(filepath.Join(dir, ".amq"), 0o700); err != nil {
			t.Fatal(err)
		}
		declaration := []byte(`{"schema":1,"agents":[{"handle":"asker","adapter":"pi","command":["pi"]},{"handle":"worker","adapter":"pi","command":["pi"]}]}`)
		if err := os.WriteFile(filepath.Join(dir, ".amq", "launch.json"), declaration, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.rootDir = filepath.Join(base, "source")
	if baseMode {
		f.rootDir = base
	} else if scenario == "single_launch_worker" {
		f.run("session", "create", "owner")
		configureSingleWorkerLaunch(t, dir)
		f.run("session", "create", "source")
	} else if sourceOnlyWorker {
		provisionAnswerSession(t, base, "owner", []string{"asker", "worker", "user"}, []string{"asker", "worker"})
		f.run("session", "create", "source")
	} else {
		provisionAnswerSession(t, base, "owner", strings.Split(agents, ","))
		provisionAnswerSession(t, base, "source", strings.Split(agents, ","))
	}
	var sent struct{ ID string }
	var directOpenerID string
	sourceRoot := filepath.Join(base, "source")
	if baseMode {
		sourceRoot = base
	}
	var openerArgs []string
	openerFromSession, openerToSession := "source", "owner"
	if scenario == "single_launch_worker" {
		openerFromSession, openerToSession = "owner", "source"
	}
	if decision {
		recipients := "user"
		if scenario == "multi_recipient" {
			recipients = "user,asker"
		}
		openerArgs = []string{"send", "--from-session", openerFromSession, "--session", openerToSession, "--me", "asker", "--to", recipients, "--kind", "decision", "--body", "Went with Later", "--thread", "publish", "--context", `{"decision":{"options":[{"label":"Today"},{"label":"Later"}],"decided":"Later","door":"two-way","undo":"move the date back"}}`, "--json"}
	} else if scenario == "owner_audit" {
		document := ownerAuditTestDocument()
		reviewContext := `{"event":"reviewed","task":"demo-1","verdict":"fix","round":1,"findings":[{"sev":"high","miss":"X1","in_brief":true,"summary":"` + ownerAuditSummaryForHTML + `"},{"sev":"med","miss":"X2","in_brief":false}],"false_done":false}`
		reviewRaw := f.run("send", "--from-session", "source", "--session", "source", "--me", "asker", "--to", "worker", "--kind", "review_response", "--thread", "review-task", "--labels", "task:demo-1", "--body", "Finding 1: the changed branch has no test.\nFinding 2: an unavailable source must not produce an empty audit.", "--context", reviewContext, "--json")
		var review struct{ ID string }
		if err := json.Unmarshal(reviewRaw, &review); err != nil {
			t.Fatal(err)
		}
		f.reviewedEvent = review.ID
		document.Batch.ReviewedEvent = review.ID
		document.Batch.Session = "source"
		document = board.NewOwnerAuditQuestion(document.Batch)
		context, _ := json.Marshal(document.Context)
		openerArgs = []string{"send", "--from-session", "source", "--session", "owner", "--me", "asker", "--to", "user", "--kind", "question", "--subject", document.Subject, "--labels", board.OwnerAuditLabel, "--body", document.QuestionText, "--thread", "publish", "--context", string(context), "--json"}
	} else if scenario == "review_request" {
		openerArgs = []string{"send", "--from-session", "source", "--session", "owner", "--me", "asker", "--to", "user", "--kind", "review_request", "--body", "Please review the login fix.", "--thread", "publish", "--json"}
	} else if scenario == "ordinary" {
		openerArgs = []string{"send", "--from-session", openerFromSession, "--session", openerToSession, "--me", "asker", "--to", "user", "--kind", "question", "--body", "When?", "--thread", "publish", "--json"}
	} else {
		decisionContext := `{"decision":{"options":[{"label":"Today"},{"label":"Later"}]}}`
		if scenario == "permlearn" {
			openerArgs = []string{"send", "--from-session", "source", "--session", "owner", "--me", "asker", "--to", "user", "--kind", "question", "--labels", "permlearn", "--body", "Remember this command?", "--thread", "permlearn/publish", "--context", decisionContext, "--json"}
		} else {
			if scenario == "blocking" || scenario == "one_way" {
				decisionContext = `{"decision":{"blocking":true,"options":[{"label":"Today"},{"label":"Later"}]}}`
			}
			if scenario == "one_way" {
				decisionContext = `{"decision":{"blocking":true,"door":"one-way","options":[{"label":"Today"},{"label":"Later"}]}}`
			}
			openerArgs = []string{"send", "--from-session", openerFromSession, "--session", openerToSession, "--me", "asker", "--to", "user", "--kind", "question", "--body", "When?", "--thread", "publish", "--context", decisionContext, "--json"}
		}
	}
	// The default fixture's message is input, not the command under test.
	// Marshal it directly to avoid paying full durable-send setup before
	// every board action. Special routing and audit fixtures retain their
	// real CLI setup, and every action below still executes the real CLI.
	if decision && (scenario == "" || scenario == "multi_recipient") {
		recipients := []string{"user"}
		if scenario == "multi_recipient" {
			recipients = append(recipients, "asker")
		}
		root := filepath.Join(base, "owner")
		if baseMode {
			root = base
		}
		directOpenerID = writeAnswerFixtureMessage(t, root, sourceRoot, "asker", recipients, "publish", "decision", "Went with Later", map[string]any{
			"decision": map[string]any{"options": []any{map[string]any{"label": "Today"}, map[string]any{"label": "Later"}}, "decided": "Later", "door": "two-way", "undo": "move the date back"},
		})
	} else if scenario == "" || scenario == "blocking" || scenario == "one_way" || scenario == "permlearn" {
		root := filepath.Join(base, "owner")
		if baseMode {
			root = base
		}
		threadID, body := "publish", "When?"
		var labels []string
		if scenario == "permlearn" {
			threadID, body, labels = "permlearn/publish", "Remember this command?", []string{"permlearn"}
		}
		decision := map[string]any{"options": []any{map[string]any{"label": "Today"}, map[string]any{"label": "Later"}}}
		if scenario == "blocking" || scenario == "one_way" {
			decision["blocking"] = true
		}
		if scenario == "one_way" {
			decision["door"] = "one-way"
		}
		directOpenerID = writeAnswerFixtureMessageWithLabels(t, root, sourceRoot, "asker", []string{"user"}, threadID, "question", body, map[string]any{"decision": decision}, labels)
	}
	if scenario == "single_launch_worker" {
		// Cross-session sends need an explicit base from an unpinned shell.
		openerArgs = append(openerArgs, "--root", base)
	}
	if baseMode {
		openerArgs = append([]string{"send"}, openerArgs[5:]...)
	}
	var raw []byte
	if directOpenerID == "" && scenario == "named_session" {
		// The owner sends to their own handle in the same named session;
		// such a decision has no cross-session or cross-project route hints.
		owner := filepath.Join(base, "owner")
		r := runner
		r.amqEnv = append(slices.DeleteFunc(slices.Clone(runner.amqEnv), func(s string) bool { return strings.HasPrefix(s, "AM_ROOT=") }), "AM_ROOT="+owner)
		out, err := r.Run(ctx, dir, []string{"amq", "send", "--me", "asker", "--to", "user", "--kind", "decision", "--body", "Went with Later", "--thread", "publish", "--context", `{"decision":{"options":[{"label":"Today"},{"label":"Later"}],"decided":"Later","door":"two-way","undo":"move the date back"}}`, "--json"})
		if err != nil {
			t.Fatal(err)
		}
		raw = out
	}
	if directOpenerID == "" && scenario == "peer_project" {
		raw = sendPeerDecisionForOwner(t, dir, base, runner)
	}
	if directOpenerID != "" {
		sent.ID = directOpenerID
	} else {
		if raw == nil {
			raw = f.run(openerArgs...)
		}
		if err := json.Unmarshal(raw, &sent); err != nil {
			t.Fatal(err)
		}
	}
	f.opener = sent.ID
	f.projectDir = dir
	for _, opt := range opts {
		opt(f)
	}
	for _, entry := range f.environment {
		runner.amqEnv = append(runner.amqEnv, entry)
		env.Run = runner
	}
	if f.actor != "" {
		runner.amqEnv = append(runner.amqEnv, "AM_ME="+f.actor)
		env.Run = runner
	}
	if !baseMode {
		if scenario == "single_launch_worker" {
			f.run("send", "--root", base, "--from-session", "owner", "--session", "owner", "--me", "asker", "--to", "worker", "--kind", "question", "--thread", "internal", "--body", "Ready?")
		} else {
			// Like the opener, Ready? is fixture input. The routing scenarios
			// that exercise a real CLI opener above still cover CLI delivery.
			writeAnswerFixtureMessage(t, filepath.Join(base, "owner"), filepath.Join(base, "source"), "asker", []string{"worker"}, "internal", "question", "Ready?", nil)
		}
	}
	store, pinned, err := resolveBoardContext(ctx, env)
	if err != nil {
		t.Fatal(err)
	}
	pinnedRunner := pinned.Run.(execRunner)
	if f.staticRouteValidation {
		pinnedRunner.amqValidate = func(context.Context) error { return nil }
	}
	pinned.Run = pinnedRunner
	f.env, f.store = pinned, store
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	store.ProjectID = state.ProjectID
	f.store.ProjectID = state.ProjectID
	history, messages, blobs, answerReceipts := source.ReadHistory(ctx, pinned, store.BaseRoot, nil, nil)
	amqResult := board.Result{Status: board.StatusOK}
	if f.useAMQRead || scenario == "peer_project" {
		amqResult = (source.AMQ{}).Read(ctx, pinned)
		if amqResult.Status != board.StatusOK || amqResult.AMQ == nil {
			t.Fatalf("fixture AMQ acquisition: %+v", amqResult)
		}
		if scenario == "peer_project" && !slices.Contains(amqResult.AMQ.Peers, "peer-probe") {
			t.Fatalf("peer fixture AMQ acquisition: %+v", amqResult)
		}
	}
	if history.Status != board.StatusOK {
		t.Fatalf("history: %s", history.Detail)
	}
	if scenario == "owner_audit" {
		f.sourceRoster = append(f.sourceRoster, board.RosterEntry{Session: "source", Handle: "asker", Role: "lead"})
	}
	amqResult.Roster = append(amqResult.Roster, f.sourceRoster...)
	if len(f.sourceRoster) > 0 && amqResult.AMQ == nil {
		amqResult.AMQ = &board.AMQContext{BaseRoot: store.BaseRoot, Sessions: []board.SessionInfo{{Path: store.BaseRoot}}}
	}
	acquisition := board.Acquisition{ProjectID: store.ProjectID, Input: board.Input{Dir: dir, Known: map[string]string{"fresh-123": "open"}, Now: time.Now(), Results: []board.NamedResult{{Name: "amq", Result: amqResult}, {Name: "beads", Result: board.Result{Status: board.StatusOK, Namespace: filepath.Join(dir, ".beads"), ObservedAt: time.Now(), Items: []board.Item{{Ref: board.Ref{Kind: board.RefBead, ID: "fresh-123"}, Title: "A task", Structural: true}}}}, {Name: "amq-history", Result: history}}}, Messages: messages, AnswerReceipts: answerReceipts, Evidence: blobs}
	if err := store.Commit(ctx, acquisition); err != nil {
		t.Fatal(err)
	}
	state, err = store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.model = state.Project(board.DefaultConfig(), time.Now(), "test")
	f.key = store.BaseRoot + "#" + sent.ID
	live := board.Live{WriteToken: "fixture-write-authority", AnswerNotice: ownerAnswerNotice(pinned), Submit: ownerAnswer(ctx, store, pinned), Gate: ownerGate(ctx, store, pinned, nil), Now: time.Now,
		Load:  func() (board.FileConfig, []string) { return board.FileConfig{Board: board.DefaultConfig()}, nil },
		Build: func(context.Context, board.FileConfig) board.Model { return f.model },
		Logf:  func(format string, args ...any) { fmt.Fprintf(&f.log, format, args...) }}
	live.Refresh(ctx)
	f.handler = live.Handler("read", actionHost)
	return f
}

// newDecisionRecordFixture is newAnswerFixture with the opener sent as a
// decision record addressed to the owner.
func withSiblingStatus(f *answerFixture) {
	ownerRoot := filepath.Join(filepath.Dir(f.rootDir), "owner")
	f.run("send", "--root", ownerRoot, "--me", "worker", "--to", "asker", "--kind", "status", "--notify", "passive", "--thread", "publish", "--body", "Status for a different session's asker")
}

func newDecisionRecordFixture(t *testing.T, exe string, opts ...func(*answerFixture)) *answerFixture {
	t.Helper()
	return newAnswerFixtureMode(t, exe, "", true, false, "", opts...)
}

func newDecisionRecordScenario(t *testing.T, exe, scenario string) *answerFixture {
	t.Helper()
	opts := []func(*answerFixture){func(f *answerFixture) {
		f.staticRouteValidation = true
	}}
	if scenario == "sibling_session" || scenario == "peer_project" {
		opts = append(opts, withSiblingStatus)
	}
	if scenario == "base_root" {
		return newAnswerFixtureMode(t, exe, "", true, true, "")
	}
	return newAnswerFixtureMode(t, exe, "", true, false, scenario, opts...)
}

// newAnswerFixture builds the fixture, letting a test edit the mailboxes
// after the opener is sent and before the board first reads them.
func newAnswerFixture(t *testing.T, exe, replyStartedURL string, opts ...func(*answerFixture)) *answerFixture {
	t.Helper()
	opts = append([]func(*answerFixture){func(f *answerFixture) {
		f.staticRouteValidation = true
	}}, opts...)
	return newAnswerFixtureMode(t, exe, replyStartedURL, false, false, "", opts...)
}

func writeAnswerFixtureMessage(t *testing.T, root, sourceRoot, from string, to []string, threadID, kind, body string, context map[string]any) string {
	t.Helper()
	return writeAnswerFixtureMessageWithLabels(t, root, sourceRoot, from, to, threadID, kind, body, context, nil)
}

func writeAnswerFixtureMessageWithLabels(t *testing.T, root, sourceRoot, from string, to []string, threadID, kind, body string, context map[string]any, labels []string) string {
	t.Helper()
	id, err := format.NewMessageID(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	priority := format.DefaultPriority(kind)
	notify := ""
	if kind == format.KindDecision {
		priority, notify = format.PriorityLow, format.NotifyPassive
	}
	replyTo := ""
	if root != sourceRoot && filepath.Base(filepath.Dir(root)) == ".agent-mail" {
		replyTo = from + "@source"
	}
	message := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: id, From: from, To: to,
		Thread: threadID, Created: time.Now().UTC().Format(time.RFC3339Nano),
		Kind: kind, Notify: notify, Priority: priority,
		Context: context, ReplyTo: replyTo, Labels: labels,
	}, Body: body}
	data, err := message.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, recipient := range to {
		if err := os.WriteFile(filepath.Join(root, "agents", recipient, "inbox", "new", id+".md"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sourceRoot, "agents", from, "outbox", "sent", id+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *answerFixture) request(body string) *http.Request {
	selection := f.key
	for _, item := range f.model.Inbox.Items {
		if strings.HasSuffix(item.ID, "#"+f.opener) {
			selection = item.ID
		}
	}
	for _, item := range f.model.Inbox.Decided {
		if strings.HasSuffix(item.ID, "#"+f.opener) {
			selection = item.ID
		}
	}
	key, _ := json.Marshal(selection)
	r := httptest.NewRequest("POST", "http://"+actionHost+"/read/actions", strings.NewReader(strings.ReplaceAll(body, `"$ITEM"`, string(key))))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://"+actionHost)
	r.Header.Set("X-AMQ-Write-Token", "fixture-write-authority")
	return r
}

func (f *answerFixture) serve(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func (f *answerFixture) answers(t *testing.T) []thread.Entry {
	t.Helper()
	entries, err := thread.Collect(f.rootDir, "publish", []string{"asker"}, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(entries, func(e thread.Entry) bool { return e.Kind != "answer" })
}

// The page's Acknowledge button writes the same passive status reply as the
// card's acknowledgement command and keeps the question open, without
// turning it into an answer.
func TestOwnerAcknowledgeUsesExistingPassiveStatusReply(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	w := f.serve(f.request(`{"action":"answer","item":"$ITEM","disposition":"acknowledge","text":"Acknowledged."}`))
	if w.Code != http.StatusOK {
		t.Fatalf("acknowledge status = %d, want %d: %s", w.Code, http.StatusOK, w.Body.String())
	}
	if got := len(f.answers(t)); got != 0 {
		t.Fatalf("acknowledge delivered %d answers, want none", got)
	}
	raw := f.run("thread", "--root", f.rootDir, "--id", "publish", "--agents", "asker", "--include-body", "--json")
	var entries []thread.Entry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	var acknowledgements []thread.Entry
	for _, entry := range entries {
		if entry.Kind == format.KindStatus && entry.From == thread.HumanHandle && slices.Equal(entry.Refs, []string{f.opener}) {
			acknowledgements = append(acknowledgements, entry)
		}
	}
	if len(acknowledgements) != 1 {
		t.Fatalf("acknowledgements = %d, want 1: %s", len(acknowledgements), raw)
	}
	ack := acknowledgements[0]
	if strings.TrimSpace(ack.Body) != "Acknowledged." || ack.Notify != format.NotifyPassive || len(ack.Labels) != 0 {
		t.Fatalf("acknowledgement differs from the existing command: %+v", ack)
	}
	open := f.run("thread", "open", "--root", filepath.Join(f.store.BaseRoot, "owner"), "--max-age", "0", "--json")
	if !bytes.Contains(open, []byte(f.opener)) {
		t.Fatalf("acknowledgement settled the open question: %s", open)
	}
}

func TestOwnerMessageRefusesAmbiguousPublicKey(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	model := state.Project(board.DefaultConfig(), time.Now(), "test")
	const id = "2026-12-10T00-00-00.000Z_pid1_cccccccc"
	a, b := "/r/f5d14058f6f4", "/r/11cc4bdb721e"
	state.Messages = map[string]board.Message{
		a + "#" + id: {Key: a + "#" + id, ID: id},
		b + "#" + id: {Key: b + "#" + id, ID: id},
	}
	public := model.PublicMessageKey(a + "#" + id)
	state.Messages[public] = board.Message{Key: public, ID: id}
	for _, action := range []string{"answer", "overrule", "withdraw-order", "change-order"} {
		t.Run(action, func(t *testing.T) {
			_, err := planOwnerMessage("/r/base", state, model, board.AnswerRequest{Action: action, Item: public})
			if err == nil || !strings.Contains(err.Error(), "message not found") {
				t.Fatalf("ambiguous public key reached owner planning: %v", err)
			}
		})
	}
}

func TestOwnerAnswersOlderItemByPublicID(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	if err := os.WriteFile(filepath.Join(f.projectDir, ".amqrc"), []byte(`{"root":".agent-mail","obligation_max_age":"1ns"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cfg := board.DefaultConfig()
	cfg.ObligationMaxAge = "1ns"
	model := state.ProjectFresh(cfg, time.Now(), "test", f.store.Freshness())
	publicKey := model.PublicMessageKey(f.key)
	if model.Inbox.Older == nil || len(model.Inbox.Older.Owner) != 1 || model.Inbox.Older.Owner[0].ID != publicKey {
		t.Fatalf("older owner projection = %+v", model.Inbox.Older)
	}
	result := submitAnswer(t.Context(), f.store, f.env, state, board.AnswerRequest{Action: "answer", Item: publicKey, Option: "Later"}, func(context.Context) bool { return true })
	if result.ID == "" {
		t.Fatalf("older public-key answer failed: %+v", result)
	}
	raw := f.run("thread", "--root", filepath.Join(f.store.BaseRoot, "owner"), "--id", "publish", "--agents", "user", "--include-body", "--json")
	var entries []thread.Entry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	answered := false
	for _, entry := range entries {
		if entry.Kind == "answer" && entry.From == thread.HumanHandle {
			answered = true
		}
	}
	if !answered {
		t.Fatalf("older public-key answer was not delivered: %s", raw)
	}
}

func TestOwnerAnswerRefusesSeatActor(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "", func(f *answerFixture) { f.actor = "asker" })
	page := httptest.NewRecorder()
	f.handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "http://"+actionHost+"/read/", nil))
	match := regexp.MustCompile(`data-write-token="([^"]+)"`).FindSubmatch(page.Body.Bytes())
	if len(match) != 2 {
		t.Fatalf("page has no write credential: status=%d", page.Code)
	}
	if !strings.Contains(page.Body.String(), "board pinned to seat asker") {
		t.Fatal("page does not warn that a seat-pinned board disables answers")
	}
	req := f.request(`{"action":"answer","item":"$ITEM","option":"Later"}`)
	req.Header.Set("X-AMQ-Write-Token", string(match[1]))
	w := f.serve(req)
	if w.Code != http.StatusConflict {
		t.Fatalf("seat actor answer status = %d, want %d: %s", w.Code, http.StatusConflict, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "pinned to seat") {
		t.Fatalf("seat actor refusal does not name its cause: %s", w.Body.String())
	}
	if got := len(f.answers(t)); got != 0 {
		t.Fatalf("seat actor delivered %d owner answers", got)
	}
}

func TestOwnerAnswerAllowsLegacyAccountAliasNotice(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	writeLegacyAccountAliasConfig(t, "openai", filepath.Join(home, ".codex"))
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	w := f.serve(f.request(`{"action":"answer","item":"$ITEM","option":"Later"}`))
	if w.Code != http.StatusOK {
		t.Fatalf("answer with retired alias notice status = %d: %s", w.Code, w.Body.String())
	}
	if got := len(f.answers(t)); got != 1 {
		t.Fatalf("retired alias notice blocked owner delivery: %d answers", got)
	}
}

func TestOwnerAnswerReportsValidatorSubprocessFailure(t *testing.T) {
	testOwnerAnswerReportsValidatorFailure(t, "subprocess failure", "fail", "AMQ validation command failed")
}

func TestOwnerAnswerReportsValidatorIdentityMismatch(t *testing.T) {
	testOwnerAnswerReportsValidatorFailure(t, "real identity mismatch", "mismatch", "owner mailbox identity changed")
}

func testOwnerAnswerReportsValidatorFailure(t *testing.T, name, mode, want string) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake validator")
	}
	var logs bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	t.Run(name, func(t *testing.T) {
		logs.Reset()
		dir := t.TempDir()
		arm, count, modeFile := filepath.Join(dir, "arm"), filepath.Join(dir, "count"), filepath.Join(dir, "mode")
		real := buildAnswerCLI(t)
		wrapper := filepath.Join(dir, "amq")
		script := "#!/bin/sh\n" +
			"if [ \"$1\" != env ] || [ ! -f " + shellQuote(arm) + " ]; then exec " + shellQuote(real) + " \"$@\"; fi\n" +
			"count=$(cat " + shellQuote(count) + " 2>/dev/null || printf 0)\n" +
			"count=$((count + 1))\n" +
			"printf '%s' \"$count\" > " + shellQuote(count) + "\n" +
			"if [ \"$count\" -ne 5 ]; then exec " + shellQuote(real) + " \"$@\"; fi\n" +
			"if [ \"$(cat " + shellQuote(modeFile) + ")\" = fail ]; then printf 'validator exploded\\n' >&2; exit 23; fi\n" +
			shellQuote(real) + " \"$@\" | sed -E 's/\"root_id\"[[:space:]]*:[[:space:]]*\"[^\"]*\"/\"root_id\":\"different\"/'\n"
		if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		f := newAnswerFixture(t, wrapper, "", func(f *answerFixture) { f.staticRouteValidation = false })
		state, err := f.store.ReadContext(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for path, body := range map[string]string{arm: "", count: "0", modeFile: mode} {
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		result := submitAnswer(t.Context(), f.store, f.env, state, board.AnswerRequest{Action: "answer", Item: f.key, Option: "Later"}, func(context.Context) bool { return true })
		if !strings.Contains(result.Reason, want) || mode == "fail" && strings.Contains(result.Reason, "validator exploded") {
			t.Fatalf("validator result = %+v; want %q", result, want)
		}
		if mode == "fail" && !strings.Contains(logs.String(), "validator exploded") {
			t.Fatalf("private validation log lost the diagnostic: %q", logs.String())
		}
		if got := len(f.answers(t)); got != 0 {
			t.Fatalf("validator refusal delivered %d answers", got)
		}
	})
}

func TestOwnerAnswerAllowsOwnerActor(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "", func(f *answerFixture) { f.actor = thread.HumanHandle })
	w := f.serve(f.request(`{"action":"answer","item":"$ITEM","option":"Later"}`))
	if w.Code != http.StatusOK {
		t.Fatalf("owner actor answer status = %d: %s", w.Code, w.Body.String())
	}
	if got := len(f.answers(t)); got != 1 {
		t.Fatalf("owner actor delivered %d answers, want 1", got)
	}
}

// A board.json the last release accepted may name the removed Work and New
// team pages. It still loads with no warning, so a page answer goes out.
func TestOwnerAnswerAcceptsBoardConfigFromTheLastRelease(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	dir := filepath.Join(f.model.Dir, ".amq")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"pages":["newteam","inbox","flow","projects"],"landing_view":"flow"}`
	if err := os.WriteFile(filepath.Join(dir, board.ConfigFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	w := f.serve(f.request(`{"action":"answer","item":"$ITEM","option":"Later"}`))
	if w.Code != http.StatusOK || len(f.answers(t)) != 1 {
		t.Fatalf("answer with a last-release board.json: HTTP %d: %s", w.Code, w.Body.String())
	}
}

// A browser answer is delivered through the original reply route, including
// a free answer outside the options the asker offered.
func TestOwnerAnswerDeliversInTheOriginalThreadOption(t *testing.T) {
	t.Parallel()
	testOwnerAnswerDeliversInTheOriginalThread(t, "option")
}
func TestOwnerAnswerDeliversInTheOriginalThreadOwnWords(t *testing.T) {
	t.Parallel()
	testOwnerAnswerDeliversInTheOriginalThread(t, "own words")
}
func TestOwnerAnswerDeliversInTheOriginalThreadLong(t *testing.T) {
	t.Parallel()
	testOwnerAnswerDeliversInTheOriginalThread(t, "long answer")
}
func TestOwnerAnswerDeliversInTheOriginalThreadExactLimit(t *testing.T) {
	t.Parallel()
	testOwnerAnswerDeliversInTheOriginalThread(t, "exact byte limit")
}
func TestOwnerAnswerDeliversInTheOriginalThreadEscapedLimit(t *testing.T) {
	t.Parallel()
	testOwnerAnswerDeliversInTheOriginalThread(t, "escaped text at byte limit")
}
func TestOwnerAnswerDeliversInTheOriginalThreadDisconnect(t *testing.T) {
	t.Parallel()
	testOwnerAnswerDeliversInTheOriginalThread(t, "disconnect")
}

func testOwnerAnswerDeliversInTheOriginalThread(t *testing.T, selected string) {
	t.Helper()
	if selected == "disconnect" {
		testOwnerAnswerDisconnect(t)
		return
	}
	matched := 0
	for _, tc := range []struct{ name, field, body string }{
		{"option", "option", "Later"},
		{"own words", "text", "@neither: choose another time"},
		{"long answer", "text", strings.Repeat("x", 5<<10)},
		{"exact byte limit", "text", strings.Repeat("x", 64<<10)},
		{"escaped text at byte limit", "text", strings.Repeat("\x01", 64<<10)},
	} {
		if tc.name != selected {
			continue
		}
		matched++
		t.Run(tc.name, func(t *testing.T) {
			f := newAnswerFixture(t, buildAnswerCLI(t), "")
			body, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatal(err)
			}
			w := f.serve(f.request(fmt.Sprintf(`{"action":"answer","item":"$ITEM","%s":%s}`, tc.field, body)))
			var result board.AnswerResult
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 {
				t.Fatalf("answer status %d: %+v", w.Code, result)
			}
			entries := f.answers(t)
			if len(entries) != 1 {
				t.Fatalf("delivered %d answers", len(entries))
			}
			e := entries[0]
			if result.Recipient != "asker" || result.ID != e.ID || e.From != "user" || !slices.Equal(e.To, []string{"asker"}) || e.Thread != "publish" || !slices.Equal(e.Refs, []string{f.opener}) || strings.TrimSuffix(e.Body, "\n") != tc.body {
				t.Fatalf("reply %+v, delivered %+v", result, e)
			}
			if got := fmt.Sprint(e.Context["owner_proof"]); got != "map[proof:click surface:board]" {
				t.Fatalf("owner_proof = %s", got)
			}
		})
	}
	if matched != 1 {
		t.Fatalf("owner answer selector %q matched %d rows", selected, matched)
	}
}

func testOwnerAnswerDisconnect(t *testing.T) {
	t.Helper()
	// Security review of x36b.1 observed a disconnected browser killing
	// the reply process before it could write the owner's outbox.
	t.Run("disconnect after dispatch", func(t *testing.T) {
		ctx, disconnect := context.WithCancel(t.Context())
		defer disconnect()
		started := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { disconnect() }))
		defer started.Close()
		f := newAnswerFixture(t, buildAnswerCLI(t), started.URL)
		req := f.request(`{"action":"answer","item":"$ITEM","option":"Later"}`).WithContext(ctx)
		w := f.serve(req)
		answers := f.answers(t)
		sent, err := thread.Collect(filepath.Join(f.model.Dir, ".agent-mail", "owner"), "publish", []string{"user"}, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		sent = slices.DeleteFunc(sent, func(e thread.Entry) bool { return e.Kind != "answer" })
		if ctx.Err() == nil || w.Code != 200 || len(answers) != 1 || len(sent) != 1 || sent[0].ID != answers[0].ID {
			t.Fatalf("disconnect at reply start: HTTP %d, asker inbox %d, owner outbox %d", w.Code, len(answers), len(sent))
		}
	})
}

// An overrule is a todo on the original decision, delivered to its decider.
// A second click resolves the same record under the action lock and refuses.
func TestOwnerOverruleDeliversTodoInTheOriginalThread(t *testing.T) {
	t.Parallel()
	f := newDecisionRecordFixture(t, buildAnswerCLI(t))
	if len(f.model.Inbox.Decided) != 1 || f.model.Inbox.Decided[0].Replied != "" {
		t.Fatalf("decided fixture = %+v", f.model.Inbox.Decided)
	}
	const good = `{"action":"overrule","item":"$ITEM","option":"Today"}`
	w := f.serve(f.request(good))
	var result board.AnswerResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 {
		t.Fatalf("overrule status %d: %+v", w.Code, result)
	}
	raw := f.run("thread", "--root", f.rootDir, "--id", "publish", "--agents", "asker", "--include-body", "--json")
	var entries []thread.Entry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	var todos []thread.Entry
	for _, e := range entries {
		if e.Kind == "todo" {
			todos = append(todos, e)
		}
	}
	if len(todos) != 1 {
		t.Fatalf("delivered %d todos", len(todos))
	}
	e := todos[0]
	if result.Recipient != "asker" || result.ID != e.ID || e.From != "user" || !slices.Equal(e.To, []string{"asker"}) || e.Thread != "publish" || !slices.Equal(e.Refs, []string{f.opener}) || strings.TrimSuffix(e.Body, "\n") != "Overrule: choose Today" {
		t.Fatalf("result %+v, delivered %+v", result, e)
	}
	if second := f.serve(f.request(good)); second.Code != 409 {
		t.Fatalf("second click: HTTP %d, want 409", second.Code)
	}
}

// Acceptance of agent-message-queue-x36b.20: a base-root decision had no
// overrule, and ordinary owner answers shared the missing requester route.
func TestOwnerAnswerWorksInBaseRoot(t *testing.T) {
	t.Parallel()
	testOwnerAnswerAndOverruleWorkInBaseRoot(t, false)
}
func TestOwnerOverruleWorksInBaseRoot(t *testing.T) {
	t.Parallel()
	testOwnerAnswerAndOverruleWorkInBaseRoot(t, true)
}
func testOwnerAnswerAndOverruleWorkInBaseRoot(t *testing.T, decision bool) {
	t.Helper()
	name := "answer"
	if decision {
		name = "overrule"
	}
	t.Run(name, func(t *testing.T) {
		f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", decision, true, "")
		action, option := "answer", "Later"
		if decision {
			action, option = "overrule", "Today"
			if len(f.model.Inbox.Decided) != 1 || f.model.Inbox.Decided[0].NoOverrule != "" {
				t.Fatalf("base record has no overrule: %+v", f.model.Inbox.Decided)
			}
		}
		good := `{"action":"` + action + `","item":"$ITEM","option":"` + option + `"}`
		req := f.request(good)
		req.Header.Del("X-AMQ-Write-Token")
		if w := f.serve(req); w.Code != 403 {
			t.Fatalf("missing token HTTP %d", w.Code)
		}
		if w := f.serve(f.request(good)); w.Code != 200 {
			t.Fatalf("%s HTTP %d: %s", action, w.Code, w.Body.String())
		}
		var replies []thread.Entry
		if decision {
			var entries []thread.Entry
			raw := f.run("thread", "--root", f.rootDir, "--id", "publish", "--agents", "asker", "--include-body", "--json")
			if err := json.Unmarshal(raw, &entries); err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if e.Kind == "todo" {
					replies = append(replies, e)
				}
			}
		} else {
			replies = f.answers(t)
		}
		if len(replies) != 1 || replies[0].Thread != "publish" || !slices.Equal(replies[0].Refs, []string{f.opener}) {
			t.Fatalf("base-root replies %+v", replies)
		}
		if decision {
			if w := f.serve(f.request(good)); w.Code != 409 {
				t.Fatalf("second overrule HTTP %d", w.Code)
			}
		}
	})
}

// A reciprocal peer decision has a different project root even when its
// session and handle match a local mailbox.
func sendPeerDecisionForOwner(t *testing.T, project, base string, runner execRunner) []byte {
	t.Helper()
	peer := filepath.Join(project, "peer")
	peerBase := filepath.Join(peer, ".agent-mail")
	if err := os.Mkdir(peer, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", peer).CombinedOutput(); err != nil {
		t.Fatalf("init peer: %v: %s", err, out)
	}
	conf := func(dir, name, peerName, peerRoot string) {
		data, err := json.Marshal(map[string]any{"root": ".agent-mail", "project": name, "peers": map[string]string{peerName: peerRoot}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".amqrc"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	conf(project, "local-probe", "peer-probe", peerBase)
	conf(peer, "peer-probe", "local-probe", base)
	envFor := func(root string) []string {
		out := slices.DeleteFunc(slices.Clone(runner.amqEnv), func(s string) bool { return strings.HasPrefix(s, "AM_ROOT=") })
		return append(out, "AM_ROOT="+root)
	}
	run := func(argv ...string) []byte {
		t.Helper()
		r := runner
		r.amqEnv = envFor(peerBase)
		out, err := r.Run(t.Context(), peer, append([]string{"amq"}, argv...))
		if err != nil {
			t.Fatalf("peer %v: %v", argv, err)
		}
		return out
	}
	run("init", "--root", peerBase, "--agents", "asker,user")
	provisionAnswerSession(t, peerBase, "owner", []string{"asker", "user"})
	r := runner
	r.amqEnv = envFor(filepath.Join(peerBase, "owner"))
	out, err := r.Run(t.Context(), peer, []string{"amq", "send", "--project", "local-probe", "--session", "owner", "--me", "asker", "--to", "user", "--kind", "decision", "--thread", "publish", "--body", "Went with Later", "--context", `{"decision":{"options":[{"label":"Today"},{"label":"Later"}],"decided":"Later","door":"two-way","undo":"move the date back"}}`, "--json"})
	if err != nil {
		t.Fatalf("peer send: %v", err)
	}
	return out
}

// Acceptance of agent-message-queue-x36b.21, from the post-merge board audit
// 1715_sibling_handle_in_same_thread: every route verifies and answers the
// original decider, not a same-named handle that received other thread mail.
func TestOverruleFindsTheDeciderNamedSession(t *testing.T) {
	t.Parallel()
	testOverruleFindsTheDecider(t, "named_session")
}
func TestOverruleFindsTheDeciderSibling(t *testing.T) {
	t.Parallel()
	testOverruleFindsTheDecider(t, "sibling_session")
}
func TestOverruleFindsTheDeciderMultiRecipient(t *testing.T) {
	t.Parallel()
	testOverruleFindsTheDecider(t, "multi_recipient")
}
func TestOverruleFindsTheDeciderBaseRoot(t *testing.T) {
	t.Parallel()
	testOverruleFindsTheDecider(t, "base_root")
}
func TestOverruleFindsTheDeciderPeerProject(t *testing.T) {
	t.Parallel()
	testOverruleFindsTheDecider(t, "peer_project")
}
func testOverruleFindsTheDecider(t *testing.T, selected string) {
	matched := 0
	for _, tc := range []struct {
		name         string
		expectedRoot func(*answerFixture) string
	}{
		{"named_session", func(f *answerFixture) string { return filepath.Join(filepath.Dir(f.rootDir), "owner") }},
		{"sibling_session", func(f *answerFixture) string { return f.rootDir }},
		{"multi_recipient", func(f *answerFixture) string { return f.rootDir }},
		{"base_root", func(f *answerFixture) string { return f.rootDir }},
		{"peer_project", func(f *answerFixture) string { return filepath.Join(f.projectDir, "peer", ".agent-mail", "owner") }},
	} {
		if tc.name != selected {
			continue
		}
		matched++
		t.Run(tc.name, func(t *testing.T) {
			f := newDecisionRecordScenario(t, buildAnswerCLI(t), tc.name)
			expectedRoot := tc.expectedRoot(f)
			wrongRoot := filepath.Join(filepath.Dir(f.rootDir), "owner")
			if wrongRoot == expectedRoot {
				wrongRoot = f.rootDir
			}
			original := func(root string) bool {
				if entries := auditEntries(t, f, root, "asker"); len(entries) == 0 {
					return false
				}
				return slices.ContainsFunc(auditEntries(t, f, root, "asker"), func(e thread.Entry) bool { return e.ID == f.opener })
			}
			if tc.name == "named_session" || tc.name == "base_root" {
				e := auditEntries(t, f, expectedRoot, "asker")
				if len(e) != 1 || e[0].ReplyTo != "" || e[0].ReplyProject != "" {
					t.Fatalf("local record unexpectedly names another route: %+v", e)
				}
			}
			if !original(expectedRoot) {
				t.Fatalf("the original decision is not in its decider mailbox %s: %+v", expectedRoot, auditEntries(t, f, expectedRoot, "asker"))
			}
			w := f.serve(f.request(`{"action":"overrule","item":"$ITEM","option":"Today"}`))
			if w.Code != http.StatusOK || len(auditTodos(t, f, expectedRoot)) != 1 || len(auditTodos(t, f, wrongRoot)) != 0 {
				t.Fatalf("decider route: HTTP %d, %d right todos, %d wrong todos: %s", w.Code, len(auditTodos(t, f, expectedRoot)), len(auditTodos(t, f, wrongRoot)), w.Body.String())
			}
			w = f.serve(f.request(`{"action":"overrule","item":"$ITEM","option":"Today"}`))
			if w.Code != http.StatusConflict || len(auditTodos(t, f, expectedRoot)) != 1 || len(auditTodos(t, f, wrongRoot)) != 0 {
				t.Fatalf("stale second click: HTTP %d, %d right todos, %d wrong todos: %s", w.Code, len(auditTodos(t, f, expectedRoot)), len(auditTodos(t, f, wrongRoot)), w.Body.String())
			}
		})
	}
	if matched != 1 {
		t.Fatalf("overrule scenario selector %q matched %d rows", selected, matched)
	}
}

// Regression from the post-merge audit 1713_receipt_belongs_to_exact_answer,
// agent-message-queue-x36b.22: only a receipt for the answer itself proves read.
func TestAnswerReceiptBelongsToExactAnswer(t *testing.T) {
	t.Parallel()
	// Only a question without a decision takes a corrected answer.
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "ordinary")
	ownerRoot := filepath.Join(filepath.Dir(f.rootDir), "owner")
	send := func(body string) string {
		var result struct {
			ID string `json:"id"`
		}
		raw := f.run("reply", "--root", ownerRoot, "--me", "user", "--id", f.opener, "--kind", "answer", "--body", body, "--json")
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		return result.ID
	}
	first, second := send("Original answer"), send("Corrected answer")
	f.run("read", "--session", "source", "--me", "asker", "--id", second, "--json")
	var receipts struct {
		Receipts []json.RawMessage `json:"receipts"`
	}
	raw := f.run("receipts", "list", "--root", f.rootDir, "--me", "asker", "--msg-id", first, "--stage", "drained", "--json")
	if err := json.Unmarshal(raw, &receipts); err != nil || len(receipts.Receipts) != 0 {
		t.Fatalf("first answer has a receipt in the fixture: %s (%v)", raw, err)
	}
	h, rows, blobs, answerReceipts := source.ReadHistory(t.Context(), f.env, f.store.BaseRoot, nil, nil)
	if h.Status != board.StatusOK {
		t.Fatalf("history status %v: %+v", h.Status, h)
	}
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	next, err := f.store.CommitState(t.Context(), board.Acquisition{ProjectID: state.ProjectID, Input: board.Input{Dir: state.Input.Dir, Now: now, Results: []board.NamedResult{{Name: "amq-history", Result: h}}}, Messages: rows, AnswerReceipts: answerReceipts, Evidence: blobs})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]board.AnsweredItem{}
	for _, item := range next.Project(board.DefaultConfig(), now, "test").Inbox.Answered {
		separator := strings.LastIndexByte(item.ID, '#')
		if separator < 0 {
			t.Fatalf("public answered ID has no message separator: %q", item.ID)
		}
		byID[item.ID[separator+1:]] = item
	}
	if len(byID) != 2 || byID[first].ReadBy != "" || byID[second].ReadBy != "asker" {
		t.Fatalf("read evidence did not stay with the answer it describes: %+v", byID)
	}
}

// A descendant overrule carries the first decision in its inherited refs.
// The first decision's click must still pass the source-of-record recheck.
func TestOwnerOverruleRecheckUsesDirectParent(t *testing.T) {
	t.Parallel()
	f := newDecisionRecordFixture(t, buildAnswerCLI(t), func(f *answerFixture) {
		var second struct{ ID string }
		raw := f.run("send", "--from-session", "source", "--session", "owner", "--me", "asker", "--to", "user", "--kind", "decision", "--body", "Descendant chose Later", "--thread", "publish", "--refs", f.opener, "--context", `{"decision":{"options":[{"label":"Today"},{"label":"Later"}],"decided":"Later","door":"two-way","undo":"move the date back"}}`, "--json")
		if err := json.Unmarshal(raw, &second); err != nil {
			t.Fatal(err)
		}
		ownerRoot := filepath.Join(filepath.Dir(f.rootDir), "owner")
		f.run("reply", "--root", ownerRoot, "--me", "user", "--id", second.ID, "--kind", "todo", "--body", "Overrule: choose Today")
	})
	var first *board.DecidedRecord
	for i := range f.model.Inbox.Decided {
		if strings.HasSuffix(f.model.Inbox.Decided[i].ID, "#"+f.opener) {
			first = &f.model.Inbox.Decided[i]
		}
	}
	if first == nil || first.Replied != "" || len(first.Overrule) == 0 {
		t.Fatalf("the first decision is not actionable after its descendant was overruled: %+v", first)
	}
	w := f.serve(f.request(`{"action":"overrule","item":"$ITEM","option":"Today"}`))
	if w.Code != http.StatusOK {
		t.Fatalf("first decision overrule status = %d: %s", w.Code, w.Body.String())
	}
	todos := 0
	for _, entry := range auditEntries(t, f, f.rootDir, "asker") {
		if entry.Kind == "todo" {
			todos++
		}
	}
	if todos != 2 || len(auditTodos(t, f, f.rootDir)) != 1 {
		t.Fatalf("delivered todos = %d, want both records overruled, including the first-record target", todos)
	}
}

// A served overrule resolves against a decided record, never a command or an
// option a stale page offers. The shared protocol refusal table above covers
// origins, tokens, malformed bodies and request size for both action kinds.
// Store-gate review: a live quiet-watch stamp authorizes the same fresh read
// the page offers, not a new answer on missing or foreign evidence.
func TestOwnerAnswerUsesTheCurrentPublicationStamp(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	state.PublishedAt = now.Add(-31 * time.Minute)
	f.env.Now = func() time.Time { return now }
	runner := f.env.Run.(execRunner)
	runner.amqValidate = func(context.Context) error { return nil }
	f.env.Run = runner
	ctx := t.Context()
	request := board.AnswerRequest{Action: "answer", Item: f.key, Option: "Later"}
	versionMatches := func(context.Context) bool { return true }
	if result := submitAnswer(ctx, f.store, f.env, state, request, versionMatches); result.Reason != "update first: the published view is stale" || len(f.answers(t)) != 0 {
		t.Fatalf("missing stamp did not refuse: %+v", result)
	}
	if err := f.store.WriteFreshness(state, now); err != nil {
		t.Fatal(err)
	}
	if result := submitAnswer(ctx, f.store, f.env, state, request, versionMatches); result.Reason != "" || result.ID == "" || result.Recipient != "asker" || len(f.answers(t)) != 1 {
		t.Fatalf("a matching completed pass did not deliver: %+v", result)
	}
}

// The owner's refusals leave mail alone, for both modes: the answer face
// refuses transport, authority, and shape cases; the overrule face refuses
// decision cases. One table, one "delivered nothing" check per mode.
func TestOwnerOverruleRefusalsLeaveMailAlone(t *testing.T) {
	t.Parallel()
	testOwnerOverruleRefusalsLeaveMailAlone(t)
}
func TestOwnerAnswerRefusalsLeaveMailAlone(t *testing.T) {
	t.Parallel()
	testOwnerAnswerRefusalsLeaveMailAlone(t)
}

func testOwnerOverruleRefusalsLeaveMailAlone(t *testing.T) {
	t.Run("overrule", func(t *testing.T) {
		f := newDecisionRecordFixture(t, buildAnswerCLI(t))
		for _, tc := range []struct{ name, body string }{
			{"unknown record", `{"action":"overrule","item":"missing","option":"Today"}`},
			{"taken option", `{"action":"overrule","item":"$ITEM","option":"Later"}`},
			{"unknown option", `{"action":"overrule","item":"$ITEM","option":"Tomorrow"}`},
			{"question is not a record", `{"action":"overrule","item":"$FOREIGN","option":"Today"}`},
			{"record is not a question", `{"action":"answer","item":"$ITEM","option":"Today"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				w := f.serve(f.request(tc.body))
				if w.Code != 409 {
					t.Fatalf("HTTP %d, want 409: %s", w.Code, w.Body.String())
				}
			})
		}
		if got := len(f.answers(t)); got != 0 {
			t.Fatalf("refusals delivered %d replies", got)
		}
	})
}

func testOwnerAnswerRefusalsLeaveMailAlone(t *testing.T) {
	t.Run("answer", func(t *testing.T) {
		exe := buildAnswerCLI(t)
		f := newAnswerFixture(t, exe, "")
		const good = `{"action":"answer","item":"$ITEM","option":"Later"}`
		for _, tc := range []struct {
			name, body string
			change     func(*http.Request)
			status     int
		}{
			{"host", good, func(r *http.Request) { r.Host = "elsewhere" }, 403},
			{"path", good, func(r *http.Request) { r.URL.Path = "/other/actions" }, 404},
			{"preflight", good, func(r *http.Request) { r.Method = "OPTIONS" }, 405},
			{"foreign origin", good, func(r *http.Request) { r.Header.Set("Origin", "https://elsewhere.invalid") }, 403},
			{"missing origin", good, func(r *http.Request) { r.Header.Del("Origin") }, 403},
			{"missing token", good, func(r *http.Request) { r.Header.Del("X-AMQ-Write-Token") }, 403},
			{"old token", good, func(r *http.Request) { r.Header.Set("X-AMQ-Write-Token", "previous") }, 403},
			{"content type", good, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
			{"unknown action", strings.Replace(good, `"answer"`, `"cancel"`, 1), nil, 400},
			{"overrule without an option", `{"action":"overrule","item":"$ITEM","text":"Today"}`, nil, 400},
			{"malformed", "{", nil, 400},
			{"additional field", strings.TrimSuffix(good, "}") + `,"argv":[]}`, nil, 400},
			{"duplicate", strings.TrimSuffix(good, "}") + `,"option":"Later"}`, nil, 400},
			{"option and text", strings.TrimSuffix(good, "}") + `,"text":"tomorrow"}`, nil, 400},
			{"trailing", good + " {}", nil, 400},
			{"too large", strings.Repeat(" ", (1<<20)+1), func(r *http.Request) { r.ContentLength = -1 }, 413},
			{"blank", `{"action":"answer","item":"$ITEM","text":" "}`, nil, 400},
			{"unknown item", strings.Replace(good, "$ITEM", "missing", 1), nil, 409},
			{"foreign item", "$FOREIGN", nil, 409},
			{"invalid option", strings.Replace(good, "Later", "later", 1), nil, 409},
		} {
			t.Run(tc.name, func(t *testing.T) {
				body := tc.body
				if body == "$FOREIGN" {
					body = strings.Replace(good, "$ITEM", foreignQuestion(t, f), 1)
				}
				r := f.request(body)
				if tc.change != nil {
					tc.change(r)
				}
				w := f.serve(r)
				if w.Code != tc.status || w.Header().Get("Access-Control-Allow-Origin") != "" {
					t.Fatalf("HTTP %d, want %d", w.Code, tc.status)
				}
			})
		}
		t.Run("UTF-8 byte limit", func(t *testing.T) {
			text := strings.Repeat("é", (64<<10)/2+1)
			w := f.serve(f.request(`{"action":"answer","item":"$ITEM","text":"` + text + `"}`))
			var result board.AnswerResult
			// The page shows the reason, so it is plain words with no byte count.
			want := "the answer is over the length limit"
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 400 || result.Reason != want {
				t.Fatalf("overlong answer: HTTP %d, reason %q, want %q", w.Code, result.Reason, want)
			}
			page := httptest.NewRecorder()
			f.handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "http://"+actionHost+"/read/", nil))
			if strings.Contains(page.Body.String(), "65536") || strings.Contains(page.Body.String(), "KiB") {
				t.Fatal("the answer form shows a byte count")
			}
		})
		// A question or review answered after the snapshot names the closed
		// outcome, so the page does not tell the owner to answer it again in a
		// terminal.
		for _, tc := range []struct {
			name, scenario, option, reason string
			replies                        func(*testing.T, *answerFixture) []thread.Entry
		}{
			{"already answered", "", "Later", "this question was already answered", func(t *testing.T, f *answerFixture) []thread.Entry { return f.answers(t) }},
			{"review already answered", "review_request", "Approve", "this review was already answered", reviewReplies},
		} {
			t.Run(tc.name, func(t *testing.T) {
				g := newAnswerFixtureMode(t, exe, "", false, false, tc.scenario)
				state, err := g.store.ReadContext(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				q := board.AnswerRequest{Action: "answer", Item: state.ProjectFresh(board.DefaultConfig(), time.Now(), "test", g.store.Freshness()).PublicMessageKey(g.key), Option: tc.option}
				always := func(context.Context) bool { return true }
				if first := submitAnswer(t.Context(), g.store, g.env, state, q, always); first.ID == "" {
					t.Fatalf("first answer failed: %+v", first)
				}
				if again := submitAnswer(t.Context(), g.store, g.env, state, q, always); again.ID != "" || again.Outcome != "closed" || again.Reason != tc.reason {
					t.Fatalf("second answer = %+v, want the closed outcome", again)
				}
				if got := len(tc.replies(t, g)); got != 1 {
					t.Fatalf("two answers delivered %d replies, want 1", got)
				}
			})
		}
		t.Run("stale publication", func(t *testing.T) {
			dir := filepath.Join(f.model.Dir, ".amq")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, board.ConfigFile)
			if err := os.WriteFile(path, []byte(`{"liveness_window":"1ns"}`), 0600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Remove(path); err != nil {
					t.Error(err)
				}
			})
			w := f.serve(f.request(good))
			if w.Code != 409 || !strings.Contains(w.Body.String(), "stale") {
				t.Fatalf("stale publication: %d %s", w.Code, w.Body.String())
			}
		})
		if got := len(f.answers(t)); got != 0 {
			t.Fatalf("refusals delivered %d answers", got)
		}
		t.Run("static export and logs", func(t *testing.T) {
			var page bytes.Buffer
			if err := board.WriteHTML(&page, f.model, ""); err != nil {
				t.Fatal(err)
			}
			for _, s := range []string{page.String(), f.log.String(), f.serve(httptest.NewRequest("GET", "http://"+actionHost+"/read/model.json", nil)).Body.String()} {
				if strings.Contains(s, "fixture-write-authority") || strings.Contains(s, `data-option="Later"`) {
					t.Fatal("live authority or a submit control escaped the live page")
				}
			}
			if !strings.Contains(page.String(), "Only you can do this, in a terminal. Ask the coordinator for the exact command.") {
				t.Fatal("static answer instruction missing")
			}
		})
		t.Run("concurrent duplicate", func(t *testing.T) {
			results := make(chan int, 2)
			for range 2 {
				go func() { results <- f.serve(f.request(good)).Code }()
			}
			codes := []int{<-results, <-results}
			slices.Sort(codes)
			if !slices.Equal(codes, []int{200, 409}) || len(f.answers(t)) != 1 {
				t.Fatalf("simultaneous POSTs returned %v", codes)
			}
		})
	})
}

// The page renders live controls only with authority and a plain static fallback.
func TestOwnerOverrulePageRendersLiveAndStaticControls(t *testing.T) {
	t.Parallel()
	f := newDecisionRecordFixture(t, buildAnswerCLI(t))
	if len(f.model.Inbox.Decided) != 1 || f.model.Inbox.Decided[0].ID == f.key || strings.Contains(f.model.Inbox.Decided[0].ID, f.rootDir) {
		t.Fatal("decision fixture did not project an opaque public selection key")
	}
	page := f.serve(httptest.NewRequest("GET", "http://"+actionHost+"/read/", nil)).Body.String()
	for _, want := range []string{`data-overrule="` + f.model.Inbox.Decided[0].ID + `"`, `data-overrule-option="Today"`, "Overrule: choose Today"} {
		if !strings.Contains(page, want) {
			t.Errorf("live page lacks %q", want)
		}
	}
	var static bytes.Buffer
	if err := board.WriteHTML(&static, f.model, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(static.String(), "data-overrule=") || !strings.Contains(static.String(), "This copy of the board is read-only. Open the live board to answer.") || strings.Contains(static.String(), "Copy overrule:") {
		t.Fatal("static page lost its read-only fallback or gained live authority")
	}
}

func foreignQuestion(t *testing.T, f *answerFixture) string {
	t.Helper()
	var entries []thread.Entry
	raw := f.run("thread", "--root", filepath.Join(f.model.Dir, ".agent-mail", "owner"), "--id", "internal", "--json")
	if err := json.Unmarshal(raw, &entries); err != nil || len(entries) != 1 {
		t.Fatal("foreign question missing")
	}
	value, _ := json.Marshal(filepath.Join(f.model.Dir, ".agent-mail") + "#" + entries[0].ID)
	return string(value[1 : len(value)-1])
}

func TestOwnerAnswerOneWayRefusesUnsignedRequests(t *testing.T) {
	t.Parallel()
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "one_way")
	if response := f.serve(f.request(`{"action":"answer","item":"$ITEM","option":"Later"}`)); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "require a passkey") || len(f.answers(t)) != 0 {
		t.Fatalf("unsigned one-way answer: HTTP %d body=%q", response.Code, response.Body.String())
	}
	if response := f.serve(f.request(`{"action":"answer","item":"$ITEM","text":"Later"}`)); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "require a passkey") || len(f.answers(t)) != 0 {
		t.Fatalf("free-text one-way answer: HTTP %d body=%q", response.Code, response.Body.String())
	}
	// Acknowledge does not bypass the free-text passkey gate.
	if response := f.serve(f.request(`{"action":"answer","item":"$ITEM","disposition":"acknowledge","text":"Acknowledged."}`)); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "require a passkey") {
		t.Fatalf("unsigned one-way acknowledgement: HTTP %d body=%q", response.Code, response.Body.String())
	}
}

func TestOwnerAnswerOneWayRequiresCurrentSignoff(t *testing.T) {
	t.Parallel()
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "one_way", func(f *answerFixture) {
		f.staticRouteValidation = true
	})
	if len(f.model.Inbox.Items) != 1 || f.model.Inbox.Items[0].Door != board.DoorOneWay {
		t.Fatalf("one-way fixture did not project: %+v", f.model.Inbox.Items)
	}
	q := board.AnswerRequest{Action: "answer", Item: f.model.Inbox.Items[0].ID, Option: "Later"}
	q.SetSignoffKey(passkey.Registered{Name: "laptop"})
	q.SetSignoffProof("", "credential")
	_, credential := q.SignoffProof()
	digest, oneWay, err := board.OneWayAnswerDigest(q, f.model.Inbox, f.store.BaseRootID)
	if err != nil || !oneWay {
		t.Fatalf("digest = %q, %v, %v", digest, oneWay, err)
	}
	submit := ownerAnswer(t.Context(), f.store, f.env)
	q.SetSignoffProof("stale-digest", credential)
	if result := submit(t.Context(), q); result.ID != "" || !strings.Contains(result.Reason, "changed after the passkey challenge") || len(f.answers(t)) != 0 {
		t.Fatalf("stale signed answer: %+v", result)
	}
	q.SetSignoffProof(digest, credential)
	checkLocked := func() error {
		release, acquired, err := lock.TryExclusive(filepath.Join(f.store.Dir, "owner-answer.lock"))
		if err != nil {
			return fmt.Errorf("probe owner answer lock: %w", err)
		}
		if acquired {
			release()
			return fmt.Errorf("signoff guard ran without the owner answer lock")
		}
		return nil
	}
	q.SetSignoffGuard(func(context.Context) error {
		if err := checkLocked(); err != nil {
			return err
		}
		return fmt.Errorf("the registered passkey was revoked; restart the board")
	})
	// Maintainer #2549 11:28 UTC: contention on a second handle proves the guard holds the lock.
	if result := submit(t.Context(), q); !strings.Contains(result.Reason, "passkey was revoked") || len(f.answers(t)) != 0 {
		t.Fatalf("revocation inside owner lock: %+v", result)
	}
	// Maintainer #2549 12:07 UTC: the fake AMQ question-open call marks the
	// end of route and question validation. Earlier checks see the old key/time.
	initial := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	deadline := initial.Add(time.Minute)
	var validated atomic.Int32
	validation := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		validated.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer validation.Close()
	clockEnv := f.env
	runner := clockEnv.Run.(execRunner)
	forward := runner.amqExe
	runner.amqExe, err = os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runner.amqEnv = append(runner.amqEnv, "AMQ_BOARD_TEST_FORWARD_TO="+forward, "AMQ_BOARD_TEST_QUESTION_OPEN="+validation.URL)
	clockEnv.Run = runner
	clockEnv.Now = func() time.Time {
		if validated.Load() == 0 {
			return initial
		}
		return deadline
	}
	clockSubmit := ownerAnswer(t.Context(), f.store, clockEnv)
	q.SetSignoffGuard(func(context.Context) error {
		if err := checkLocked(); err != nil {
			return err
		}
		if validated.Load() == 0 {
			return nil
		}
		return fmt.Errorf("the registered passkey changed during preflight")
	})
	if result := clockSubmit(t.Context(), q); !strings.Contains(result.Reason, "changed during preflight") || len(f.answers(t)) != 0 {
		t.Fatalf("replacement during preflight: validated=%d result=%+v", validated.Load(), result)
	}
	q.SetSignoffGuard(nil)
	q.SetSignoffDeadline(deadline)
	validated.Store(0)
	if result := clockSubmit(t.Context(), q); !strings.Contains(result.Reason, "passkey challenge expired") || len(f.answers(t)) != 0 {
		t.Fatalf("expiry after the lock wait: %+v", result)
	}
	q.SetSignoffDeadline(time.Time{})
	cancelCtx, cancel := context.WithCancel(t.Context())
	keyReads := 0
	q.SetSignoffGuard(func(context.Context) error {
		if err := checkLocked(); err != nil {
			return err
		}
		keyReads++
		if keyReads == 2 {
			cancel()
		}
		return nil
	})
	// Maintainer #2549 16:07 UTC: cancellation during the final key read wins before dispatch detaches.
	if result := submit(cancelCtx, q); keyReads != 2 || !strings.Contains(result.Reason, "request ended before dispatch") || len(f.answers(t)) != 0 {
		t.Fatalf("cancellation during final key read: reads=%d result=%+v", keyReads, result)
	}
	q.SetSignoffGuard(nil)
	if result := submit(t.Context(), q); result.ID == "" || len(f.answers(t)) != 1 {
		t.Fatalf("current signed answer: %+v", result)
	}
	if got := fmt.Sprint(f.answers(t)[0].Context["owner_proof"]); got != "map[key:laptop proof:passkey surface:board]" {
		t.Fatalf("owner_proof = %s", got)
	}
}

// Builder finding, 2026-12-31: one failed "amq --version" while the board
// started refused every owner action until a restart, with a false reason.
func TestOwnerAnswerReadsTheVersionAgainAfterAFailedStart(t *testing.T) {
	t.Parallel()
	for _, replaced := range []bool{false, true} {
		t.Run(fmt.Sprintf("replaced=%t", replaced), func(t *testing.T) {
			t.Parallel()
			f := newAnswerFixture(t, buildAnswerCLI(t), "")
			dir := t.TempDir()
			fails, program := filepath.Join(dir, "version-fails"), filepath.Join(dir, "amq")
			if err := os.WriteFile(fails, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(self, program); err != nil {
				t.Fatal(err)
			}
			runner := f.env.Run.(execRunner)
			installed := runner.amqExe
			runner.amqExe = program
			runner.amqEnv = append(slices.Clone(runner.amqEnv), "AMQ_BOARD_TEST_FORWARD_TO="+installed, "AMQ_BOARD_TEST_VERSION_FAILS="+fails, "GORACE=atexit_sleep_ms=0")
			f.env.Run = runner
			submit := ownerAnswer(t.Context(), f.store, f.env)
			q := board.AnswerRequest{Action: "answer", Item: f.model.Inbox.Items[0].ID, Text: "Later"}
			if result := submit(t.Context(), q); result.Reason != "amq --version failed (exit 1); try again" || len(f.answers(t)) != 0 {
				t.Errorf("answer while the version read fails: %+v", result)
			}
			if err := os.Remove(fails); err != nil {
				t.Fatal(err)
			}
			if replaced {
				if err := os.Remove(program); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(installed, program); err != nil {
					t.Fatal(err)
				}
				if result := submit(t.Context(), q); result.Reason != amqChanged || len(f.answers(t)) != 0 {
					t.Fatalf("answer after amq was replaced: %+v", result)
				}
				return
			}
			if result := submit(t.Context(), q); result.ID == "" || len(f.answers(t)) != 1 {
				t.Fatalf("answer after the version read works: %+v", result)
			}
		})
	}
}

func TestOwnerAnswerOneWayAcceptsCurrentSignedText(t *testing.T) {
	t.Parallel()
	textFixture := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "one_way")
	textAnswer := board.AnswerRequest{Action: "answer", Item: textFixture.model.Inbox.Items[0].ID, Text: "Later"}
	const credential = "credential"
	textAnswer.SetSignoffProof("", credential)
	textDigest, oneWay, err := board.OneWayAnswerDigest(textAnswer, textFixture.model.Inbox, textFixture.store.BaseRootID)
	if err != nil || !oneWay {
		t.Fatalf("text digest = %q, %v, %v", textDigest, oneWay, err)
	}
	textAnswer.SetSignoffProof(textDigest, credential)
	if result := ownerAnswer(t.Context(), textFixture.store, textFixture.env)(t.Context(), textAnswer); result.ID == "" || len(textFixture.answers(t)) != 1 {
		t.Fatalf("current signed text answer: %+v", result)
	}
	// PR 3063 review finding: once the board published that answer, a second
	// signed answer must read as closed, not as a mismatched passkey proof.
	state, err := textFixture.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	history, messages, blobs, receipts := source.ReadHistory(t.Context(), textFixture.env, textFixture.store.BaseRoot, nil, nil)
	for i := range state.Input.Results {
		if state.Input.Results[i].Name == "amq-history" {
			state.Input.Results[i].Result = history
		}
	}
	state.Input.Now = time.Now()
	if err := textFixture.store.Commit(t.Context(), board.Acquisition{ProjectID: textFixture.store.ProjectID, Input: state.Input, Messages: messages, AnswerReceipts: receipts, Evidence: blobs}); err != nil {
		t.Fatal(err)
	}
	if result := ownerAnswer(t.Context(), textFixture.store, textFixture.env)(t.Context(), textAnswer); result.Outcome != "closed" || result.ID != "" || len(textFixture.answers(t)) != 1 {
		t.Fatalf("signed answer to a closed question: %+v", result)
	}
}

// A stale page cannot answer a message that is no longer valid: the served
// route resolves the opener's decision block through the same reader the
// page used. Here the question's block arrives already a one-way door
// without blocking — the kind of block a stale page was written before —
// so the page keeps the item without options and the answer is refused
// with nothing sent.
func TestOwnerAnswerRefusedWhenDecisionBlockNotValid(t *testing.T) {
	t.Parallel()
	exe := buildAnswerCLI(t)
	patched := 0
	f := newAnswerFixture(t, exe, "", func(f *answerFixture) {
		// The opener's copies live under the project's agent-mail root;
		// make its question a one-way door before the board reads.
		if err := filepath.WalkDir(f.projectDir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
				return nil
			}
			raw, err := os.ReadFile(p)
			if err != nil || !strings.Contains(string(raw), f.opener) {
				return nil
			}
			// The message file holds the context as one formatted JSON
			// block; its option label is the first thing to edit.
			next := strings.Replace(string(raw), `"label": "Today"`, `"door": "one-way", "label": "Today"`, 1)
			if next == string(raw) {
				return nil
			}
			if err := os.WriteFile(p, []byte(next), 0600); err != nil {
				return err
			}
			patched++
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
	if patched == 0 {
		t.Fatal("patched no message file")
	}
	m := f.model
	if len(m.Inbox.Items) != 1 || m.Inbox.Items[0].NoAnswer == "" {
		t.Fatalf("board did not mark the question: items %+v", m.Inbox.Items)
	}
	w := f.serve(f.request(`{"action":"answer","item":"$ITEM","option":"Later"}`))
	var result board.AnswerResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if w.Code != 409 || !strings.Contains(result.Reason, "not valid") {
		t.Fatalf("HTTP %d reason %q, want the not-valid refusal", w.Code, result.Reason)
	}
	if got := len(f.answers(t)); got != 0 {
		t.Fatalf("refused answer still delivered %d replies", got)
	}
}

func auditTodos(t *testing.T, f *answerFixture, root string) []thread.Entry {
	t.Helper()
	entries := auditEntries(t, f, root, "asker")
	return slices.DeleteFunc(entries, func(e thread.Entry) bool { return e.Kind != "todo" || len(e.Refs) != 1 || e.Refs[0] != f.opener })
}

func auditEntries(t *testing.T, f *answerFixture, root, agents string) []thread.Entry {
	t.Helper()
	entries, err := thread.Collect(root, "publish", strings.Split(agents, ","), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}
