package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// privacySweep exercises the real command and HTTP boundaries. Synthetic
// identifiers occupy valid native roles so joins place them in the ordinary
// text, machine and page outputs. Roster and usage paths are not command
// arguments. Root and service-home arguments have separate tracked debts.
type privacySweep struct {
	exe, dir   string
	env        []string
	markers    map[string]string
	model      board.Model
	catalogue  []board.TaskCatalogueEntry
	store      board.Store
	key        string
	claudeHome string
	knownHits  map[knownPrivacyLeak]int
	knownMu    *sync.Mutex
}

// privacyMissingBodyRunner makes the real history reader observe an empty
// export for every enumerated body. No coverage string is copied by hand.
type privacyMissingBodyRunner struct{ board.Runner }

func (r privacyMissingBodyRunner) Run(ctx context.Context, dir string, argv []string) ([]byte, error) {
	if slices.Contains(argv, "--include-body") && slices.Contains(argv, "coverage-missing") {
		return []byte("[]"), nil
	}
	return r.Runner.Run(ctx, dir, argv)
}

func (r privacyMissingBodyRunner) RunLimited(ctx context.Context, dir string, argv []string, maxOut int) ([]byte, error) {
	if slices.Contains(argv, "--include-body") && slices.Contains(argv, "coverage-missing") {
		return []byte("[]"), nil
	}
	return r.Runner.RunLimited(ctx, dir, argv, maxOut)
}

var (
	privacyBoardOnce sync.Once
	privacyBoardExe  string
)

func buildPrivacyBoard(ctx context.Context) string {
	buildAMQTestBinary()
	privacyBoardOnce.Do(func() {
		boardExe, _, err := buildTeamBoardCLI(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "build amq-board for privacy test: %v\n", err)
			os.Exit(1)
		}
		privacyBoardExe = boardExe
	})
	return privacyBoardExe
}

func newTaskRecoverySweep(t *testing.T) privacySweep {
	t.Helper()
	buildAMQTestBinary()
	rootDir, projectDir, home := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, ".amqrc"), []byte(`{"root":`+strconv.Quote(rootDir)+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "board-label-key"), testLabelKey, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	tools := t.TempDir()
	if err := os.Symlink(amqTestExe, filepath.Join(tools, "amq")); err != nil {
		t.Fatal(err)
	}
	environment := []string{"HOME=" + home, "USERPROFILE=" + home, "PATH=" + tools, "AM_ROOT=" + rootDir, "AMQ_NO_UPDATE_CHECK=1", "SystemRoot=" + os.Getenv("SystemRoot")}
	runner := execRunner{amqExe: amqTestExe, amqEnv: environment}
	if out, err := runner.Run(t.Context(), projectDir, []string{"amq", "init", "--root", rootDir, "--agents", "user"}); err != nil {
		t.Fatalf("init recovery fixture: %v: %s", err, out)
	}
	hostID, err := boardHostID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(rootDir, identity, hostID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	claudeHome := filepath.Join(projectDir, "claude")
	claudeList := "11111111-2222-4333-8444-555555555555"
	claude := board.Result{Status: board.StatusOK, Items: []board.Item{{Source: "claude-tasks", Ref: board.Ref{Kind: "claude-task", ID: "native-task"}, Container: claudeList, Namespace: board.ClaudeListKey(claudeHome, claudeList), Title: "Native task", State: board.StateActive, Structural: true, UpdatedAt: time.Now()}}, NativeScopes: map[string]board.NativeScope{board.ClaudeListKey(claudeHome, claudeList): {Complete: true}}}
	codexHome := filepath.Join(projectDir, "codex")
	codex := board.Result{Status: board.StatusOK, Items: []board.Item{{Source: "codex-goals", Ref: board.Ref{Kind: "codex-goal", ID: "31111111-2222-4333-8444-555555555555"}, Container: "21111111-2222-4333-8444-555555555555", Namespace: codexHome, Title: "Native goal", State: board.StateActive, Structural: true, UpdatedAt: time.Now()}}, NativeScopes: map[string]board.NativeScope{codexHome: {Complete: true}}}
	results := []board.NamedResult{{Name: "claude-tasks", Result: claude}, {Name: "codex-goals", Result: codex}}
	state, err = store.CommitStateFrom(t.Context(), board.Acquisition{ProjectID: state.ProjectID, Input: board.Input{Dir: projectDir, Now: time.Now(), Results: results}}, state)
	if err != nil {
		t.Fatal(err)
	}
	environment = append(environment, "AM_ME=user", "AMQ_NO_SELF_UPGRADE=1")
	markers := map[string]string{
		"native-task": "native-task", "claude-list": claudeList,
		"codex-goal": "31111111-2222-4333-8444-555555555555", "codex-thread": "21111111-2222-4333-8444-555555555555",
		"claude-home": claudeHome, "codex-home": codexHome,
		"project-dir": projectDir, "actual-home": home,
		"native-control": "\x1b",
	}
	return privacySweep{
		exe: buildPrivacyBoard(t.Context()), dir: projectDir, env: environment, model: state.ProjectFresh(board.DefaultConfig(), time.Now(), "recovery", store.Freshness()), catalogue: state.Catalogue(), store: store, knownHits: map[knownPrivacyLeak]int{}, knownMu: &sync.Mutex{},
		markers: markers,
	}
}

// savePrivacyUsageHistory saves work of session in each folder.
func savePrivacyUsageHistory(t *testing.T, session string, folders ...string) {
	t.Helper()
	now := time.Now().UTC()
	view := boardusage.HistoryViewSnapshot{Schema: boardusage.HistoryViewSchema, SourceTime: now, ErrorCodes: []string{},
		Merge: boardusage.HistoryMerge{Stats: boardusage.HistoryMergeStats{Revision: 1, Rows: len(folders)}}}
	for _, folder := range folders {
		view.Merge.Buckets = append(view.Merge.Buckets, boardusage.HistoryBucket{Time: now.Add(-time.Hour), Model: "privacy-model",
			Harness: boardusage.Claude, Session: session, Cwd: folder, Counts: boardusage.Counts{In: 1000, Unpriced: 1000}})
	}
	data, err := boardusage.EncodeHistoryView(view)
	if err != nil {
		t.Fatal(err)
	}
	cache, err := usagecache.Open()
	if err != nil {
		t.Fatal(err)
	}
	store, err := historyViewStore(edge.Effects{Store: cache})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveHistoryView(data); err != nil {
		t.Fatal(err)
	}
}

func newPrivacySweep(t *testing.T) privacySweep {
	t.Helper()
	bin := buildPrivacyBoard(t.Context())
	f := newAnswerFixture(t, buildAnswerCLI(t), "", func(f *answerFixture) {
		// Full Inbox question bodies do not expose a local project path or
		// the path in a picture reference. The first sentence names no
		// folder: a summary is that sentence cut at 120 runes, so a folder
		// in it shows whole on a short temporary path and is cut away on a
		// long one, and the sweep would differ by operating system.
		body := privacyQuestionLead + "\nInspect " + f.projectDir + "/private/report.go\n[image: agents/asker/remote-files/evidence.png]"
		f.run("send", "--root", filepath.Join(filepath.Dir(f.rootDir), "owner"), "--me", "asker", "--to", "user", "--kind", "question", "--body", body, "--thread", "privacy-question", "--context", `{"decision":{"options":[{"label":"Today"},{"label":"Later"}]}}`)
	})
	f.env = f.store.LabelEnv(f.env)
	if err := os.WriteFile(filepath.Join(f.projectDir, ".amqrc"), []byte(`{"root":".agent-mail"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	packageHome := os.Getenv("HOME")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.Mkdir(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "board-label-key"), testLabelKey, 0o600); err != nil {
		t.Fatal(err)
	}
	hostID, err := os.ReadFile(filepath.Join(packageHome, ".amq", "board-host-id"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "board-host-id"), hostID, 0o600); err != nil {
		t.Fatal(err)
	}
	privateHome := filepath.Join(f.projectDir, "private-owner-home")
	if err := os.MkdirAll(privateHome, 0o700); err != nil {
		t.Fatal(err)
	}
	const (
		claudeList     = "11111111-2222-4333-8444-555555555555"
		codexThread    = "21111111-2222-4333-8444-555555555555"
		codexGoal      = "31111111-2222-4333-8444-555555555555"
		nativeSession  = "41111111-2222-4333-8444-555555555555"
		conversationID = "51111111-2222-4333-8444-555555555555"
		unboundList    = "61111111-2222-4333-8444-555555555555"
		brokenList     = "71111111-2222-4333-8444-555555555555"
		missingList    = "81111111-2222-4333-8444-555555555555"
		lockedList     = "91111111-2222-4333-8444-555555555555"
		lockedTaskList = "a1111111-2222-4333-8444-555555555555"
		oversizedList  = "b1111111-2222-4333-8444-555555555555"
		budgetList     = "zz-budget-exhausted"
		absentList     = "c1111111-2222-4333-8444-555555555555"
		lockedHomeList = "d1111111-2222-4333-8444-555555555555"
	)
	savePrivacyUsageHistory(t, nativeSession, home, filepath.Join(privateHome, nativeSession))
	claudeHome := filepath.Join(home, "claude")
	codexHome := filepath.Join(home, "codex")
	legacyCodexHome := filepath.Join(t.TempDir(), "legacy-codex-parent", "legacy-codex-home")
	legacyAccountHome := filepath.Join(t.TempDir(), "legacy-account-parent", ".codex")
	legacyClaudeVersion := "Claude Code 2.1.\x1b]0;legacy\a\u202eRLO\u2066LRI\u2069PDF\u200bZW\ufeff<script>legacy</script> filesystem"
	if err := os.MkdirAll(claudeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.BindClaudeList(t.Context(), claudeHome, claudeList, false); err != nil {
		t.Fatal(err)
	}
	boundLists := []string{brokenList, missingList, lockedList, lockedTaskList, oversizedList, budgetList}
	for _, list := range boundLists {
		if _, err := f.store.BindClaudeList(t.Context(), claudeHome, list, false); err != nil {
			t.Fatal(err)
		}
	}
	absentHome := filepath.Join(home, "absent-claude-home")
	if err := os.MkdirAll(absentHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.BindClaudeList(t.Context(), absentHome, absentList, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(absentHome); err != nil {
		t.Fatal(err)
	}
	lockedHome := filepath.Join(home, "locked-claude-home")
	if err := os.MkdirAll(filepath.Join(lockedHome, "tasks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.BindClaudeList(t.Context(), lockedHome, lockedHomeList, false); err != nil {
		t.Fatal(err)
	}
	for _, list := range []string{claudeList, brokenList, lockedList, lockedTaskList, oversizedList} {
		if err := os.MkdirAll(filepath.Join(claudeHome, "tasks", list), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	validPayload := []byte(`{"id":"1","subject":"Native task","description":"Native outcome","status":"in_progress","blocks":[],"blockedBy":[]}`)
	if err := os.WriteFile(filepath.Join(claudeHome, "tasks", claudeList, "1.json"), validPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeHome, "tasks", brokenList, "1.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	const injectedGap = "unbound native task list container:000000000000 in container:000000000000"
	for _, name := range []string{nativeSession + ".json", "x; " + injectedGap + ".json", "y\x1b]0;owned\x07.json"} {
		if err := os.WriteFile(filepath.Join(claudeHome, "tasks", brokenList, name), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lockedTask := filepath.Join(claudeHome, "tasks", lockedTaskList, nativeSession+".json")
	if err := os.WriteFile(lockedTask, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeHome, "tasks", oversizedList, "1.json"), make([]byte, (1<<20)+1), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 16; i++ {
		list := fmt.Sprintf("budget-%02d", i)
		boundLists = append(boundLists, list)
		if _, err := f.store.BindClaudeList(t.Context(), claudeHome, list, false); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(claudeHome, "tasks", list), 0o700); err != nil {
			t.Fatal(err)
		}
		size := 1 << 20
		if i == 15 {
			size -= 2 + len(validPayload)
		}
		if err := os.WriteFile(filepath.Join(claudeHome, "tasks", list, "1.json"), make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(claudeHome, "tasks", budgetList), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeHome, "tasks", budgetList, "1.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(claudeHome, "tasks", lockedList), lockedTask, filepath.Join(lockedHome, "tasks")} {
		if err := os.Chmod(path, 0o000); err != nil {
			t.Fatal(err)
		}
		path := path
		t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
	}
	f.run("send", "--root", f.rootDir, "--me", "user", "--to", "worker", "--kind", "decision", "--body", "Publish weekly digest", "--thread", "standing-orders", "--labels", "standing-order", "--context", `{"decision":{"options":[{"label":"Digest"},{"label":"Skip"}],"decided":"Digest","door":"two-way"}}`)
	f.run("send", "--root", f.rootDir, "--me", "user", "--to", "worker", "--kind", "decision", "--body", "Choose the concise design", "--thread", "plain-decision", "--context", `{"decision":{"options":[{"label":"Concise"},{"label":"Verbose"}],"decided":"Concise","door":"two-way"}}`)
	f.run("send", "--root", f.rootDir, "--me", "user", "--to", "worker", "--kind", "status", "--notify", "passive", "--body", "Coverage gap probe", "--thread", "coverage-missing")
	f.run("send", "--root", f.rootDir, "--me", "user", "--to", "worker", "--kind", "todo", "--body", "Completed task follow-up", "--thread", "work/done-123", "--context", `{"task_ref":"done-123"}`)
	historyEnv := f.env
	historyEnv.Run = privacyMissingBodyRunner{Runner: f.env.Run}
	history, messages, evidence, receipts := source.ReadHistory(t.Context(), historyEnv, f.store.BaseRoot, nil, nil)
	if history.Status != board.StatusDegraded || !strings.Contains(history.Coverage.Detail, "enumerated message body missing in session source: ") || strings.Contains(history.Coverage.Detail, f.rootDir) {
		t.Fatalf("missing-body history exposed a root or lost its session: %+v", history)
	}
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	boundResult := (source.ClaudeTasks{Home: claudeHome, Bindings: state.ClaudeLists}).Read(t.Context(), f.env)
	absentResult := (source.ClaudeTasks{Home: absentHome, Bindings: map[string]board.ClaudeListBinding{board.ClaudeListKey(absentHome, absentList): state.ClaudeLists[board.ClaudeListKey(absentHome, absentList)]}}).Read(t.Context(), f.env)
	lockedResult := (source.ClaudeTasks{Home: lockedHome, Bindings: map[string]board.ClaudeListBinding{board.ClaudeListKey(lockedHome, lockedHomeList): state.ClaudeLists[board.ClaudeListKey(lockedHome, lockedHomeList)]}}).Read(t.Context(), f.env)
	for _, next := range []board.Result{absentResult, lockedResult} {
		boundResult.Coverage.Unresolved += next.Coverage.Unresolved
		boundResult.Coverage.Detail = strings.TrimPrefix(boundResult.Coverage.Detail+"; "+next.Coverage.Detail, "; ")
		boundResult.Detail = strings.TrimPrefix(boundResult.Detail+"; "+next.Detail, "; ")
		boundResult.ReadFailed = boundResult.ReadFailed || next.ReadFailed
		if next.ReadFailed {
			boundResult.Status = board.StatusDegraded
		}
		for key, scope := range next.NativeScopes {
			boundResult.NativeScopes[key] = scope
		}
	}
	publicClaudeResult := boundResult.Detail + "; " + boundResult.Coverage.Detail
	for _, reason := range []string{"native task schema unsupported", "native list unreadable", "native task unreadable", "native task incomplete", "bound native list missing or unsupported", "Claude home", "Claude task lists unreadable"} {
		if !strings.Contains(publicClaudeResult, reason) {
			t.Fatalf("Claude privacy fixture did not produce %q: %+v", reason, boundResult)
		}
	}
	boundResult.Coverage.Unresolved++
	boundResult.Coverage.Detail = strings.TrimPrefix(board.UnboundClaudeListGap(testLabelKey, claudeHome, unboundList)+"; "+boundResult.Coverage.Detail, "; ")
	boundResult.NativeScopes[board.ClaudeListKey(claudeHome, unboundList)] = board.NativeScope{Complete: false}
	boundResult.UnboundClaudeLists = []board.ClaudeUnboundList{{Home: claudeHome, List: unboundList}}
	acquisition := board.Acquisition{ProjectID: f.store.ProjectID, Input: state.Input, Messages: messages, Evidence: evidence, AnswerReceipts: receipts}
	for i := range acquisition.Input.Results {
		if acquisition.Input.Results[i].Name == "amq-history" {
			acquisition.Input.Results[i].Result = history
		}
	}
	for i := range acquisition.Input.Results {
		nr := &acquisition.Input.Results[i]
		if nr.Name == "amq" {
			nr.Result.Roster = []board.RosterEntry{{
				Session: "owner", Handle: "worker", ValidHandle: true, Counted: true,
				Harness: "pi", Role: "coder", Cwd: filepath.Join(home, "worktrees", nativeSession),
				StartedAt:      state.PublishedAt.Add(-time.Hour),
				PresenceSource: "notifier_live", PresenceStatus: "active",
				HookActivity: &presence.HookActivity{State: "running", ObservedAt: state.PublishedAt.Format(time.RFC3339Nano), SessionID: nativeSession},
			}}
			if nr.Result.AMQ == nil {
				nr.Result.AMQ = &board.AMQContext{BaseRoot: f.store.BaseRoot}
			}
			nr.Result.AMQ.Project = ""
			nr.Result.AMQ.Sessions = []board.SessionInfo{{Name: "owner"}}
			nr.Result.Roster = append(nr.Result.Roster, board.RosterEntry{
				Session: "owner", Handle: "native-codex", ValidHandle: true, Counted: true,
				Harness: "codex", Role: "coder", PresenceSource: "notifier_live", PresenceStatus: "active",
			})
			nr.Result.AMQ.Conversations = []board.Conversation{
				{Session: "owner", Handle: "worker", Provider: "pi", ID: nativeSession, State: "ready", Source: "launch", SessionFile: filepath.Join(privateHome, nativeSession, "session.jsonl")},
				{Session: "owner", Handle: "native-codex", Provider: "codex", ID: conversationID, State: "ready", Source: "launch"},
			}
		}
	}
	now := time.Now()
	if acquisition.Input.Known == nil {
		acquisition.Input.Known = map[string]string{}
	}
	acquisition.Input.Known["done-123"] = "closed"
	acquisition.Input.Known["next-123"] = "open"
	for i := range acquisition.Input.Results {
		nr := &acquisition.Input.Results[i]
		if nr.Name == "beads" {
			nr.Result.Items = append(nr.Result.Items,
				board.Item{Source: "beads", Ref: board.Ref{Kind: board.RefBead, ID: "done-123"}, Title: "Completed task", State: board.StateDone, Structural: true, UpdatedAt: now},
				board.Item{Source: "beads", Ref: board.Ref{Kind: board.RefBead, ID: "next-123"}, Title: "Unclaimed task", State: board.StateOpenUnowned, Structural: true, UpdatedAt: now},
			)
		}
	}
	price := 1.25
	nearCap := 95.0
	row := board.Usage{Window: boardusage.Window7d, WindowFrom: now.Add(-time.Hour), WindowTo: now, In: 20, Out: 10, ListPriceUSD: &price, ListPriceKind: "table", AsOf: now}
	models := []board.ModelUsage{{Model: "privacy-model", Harness: "pi", Usage: []board.Usage{row}}}
	acquisition.Usage = &board.UsageView{
		ModelStops: map[string]boardusage.PiModelStop{
			filepath.Join(privateHome, nativeSession+".jsonl"): {SessionID: nativeSession, Detail: "Retry this model", Retry: true, At: now},
		},
		ListedIDs: map[string][]string{"pi": {nativeSession}},
		Fleet:     []board.Usage{row}, FleetModels: models, SeatTurns: []board.SeatTurns{{Session: "owner", Handle: "worker", DoorbellTurns: 1, OwnerTurns: 1}},
		Accounts: []board.AccountUsage{{
			Harness: "pi", Models: models, ActiveHomes: []string{privateHome}, ListedIDs: []string{nativeSession},
			Workers: []board.WorkerUsage{{Session: "owner", Handle: "worker", Usage: []board.Usage{row}, Sessions: []string{nativeSession}}},
		}, {
			Key: "openai@" + legacyAccountHome, Harness: "codex", Provider: "openai", Label: "Legacy Codex",
			Limits: []boardusage.Limit{{Kind: "unknown", Name: "legacy limit"}, {Kind: "cap", Name: "legacy cap", Status: "fresh", AsOf: now.Add(-time.Minute), UsedPercent: &nearCap}}, Other: []board.Usage{row}, OtherSessions: 1,
		}},
	}
	if err := team.EnsureRecord(f.store.BaseRoot, team.Record{
		Schema: 1, Name: "owner", Session: "owner", Repo: f.projectDir, State: "open", Origin: team.OriginDeclared,
		CreatedUTC: now.Add(-time.Hour).UTC().Format(time.RFC3339),
		Lead:       team.Seat{Handle: "native-codex", Program: "codex", Model: "privacy-lead-model", Worktree: f.projectDir},
		Coders:     []team.Seat{{Handle: "worker", Program: "pi", Model: "privacy-model", Worktree: f.projectDir}},
	}); err != nil {
		t.Fatal(err)
	}
	acquisition.ModelObservations = []boardusage.ModelObservation{
		{Session: "owner", Handle: "worker", Harness: "pi", ConversationID: nativeSession, Model: "privacy-model", At: now.Add(-time.Minute)},
	}
	acquisition.ModelUses = boardusage.ModelUses{"owner/worker": {
		{Harness: "pi", ConversationID: nativeSession, Model: "privacy-model", From: now.Add(-time.Minute), To: now.Add(-time.Minute), Uses: 1},
	}}
	acquisition.Input.Now = now
	boundResult.ObservedAt = now
	boundResult.Version = legacyClaudeVersion
	acquisition.Input.Results = append(acquisition.Input.Results,
		board.NamedResult{Name: "codex-goals", Result: board.Result{
			Status: board.StatusDegraded, ObservedAt: now, ReadFailed: true,
			Detail:       "lstat " + legacyCodexHome + ": permission denied",
			Items:        []board.Item{{Source: "codex-goals", Ref: board.Ref{Kind: "codex-goal", ID: codexGoal}, Container: codexThread, Namespace: codexHome, Title: "Native goal", State: board.StateActive, Structural: true, UpdatedAt: now}},
			NativeScopes: map[string]board.NativeScope{codexHome: {Complete: true}},
			Coverage:     board.Coverage{Unresolved: 1},
		}},
		board.NamedResult{Name: "claude-tasks", Result: boundResult},
	)
	state, err = f.store.CommitStateFrom(t.Context(), acquisition, state)
	if err != nil {
		t.Fatal(err)
	}
	model := state.ProjectFresh(board.DefaultConfig(), now, "privacy-sweep", f.store.Freshness())
	projectedClaude := false
	for _, source := range model.Sources {
		if source.Name != "claude-tasks" {
			continue
		}
		public := source.Detail + "; " + source.Coverage.Detail
		for _, reason := range []string{"native list unreadable", "native task unreadable", "Claude task lists unreadable"} {
			if !strings.Contains(public, reason) {
				t.Fatalf("Claude projection lost %q: %+v", reason, source)
			}
		}
		projectedClaude = true
	}
	if !projectedClaude {
		t.Fatalf("Claude coverage missing after projection: %+v", model.Sources)
	}
	if model.Project != "" {
		t.Fatalf("privacy fixture project = %q, want an empty name", model.Project)
	}
	if len(model.Roster) != 1 || len(model.Roster[0].Agents) != 2 {
		t.Fatalf("privacy fixture lost its roster: %+v", model.Roster)
	}
	cwd := filepath.Join(home, "worktrees", nativeSession)
	planted := false
	for _, seat := range model.Roster[0].Agents {
		planted = planted || seat.Cwd == cwd
	}
	if !planted {
		t.Fatal("privacy fixture did not plant its private roster path")
	}
	// A unique tools dir per run: the package TestMain shares one scratch HOME,
	// so a home-relative service-tools would collide on a repeat run.
	tools := t.TempDir()
	if err := os.MkdirAll(tools, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"amq": amqTestExe} {
		if err := os.Symlink(target, filepath.Join(tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"launchctl", "systemctl", "gh", "bd"} {
		body := "#!/bin/sh\nexit 1\n"
		if err := os.WriteFile(filepath.Join(tools, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"HOME=" + home, "USERPROFILE=" + home, "PATH=" + tools, "AM_ROOT=" + f.rootDir,
		"AM_ME=user", "AMQ_NO_UPDATE_CHECK=1", "AMQ_NO_SELF_UPGRADE=1", "SystemRoot=" + os.Getenv("SystemRoot")}
	gitRun := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = f.projectDir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Privacy Fixture", "GIT_AUTHOR_EMAIL=privacy@example.invalid", "GIT_COMMITTER_NAME=Privacy Fixture", "GIT_COMMITTER_EMAIL=privacy@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	origin := filepath.Join(t.TempDir(), "origin.git")
	gitRun("init", "--bare", "-b", "main", origin)
	gitRun("commit", "--allow-empty", "-m", "privacy fixture")
	gitRun("remote", "add", "origin", origin)
	gitRun("push", "-u", "origin", "HEAD:main")
	gitRun("fetch", "origin")
	gitRun("remote", "set-head", "origin", "main")
	for _, worktree := range []string{filepath.Join(home, "wa", "same-wt"), filepath.Join(home, "wb", "same-wt"), filepath.Join(f.projectDir, "wt", "own-wt"), filepath.Join(home, ".claude", "worktrees", nativeSession), filepath.Join(home, "own-home-wt")} {
		gitRun("worktree", "add", "--detach", worktree, "origin/main")
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(gitPath, filepath.Join(tools, "git")); err != nil {
		t.Fatal(err)
	}
	markers := map[string]string{
		"claude-list": claudeList, "unbound-list": unboundList, "codex-thread": codexThread, "native-session": nativeSession,
		"conversation-id": conversationID, "home": privateHome, "project-dir": f.projectDir,
		"actual-home": home, "home-folder": filepath.Base(home) + "/own-home-wt", "absent-list": absentList,
		"native-gap-injection": injectedGap, "native-control": "\x1b", lockedHomeList: lockedHomeList,
		"legacy-codex-home": legacyCodexHome, "legacy-account-home": legacyAccountHome, "claude-version": legacyClaudeVersion,
	}
	for _, list := range boundLists {
		markers[list] = list
	}
	return privacySweep{exe: bin, dir: f.projectDir, env: env, model: model, catalogue: state.Catalogue(), store: f.store, key: f.key, claudeHome: claudeHome, knownHits: map[knownPrivacyLeak]int{}, knownMu: &sync.Mutex{}, markers: markers}
}

const (
	privacyFollowArgvRoot        = "argv-roots"
	privacyFollowClaudeGap       = "claude-gap"
	privacyFollowHistoryCoverage = "history-coverage"
	privacyFollowMessageKey      = "message-keys"
	privacyFollowPlanPaths       = "plan-paths"
)

// privacySenderText names the JSON fields that carry a message body as its
// sender wrote it. The released JSON keeps those bytes as sent, with only
// pictures redacted, so a project folder the sender typed is the sender's
// text and not a harness identifier. The page shows the folder label instead.
var privacySenderText = map[string]bool{
	"$.requests.recent[].message.body":  true,
	"$.requests.older[].message.body":   true,
	"$.requests.undated[].message.body": true,
}

// privacyQuestionLead is the first sentence of the sweep's owner question.
const privacyQuestionLead = "Read the report below."

// expectRequestBodyAsSent checks that the JSON face keeps a request body's
// bytes as its sender wrote them, project folder included, and that its
// summary starts with the first sentence on every operating system.
func expectRequestBodyAsSent(t *testing.T, sweep privacySweep, out []byte) {
	t.Helper()
	type request struct {
		Summary string
		Message struct{ Body string }
	}
	var document struct {
		Requests struct{ Recent, Older, Undated []request }
	}
	if err := json.Unmarshal(out, &document); err != nil {
		t.Fatal(err)
	}
	want := privacyQuestionLead + "\nInspect " + sweep.dir + "/private/report.go"
	for _, requests := range [][]request{document.Requests.Recent, document.Requests.Older, document.Requests.Undated} {
		for _, request := range requests {
			if strings.HasPrefix(request.Message.Body, want) {
				if !strings.HasPrefix(request.Summary, privacyQuestionLead) {
					t.Errorf("question summary = %q, want it to start with %q", request.Summary, privacyQuestionLead)
				}
				return
			}
		}
	}
	t.Errorf("no request body keeps the sender's text %q: %.400s", want, out)
}

type knownPrivacyLeak struct {
	face, field, class, followUp string
}

func expectPrivacyProjectHeader(t *testing.T, sweep privacySweep, output []byte) {
	t.Helper()
	label := board.ProjectLabel("", sweep.dir)
	if label == "" || strings.Contains(label, string(filepath.Separator)) {
		t.Fatalf("public project label = %q", label)
	}
	page := string(output)
	start := strings.Index(page, `<div class="brand">`)
	if start < 0 {
		t.Fatal("public board header is missing")
	}
	end := strings.Index(page[start:], "</div>")
	if end < 0 {
		t.Fatal("public board header is not closed")
	}
	header := page[start : start+end]
	if got := strings.Count(header, `<span class="brand-name">AMQ Board</span>`); got != 1 {
		t.Fatalf("public board title count = %d, want 1", got)
	}
	for _, private := range []string{sweep.dir, label} {
		if strings.Contains(header, private) {
			t.Errorf("public board header exposes project content %q", private)
		}
	}
}

func privacyLeakLocations(output []byte, marker, class string) []string {
	var value any
	if json.Unmarshal(output, &value) == nil {
		var fields []string
		var walk func(any, string)
		walk = func(v any, path string) {
			switch v := v.(type) {
			case map[string]any:
				keys := make([]string, 0, len(v))
				for key := range v {
					keys = append(keys, key)
				}
				sort.Strings(keys)
				for _, key := range keys {
					walk(v[key], path+"."+key)
				}
			case []any:
				for i, child := range v {
					walk(child, fmt.Sprintf("%s[%d]", path, i))
				}
			case string:
				if strings.Contains(v, marker) {
					fields = append(fields, path)
				}
			}
		}
		walk(value, "$")
		for i := range fields {
			fields[i] = privacyArrayIndex.ReplaceAllString(fields[i], "[]")
		}
		return fields
	}
	var fields []string
	messageKey := regexp.MustCompile(regexp.QuoteMeta(marker) + `[^"'\s<]*#`)
	for _, line := range strings.Split(string(output), "\n") {
		if !strings.Contains(line, marker) {
			continue
		}
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.Contains(line, "--root "+marker), strings.Contains(line, "--root="+marker):
			fields = append(fields, "arg:--root")
		case messageKey.MatchString(line):
			fields = append(fields, "field:Message.Key")
		case strings.Contains(line, "worktree remove"):
			fields = append(fields, "field:RemovableWorktree.RemoveCommand")
		case strings.Contains(line, "<summary>Related records</summary>"):
			fields = append(fields, "field:SourceFact.Alias")
		case strings.Contains(line, `class="cmd"`), strings.Contains(line, `class="item-action"`),
			strings.HasPrefix(trimmed, "show bead:"), strings.HasPrefix(trimmed, "copy command:"), strings.HasPrefix(trimmed, "claim bead:"):
			fields = append(fields, "field:Action.Command")
		case strings.HasPrefix(trimmed, "source "):
			fields = append(fields, "field:Item.Namespace")
		case strings.Contains(line, ".plist"):
			fields = append(fields, "field:Service.PlanPath")
		case strings.HasPrefix(trimmed, "Board route is the base session of "):
			fields = append(fields, "field:Service.Route")
		case strings.Contains(line, "unbound native task list ") && (class == "actual-home" || class == "unbound-list"):
			fields = append(fields, "field:ClaudeListCoverage.Detail")
		case strings.Contains(line, "enumerated message body missing in ") && class == "project-dir":
			if strings.Contains(line, "requests may be missing") {
				fields = append(fields, "field:RequestCoverage.Detail")
			} else {
				fields = append(fields, "field:SourceCoverage.Detail")
			}
		default:
			fields = append(fields, "line:"+strings.TrimSpace(strings.ReplaceAll(line, marker, "<"+class+">")))
		}
	}
	return fields
}

var privacyArrayIndex = regexp.MustCompile(`\[\d+\]`)

func privacyLeakFace(name string) string {
	face := strings.TrimPrefix(name, "TestEveryPublicOutputHidesPrivateHarnessIdentifiers/")
	parts := strings.Split(face, "/")
	if len(parts) == 3 && parts[0] == "selected_cards" {
		return "selected_cards/" + parts[2]
	}
	return face
}

func privacyLeakFollowUp(face, field, class string) string {
	if strings.Contains(field, "RemovableWorktree.RemoveCommand") || strings.Contains(field, ".remove_command") {
		return privacyFollowArgvRoot
	}
	lower := strings.ToLower(field)
	if (field == "field:Action.Command" || strings.Contains(lower, "coverage")) && (class == "actual-home" || class == "unbound-list") {
		return privacyFollowClaudeGap
	}
	if class == "home" || class == "actual-home" && !strings.HasPrefix(face, "service_") && !strings.Contains(face, "claude-list") {
		return "#2137"
	}
	if strings.Contains(lower, "coverage") || field == "$.columns[].empty" {
		return privacyFollowHistoryCoverage
	}
	if strings.Contains(lower, "key") || strings.HasSuffix(lower, ".id") || strings.HasSuffix(lower, ".root") ||
		strings.Contains(lower, ".message.namespace") || strings.Contains(lower, "admission_anchors") {
		return privacyFollowMessageKey
	}
	if strings.Contains(lower, "command") || strings.Contains(lower, ".argv") || strings.Contains(field, "arg:--root") {
		return privacyFollowArgvRoot
	}
	return privacyFollowPlanPaths
}

func (p privacySweep) check(t *testing.T, label string, output []byte) {
	t.Helper()
	p.checkExcept(t, label, output)
}

func (p privacySweep) checkExcept(t *testing.T, label string, output []byte, publicClasses ...string) {
	t.Helper()
	face := privacyLeakFace(t.Name())
	for class, marker := range p.markers {
		if slices.Contains(publicClasses, class) {
			continue
		}
		fields := privacyLeakLocations(output, marker, class)
		if len(fields) == 0 && bytes.Contains(output, []byte(marker)) {
			fields = []string{"unparsed"}
		}
		for _, field := range fields {
			if class == "project-dir" && privacySenderText[field] {
				continue
			}
			leak := knownPrivacyLeak{face: face, field: field, class: class, followUp: privacyLeakFollowUp(face, field, class)}
			if slices.Contains(knownPrivacyLeaks, leak) {
				p.knownMu.Lock()
				p.knownHits[leak]++
				p.knownMu.Unlock()
				continue
			}
			t.Logf("LEAK face=%q class=%q field=%q followUp=%q", face, class, field, privacyLeakFollowUp(face, field, class))
			t.Errorf("%s leaks %s %q", label, class, marker)
		}
	}
}

func (p privacySweep) run(t *testing.T, args ...string) []byte {
	t.Helper()
	out := p.runRaw(t, args...)
	p.check(t, "amq-board "+strings.Join(args, " "), out)
	return out
}

func (p privacySweep) runRaw(t *testing.T, args ...string) []byte {
	t.Helper()
	out, code := p.runInputRaw(t, "", args...)
	if code != 0 {
		t.Fatalf("amq-board %s exited %d: %s", args, code, out)
	}
	return out
}

func (p privacySweep) commandEnvironment(args []string) []string {
	if len(args) > 0 {
		switch args[0] {
		case "attach", "detach", "cancel", "reopen", "dismiss", "undismiss", "bind-claude-list", "unbind-claude-list":
			environment := slices.Clone(p.env)
			for i, entry := range environment {
				if strings.HasPrefix(entry, "AM_ROOT=") {
					environment[i] = "AM_ROOT=" + p.store.BaseRoot
				}
			}
			return environment
		}
	}
	return p.env
}

func (p privacySweep) runInput(t *testing.T, input string, args ...string) ([]byte, int) {
	t.Helper()
	out, code := p.runInputRaw(t, input, args...)
	p.check(t, "amq-board "+strings.Join(args, " "), out)
	return out, code
}

func (p privacySweep) runInputRaw(t *testing.T, input string, args ...string) ([]byte, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.exe, args...)
	cmd.Dir, cmd.Env = p.dir, p.commandEnvironment(args)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("amq-board %s: %v", args, err)
	}
	if ctx.Err() != nil {
		t.Fatalf("amq-board %s exceeded its privacy sweep bound", args)
	}
	return out, code
}

func expectPublicContent(t *testing.T, label string, out []byte, expected string, allowEmpty bool) {
	t.Helper()
	if len(out) == 0 && allowEmpty {
		return
	}
	if expected == "" {
		if len(out) == 0 && !allowEmpty {
			t.Errorf("%s produced no public output", label)
		}
		return
	}
	if !bytes.Contains(out, []byte(expected)) {
		t.Errorf("%s lacks expected public content %q: %.400s", label, expected, out)
	}
}

func (p privacySweep) taskID(title string) string {
	for _, entry := range p.catalogue {
		if entry.Title == title {
			return entry.ID
		}
	}
	return ""
}

type privacyCommandSpec struct {
	args                 []string
	expected, jsonOutput string
	stdin                string
	exit                 []int
	allowEmpty, json     bool
}

func (p privacySweep) commandSpec(name, child string) (privacyCommandSpec, bool) {
	if name == "service" && child != "" {
		if child == "install" {
			return privacyCommandSpec{args: []string{child, "--serve=true"}, exit: []int{0, 1, exitActionRequired}, json: true}, true
		}
		return privacyCommandSpec{args: []string{child}, exit: []int{0, 1, exitActionRequired}, json: true}, true
	}
	if name == "query" && child != "" {
		switch child {
		case "reviewer-capacity":
			return privacyCommandSpec{
				args:     []string{child, "--root", p.store.BaseRoot},
				exit:     []int{0},
				expected: `"stations"`,
			}, true
		case "stale-settled":
			return privacyCommandSpec{
				args:     []string{child, "--root", p.store.BaseRoot, "--me", "worker", "--session", "source", "--target-root", filepath.Join(p.store.BaseRoot, "source"), "--dry-run"},
				exit:     []int{0},
				expected: `"settle_command"`,
			}, true
		}
	}
	task := p.taskID("A task")
	common := privacyCommandSpec{exit: []int{0}, allowEmpty: true}
	switch name {
	case "statusline":
		common.stdin = fmt.Sprintf(`{"session_id":%q,"transcript_path":%q,"cwd":%q,"model":{"id":"privacy-model","display_name":"Privacy Model"}}`, p.markers["native-session"], p.markers["home"]+"/status.jsonl", p.markers["home"])
	case "retro":
		common.expected, common.json, common.jsonOutput, common.allowEmpty = "requests", true, "requests", false
	case "metrics":
		common.expected, common.json, common.jsonOutput, common.allowEmpty = "amq_board_snapshot_stale", true, metricsSchema, false
	case "tasks":
		common.expected, common.json, common.jsonOutput, common.allowEmpty = "Tasks", true, board.TasksSchema, false
	case "models":
		common.expected, common.json, common.jsonOutput, common.allowEmpty = "Window:", true, "window", false
	case "team":
		common.exit, common.expected, common.allowEmpty = []int{exitUsage}, "Usage: amq-board team roots add", false
	case "passkey":
		common.exit, common.expected, common.allowEmpty = []int{exitUsage}, "Usage: amq-board passkey", false
	case "check":
		common.exit, common.json, common.jsonOutput = []int{0, exitActionRequired}, true, "schema"
	case "sync":
		common.expected, common.allowEmpty = "published generation", false
	case transcriptCommand:
		common.exit, common.expected, common.allowEmpty = []int{exitUsage}, "is run by sync --watch only", false
	case "recover":
		common.exit, common.expected, common.json, common.jsonOutput, common.allowEmpty = []int{1}, "not_interrupted", true, "not_interrupted", false
	case "serve":
		common.args, common.expected, common.allowEmpty = []string{"--help"}, "Serve", false
	case "open":
		common.args, common.expected, common.allowEmpty = []string{"--help"}, "after the coordinator ends", false
	case "service":
		common.exit, common.expected, common.allowEmpty = []int{exitUsage}, "usage", false
	case "cancel", "reopen":
		common.args = []string{"--scope", "action", "--message", p.key}
	case "attach", "detach":
		common.args = []string{"--task", task, "--message", p.key}
	case "dismiss", "undismiss":
		common.args = []string{"--message", p.key}
	case "bind-claude-list", "unbind-claude-list":
		common.args, common.expected = []string{"--home", p.claudeHome, "--list", "privacy-secondary-list"}, `"claude"`
	case "catalogue":
		common.expected = "Native goal"
	case "query":
		common.exit, common.expected, common.allowEmpty = []int{exitUsage}, "Usage: amq-board query", false
	case "usage-snapshot":
		common.exit, common.expected, common.json, common.jsonOutput, common.allowEmpty = []int{0, exitUsage}, "usage: amq-board usage-snapshot", true, `"project":"Home"`, false
	default:
		return privacyCommandSpec{}, false
	}
	return common, true
}

func checkCommandRegistry(t *testing.T) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(amqBoardTestPackageDir(), "main.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	live := map[string]bool{}
	for _, command := range boardCommands {
		live[command.name] = true
	}
	var usageText strings.Builder
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			if decl.Name.Name != "runWithIO" {
				continue
			}
			reads, dispatches := 0, 0
			ast.Inspect(decl.Body, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.IndexExpr:
					if id, ok := node.X.(*ast.Ident); ok && id.Name == "args" {
						if index, ok := node.Index.(*ast.BasicLit); ok && index.Value == "0" {
							reads++
						}
					}
				case *ast.CallExpr:
					if id, ok := node.Fun.(*ast.Ident); ok && id.Name == "dispatchBoardCommand" {
						dispatches++
					}
				}
				return true
			})
			if reads != 1 || dispatches != 1 {
				t.Errorf("runWithIO reads args[0] %d times through %d dispatches; every live verb must use the one registry", reads, dispatches)
			}
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				values, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range values.Names {
					if name.Name != "usage" || i >= len(values.Values) {
						continue
					}
					ast.Inspect(values.Values[i], func(node ast.Node) bool {
						if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
							text, err := strconv.Unquote(literal.Value)
							if err == nil {
								usageText.WriteString(text)
							}
						}
						return true
					})
				}
			}
		}
	}
	verbs := 0
	for _, line := range strings.Split(usageText.String(), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "amq-board" || strings.HasPrefix(fields[1], "[") || strings.HasPrefix(fields[1], "(") || strings.HasPrefix(fields[1], "-") {
			continue
		}
		for _, verb := range strings.Split(fields[1], "|") {
			verbs++
			if !live[verb] {
				t.Errorf("documented verb %q is missing from boardCommands", verb)
			}
			if verb == "service" && (len(fields) < 3 || !slices.Contains(serviceCommands, fields[2])) {
				t.Errorf("documented service subcommand is missing from serviceCommands: %q", line)
			}
		}
	}
	if verbs == 0 {
		t.Fatal("the CLI usage yielded no live command registrations")
	}
}

func TestEveryPublicOutputHidesPrivateHarnessIdentifiers(t *testing.T) {
	// The privacy process and fake CLI setup below replace HOME and PATH.
	fakeTools := t.TempDir()
	fakeAMQ := "#!/bin/sh\necho 'privacy sweep executed fake PATH amq' >&2\nexit 97\n"
	if err := os.WriteFile(filepath.Join(fakeTools, "amq"), []byte(fakeAMQ), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeTools+string(os.PathListSeparator)+os.Getenv("PATH"))
	checkCommandRegistry(t)
	if len(knownPrivacyLeaks) != knownPrivacyLeakEntries {
		t.Fatalf("known privacy leak count = %d, want %d; shrink the list and its count together", len(knownPrivacyLeaks), knownPrivacyLeakEntries)
	}
	sweep := newPrivacySweep(t)
	t.Cleanup(func() {
		for _, leak := range knownPrivacyLeaks {
			if sweep.knownHits[leak] == 0 {
				t.Errorf("stale known privacy leak; delete this ratchet entry: %+v", leak)
			}
		}
	})
	t.Run("root and views", func(t *testing.T) {
		expectedByView := map[string]string{
			"inbox": "When?", "home": "question from asker in source", "decisions": "Concise",
			"flow": "Unclaimed task", "floor": "worker", "team": "worker", "coders": "worker", "status": "worker", "models": "model", "cost": "privacy-model",
			"requests": "shown", "orders": "Publish weekly digest", "instructions": "instructions",
			"history": "Completed task", "sources": "amq-history",
			"next": "Unclaimed task", "newteam": "No repositories are configured",
		}
		var cases []struct {
			name, expected string
			args           []string
		}
		for _, format := range [][]string{nil, {"--json"}, {"--html"}, {"--pane-json"}} {
			cases = append(cases, struct {
				name, expected string
				args           []string
			}{name: "root/" + privacyFormat(format), expected: "worker", args: format})
			for _, view := range viewNames {
				if privacyFormat(format) != "text" && privacyFormat(format) != "json" {
					continue
				}
				expected := expectedByView[view]
				if privacyFormat(format) == "text" {
					expected = map[string]string{"inbox": "Today", "requests": "recent request", "decisions": "Concise", "models": "Model"}[view]
					if expected == "" {
						expected = expectedByView[view]
					}
				}
				if expected == "" {
					t.Fatalf("registered view %q has no public-content expectation", view)
				}
				cases = append(cases, struct {
					name, expected string
					args           []string
				}{name: view + "/" + privacyFormat(format), expected: expected, args: append([]string{"--view", view}, format...)})
			}
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				out := sweep.run(t, tc.args...)
				expected := tc.expected
				if tc.name == "root/pane-json" {
					expected = "in_flight"
				}
				if tc.name == "floor/text" || tc.name == "floor/json" {
					expectPublicContent(t, "native-ID worktree reason", out, "No copy command: the folder name is a private session ID. Run `git worktree list` in the project folder.", false)
				}
				if tc.name == "root/json" {
					expectRequestBodyAsSent(t, sweep, out)
				}
				if tc.name == "root/html" {
					// The page names the project folder in a message body by its label.
					expectPublicContent(t, "message body folder label", out, "Inspect "+board.ProjectLabel("", sweep.dir)+"/private/report.go", false)
					// The page names the coordinator without showing a command.
					expectPublicContent(t, "native-ID worktree note", out, "The board cannot identify this worktree safely, so ask the coordinator to identify it and its owner for removal.", false)
					expectPrivacyProjectHeader(t, sweep, out)
				}
				if tc.name == "floor/text" || tc.name == "floor/json" {
					expectPublicContent(t, "removable worktrees", out, "own-wt", false)
					expectPublicContent(t, "home worktree label", out, "Home/own-home-wt", false)
				}
				expectPublicContent(t, strings.Join(tc.args, " "), out, expected, false)
			})
		}
	})
	t.Run("selected cards", func(t *testing.T) {
		if len(sweep.catalogue) < 4 {
			t.Fatalf("selected-card fixture has %d catalogue entries", len(sweep.catalogue))
		}
		for _, entry := range sweep.catalogue {
			if entry.ID == "" || entry.Title == "" {
				t.Fatalf("invalid catalogue fixture: %+v", entry)
			}
			for _, format := range [][]string{nil, {"--json"}} {
				for _, command := range []string{"task", "catalogue"} {
					t.Run(entry.ID+"/"+command+"-"+privacyFormat(format), func(t *testing.T) {
						t.Parallel()
						var out []byte
						if command == "task" {
							out = sweep.run(t, append([]string{"--task", entry.ID}, format...)...)
						} else {
							out = sweep.run(t, "catalogue", "--task", entry.ID)
						}
						expectPublicContent(t, "selected "+command+" card "+entry.ID, out, entry.Title, false)
						if command == "task" && len(format) > 0 && strings.HasPrefix(entry.Authority, "beads:") {
							checked := false
							for _, alias := range entry.Aliases {
								if !strings.HasPrefix(alias, "beads:") {
									continue
								}
								checked = true
								aliasOut := sweep.run(t, "--task", alias, "--json")
								expectPublicContent(t, "public bead alias "+alias, aliasOut, entry.Title, false)
							}
							if !checked {
								t.Fatal("bead catalogue entry has no public bead alias")
							}
						}
					})
				}
			}
		}
	})
	t.Run("served routes", func(t *testing.T) {
		submitted := make(chan board.AnswerRequest, 1)
		live := board.Live{
			Load: func() (board.FileConfig, []string) { return board.FileConfig{Board: board.DefaultConfig()}, nil },
			Build: func(context.Context, board.FileConfig) board.Model {
				model := sweep.model
				model.Config.TeamRoots = []board.TeamRepository{{Name: "privacy", ProjectRoot: sweep.dir, Harness: "claude",
					Models: map[string]string{"safe": "safe-model"}, LauncherPreference: []string{"tmux"}}}
				return model
			},
			Now: time.Now, Logf: func(string, ...any) {}, Ctx: t.Context(), WriteToken: "privacy-write-token",
			Submit: func(_ context.Context, request board.AnswerRequest) board.AnswerResult {
				submitted <- request
				return board.AnswerResult{OK: true, ID: "privacy-response"}
			},
		}
		live.Refresh(t.Context())
		defer live.Wait()
		for _, route := range liveRouteNames(t) {
			t.Run(route, func(t *testing.T) {
				t.Parallel()
				host := "board.test"
				if strings.HasPrefix(route, "signoff/") {
					host = "localhost:1234"
				}
				handler := live.Handler("privacy-route", host)
				method, status := http.MethodGet, http.StatusOK
				requestPath := route
				var body io.Reader
				switch route {
				case "review":
					// This general fixture has no owner audit. A bound but unknown
					// event must not expose a review from another source.
					requestPath = "review?event=missing&session=source"
					status = http.StatusNotFound
				case "actions":
					method, status = http.MethodPost, http.StatusOK
					body = strings.NewReader(`{"action":"send.handle","action_id":"A-12345678-abcdefabcdef","session":"owner","kind":"todo","handle":"worker","text":"safe response"}`)
				case "signoff/challenge":
					method, status = http.MethodPost, http.StatusForbidden
					body = strings.NewReader(`{"action":"answer","item":"one-way","option":"go"}`)
				case "signoff/answer":
					// The board never issued this challenge, so it reports the
					// answer as unconfirmed.
					method, status = http.MethodPost, http.StatusBadGateway
					body = strings.NewReader(`{"action":"answer","item":"one-way","option":"go","nonce":"nonce","credential_id":"credential"}`)
				}
				request := httptest.NewRequest(method, "http://"+host+"/privacy-route/"+requestPath, body)
				request.Host = host
				request.Header.Set("Origin", "http://"+host)
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("X-AMQ-Write-Token", "privacy-write-token")
				out := httptest.NewRecorder()
				handler.ServeHTTP(out, request)
				if out.Code != status {
					t.Errorf("HTTP %s = %d, want %d: %s", route, out.Code, status, out.Body.String())
				}
				if route == "#00" {
					expectPrivacyProjectHeader(t, sweep, out.Body.Bytes())
				}
				if route == "model.json" {
					var document struct{ Project string }
					if err := json.Unmarshal(out.Body.Bytes(), &document); err != nil {
						t.Fatal(err)
					}
					if want := board.ProjectLabel("", sweep.dir); document.Project != want {
						t.Fatalf("model project = %q, want %q", document.Project, want)
					}
				}
				if route == "model.json" {
					expectRequestBodyAsSent(t, sweep, out.Body.Bytes())
				}
				if route == "actions" {
					select {
					case answer := <-submitted:
						if answer.Action != board.ActionSendHandle || answer.Handle != "worker" {
							t.Fatalf("submitted action = %+v", answer)
						}
					default:
						t.Fatal("POST actions did not reach Submit")
					}
				}
				sweep.check(t, "HTTP "+route, out.Body.Bytes())
			})
		}
	})
	var publicBindingKey string
	for _, command := range boardCommands {
		name := command.name
		nested := []string{""}
		if name == "service" {
			nested = append(nested, serviceCommands...)
		}
		if name == "query" {
			for _, q := range boardQueryCommands {
				nested = append(nested, q.name)
			}
		}
		for _, child := range nested {
			spec, known := sweep.commandSpec(name, child)
			if !known {
				t.Fatalf("live command %q has no output contract", name)
			}
			if name == "unbind-claude-list" {
				if publicBindingKey == "" {
					t.Fatal("bind command did not print a public binding key")
				}
				spec.args, spec.expected = []string{"--binding-key", publicBindingKey}, publicBindingKey
			}
			t.Run(strings.TrimSpace(name+" "+child), func(t *testing.T) {
				args := append([]string{name}, spec.args...)
				out, code := sweep.runInput(t, spec.stdin, args...)
				if !slices.Contains(spec.exit, code) {
					t.Fatalf("%v exited %d, want %v: %s", args, code, spec.exit, out)
				}
				expectPublicContent(t, strings.Join(args, " "), out, spec.expected, spec.allowEmpty)
				if name == "bind-claude-list" {
					publicBindingKey = strings.TrimSpace(string(out))
				}
				if !spec.json {
					t.Log("skip --json and --html: this command does not advertise those output formats")
					return
				}
				if name == "metrics" {
					args = append(args, "--format", "json")
				} else {
					args = append(args, "--json")
				}
				out, code = sweep.runInput(t, spec.stdin, args...)
				if !slices.Contains(spec.exit, code) {
					t.Fatalf("%v exited %d, want %v: %s", args, code, spec.exit, out)
				}
				expected := spec.jsonOutput
				if expected == "" {
					expected = spec.expected
				}
				expectPublicContent(t, strings.Join(args, " "), out, expected, spec.allowEmpty)
			})
		}
	}
	t.Run("printed message ref round trip", func(t *testing.T) {
		runAt := func(dir string, args ...string) []byte {
			t.Helper()
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, sweep.exe, args...)
			cmd.Dir, cmd.Env = dir, sweep.commandEnvironment(args)
			out, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				t.Fatalf("amq-board %s exceeded its round-trip bound", args)
			}
			if err != nil {
				t.Fatalf("amq-board %s from %s: %v: %s", args, dir, err, out)
			}
			return out
		}
		task := sweep.taskID("A task")
		if task == "" {
			t.Fatal("round-trip fixture has no task")
		}
		sweep.run(t, "attach", "--task", task, "--message", sweep.key)
		out := runAt(sweep.dir, "--json")
		var published struct {
			Requests struct {
				Recent []struct {
					Message struct {
						ID, Thread, Key string
					} `json:"message"`
				} `json:"recent"`
			} `json:"requests"`
		}
		if err := json.Unmarshal(out, &published); err != nil {
			t.Fatalf("decode public board JSON: %v", err)
		}
		state, err := sweep.store.ReadContext(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		raw := state.Messages[sweep.key]
		ref := ""
		for _, request := range published.Requests.Recent {
			if request.Message.ID == raw.ID && request.Message.Thread == raw.Thread {
				ref = request.Message.Key
			}
		}
		if ref == sweep.key || strings.Contains(ref, sweep.store.BaseRoot) || !strings.HasSuffix(ref, "#"+raw.ID) {
			t.Fatalf("printed message key = %q, want an opaque root ref and message ID", ref)
		}
		sweep.run(t, "detach", "--task", task, "--message", ref)
		state, err = sweep.store.ReadContext(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(state.Tasks[task].Attachments, sweep.key) {
			t.Fatal("printed ref did not detach the same raw message")
		}
		nested := filepath.Join(sweep.dir, "nested", "child")
		if err := os.MkdirAll(nested, 0o700); err != nil {
			t.Fatal(err)
		}
		out = runAt(nested, "attach", "--task", task, "--message", ref)
		sweep.check(t, "amq-board attach from a nested folder", out)
		state, err = sweep.store.ReadContext(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(state.Tasks[task].Attachments, sweep.key) {
			t.Fatal("printed ref did not attach the same raw message from a nested folder")
		}
		out = runAt(sweep.dir, "--task", task, "--json")
		var card struct {
			Task struct {
				Actions []struct {
					Argv    []string `json:"argv"`
					Command string   `json:"command"`
				} `json:"actions"`
			} `json:"task"`
		}
		if err := json.Unmarshal(out, &card); err != nil {
			t.Fatalf("decode selected card: %v", err)
		}
		detachFound := false
		for _, action := range card.Task.Actions {
			if !slices.Contains(action.Argv, "detach") {
				continue
			}
			messageArg := slices.Index(action.Argv, "--message")
			if messageArg >= 0 && messageArg+1 < len(action.Argv) && action.Argv[messageArg+1] == ref && !strings.Contains(action.Command, sweep.key) {
				detachFound = true
			}
		}
		if !detachFound {
			t.Fatalf("selected card has no detach action with the printed ref: %+v", card.Task.Actions)
		}
		sweep.run(t, "dismiss", "--message", ref)
		sweep.run(t, "cancel", "--scope", "action", "--message", ref)
		state, err = sweep.store.ReadContext(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !state.Dismissed[sweep.key] || !state.ActionCancelled[sweep.key] {
			t.Fatalf("printed ref did not update raw dismiss/cancel state: dismissed=%v cancelled=%v", state.Dismissed[sweep.key], state.ActionCancelled[sweep.key])
		}
		sourceAnchor, sourceTask := "", ""
		for _, entry := range sweep.catalogue {
			for _, anchor := range entry.AdmissionAnchors {
				if strings.HasPrefix(anchor, "beads:") {
					sourceAnchor, sourceTask = anchor, entry.ID
				}
			}
		}
		if !strings.HasPrefix(sourceAnchor, "beads:.beads:") || sourceTask == "" {
			t.Fatalf("source admission anchor = %q for task %q, want its own .beads basename", sourceAnchor, sourceTask)
		}
		out = runAt(sweep.dir, "--task", sourceAnchor, "--json")
		var selected struct {
			Task struct {
				ID string `json:"id"`
			} `json:"task"`
		}
		if err := json.Unmarshal(out, &selected); err != nil || selected.Task.ID != sourceTask {
			t.Fatalf("source anchor --task resolution = %q, %v, want %q", selected.Task.ID, err, sourceTask)
		}
	})
	t.Run("legacy check commands and notification", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "board", "testdata", "legacy-claude-publication.json"))
		if err != nil {
			t.Fatal(err)
		}
		var legacy board.Snapshot
		if err := json.Unmarshal(raw, &legacy); err != nil {
			t.Fatal(err)
		}
		state, err := sweep.store.ReadContext(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		acquisition := board.Acquisition{ProjectID: state.ProjectID, Input: state.Input}
		now := time.Now()
		acquisition.Input.Now = now
		legacyResult := legacy.Input.Results[0]
		legacyResult.Result.ObservedAt = now
		replaced := false
		for i := range acquisition.Input.Results {
			if acquisition.Input.Results[i].Name == "claude-tasks" {
				acquisition.Input.Results[i] = legacyResult
				replaced = true
			}
		}
		if !replaced {
			acquisition.Input.Results = append(acquisition.Input.Results, legacyResult)
		}
		state, err = sweep.store.CommitStateFrom(t.Context(), acquisition, state)
		if err != nil {
			t.Fatal(err)
		}
		storedLegacy := false
		for _, result := range state.Input.Results {
			if result.Name == "claude-tasks" && strings.Contains(result.Result.Coverage.Detail, "41111111-2222-4333-8444-555555555555") {
				storedLegacy = true
			}
		}
		if !storedLegacy {
			t.Fatal("legacy publication did not retain its raw private fixture")
		}
		home := legacy.Input.Results[0].Result.Namespace
		rawValues := []string{
			home, filepath.Join(filepath.Dir(home), "locked-home"),
			"51111111-2222-4333-8444-555555555555", "61111111-2222-4333-8444-555555555555", "91111111-2222-4333-8444-555555555555",
			"41111111-2222-4333-8444-555555555555", "unbound native task list container:000000000000 in container:000000000000", "\x1b",
		}
		assertClean := func(label string, output []byte) {
			t.Helper()
			sweep.check(t, label, output)
			for _, value := range rawValues {
				if bytes.Contains(output, []byte(value)) {
					t.Errorf("%s publishes legacy value %q", label, value)
				}
			}
			if !bytes.Contains(output, []byte("Claude task lists unreadable")) {
				t.Errorf("%s lost the generic Claude failure", label)
			}
		}
		for _, args := range [][]string{{"check"}, {"check", "--json"}} {
			out, code := sweep.runInput(t, "", args...)
			if code != 6 {
				t.Fatalf("%v exited %d, want 6: %s", args, code, out)
			}
			if len(args) == 2 {
				var document checkDocument
				if err := json.Unmarshal(out, &document); err != nil {
					t.Fatalf("check --json: %v", err)
				}
			}
			assertClean(strings.Join(args, " "), out)
		}
		recipientRoot := filepath.Join(sweep.store.BaseRoot, "source")
		drainExisting := exec.Command(amqTestExe, "drain", "--root", recipientRoot, "--me", "worker", "--limit", "0", "--json")
		drainExisting.Dir, drainExisting.Env = sweep.dir, sweep.env
		if existing, err := drainExisting.CombinedOutput(); err != nil {
			t.Fatalf("drain worker before floor notice: %v: %s", err, existing)
		}
		out, code := sweep.runInput(t, "", "check", "--notify", "worker", "--as", "user")
		if code != 6 {
			t.Fatalf("check --notify exited %d, want 6: %s", code, out)
		}
		assertClean("check --notify", out)
		drain := exec.Command(amqTestExe, "drain", "--root", recipientRoot, "--me", "worker", "--include-body", "--limit", "0", "--json")
		drain.Dir, drain.Env = sweep.dir, sweep.env
		var drainStderr bytes.Buffer
		drain.Stderr = &drainStderr
		delivered, err := drain.Output()
		if err != nil {
			t.Fatalf("drain delivered floor notice: %v: %s", err, drainStderr.String())
		}
		var drained struct {
			Drained []struct{ Body string }
		}
		if err := json.Unmarshal(delivered, &drained); err != nil {
			t.Fatalf("decode delivered floor notice: %v: %s", err, delivered)
		}
		found := false
		for _, message := range drained.Drained {
			if strings.Contains(message.Body, "source claude-tasks did not read") {
				found = true
				assertClean("delivered floor notice", []byte(message.Body))
			}
		}
		if !found {
			t.Fatalf("worker inbox has no Claude floor notice: %s", delivered)
		}
	})
}

func privacyFormat(args []string) string {
	if len(args) == 0 {
		return "text"
	}
	return strings.TrimLeft(args[0], "-")
}

// liveRouteNames reads the actual Live.Handler routing code. Adding a route
// automatically joins this sweep without a copied public-route catalogue.
func liveRouteNames(t *testing.T) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(amqBoardTestPackageDir(), "..", "..", "internal", "board", "serve.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var routes []string
	add := func(lit ast.Expr) {
		literal, ok := lit.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return
		}
		route, err := strconv.Unquote(literal.Value)
		if err != nil {
			return
		}
		if !seen[route] {
			seen[route] = true
			routes = append(routes, route)
		}
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "Handler" || fn.Recv == nil {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.SwitchStmt:
				if id, ok := node.Tag.(*ast.Ident); ok && id.Name == "rest" {
					for _, stmt := range node.Body.List {
						for _, value := range stmt.(*ast.CaseClause).List {
							add(value)
						}
					}
				}
			case *ast.BinaryExpr:
				if node.Op == token.EQL {
					if id, ok := node.X.(*ast.Ident); ok && id.Name == "rest" {
						add(node.Y)
					}
				}
			}
			return true
		})
	}
	if len(routes) == 0 {
		t.Fatal("Live.Handler yielded no routes for the privacy sweep")
	}
	return routes
}
