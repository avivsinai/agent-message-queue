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
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

// privacySweep exercises the real command and HTTP boundaries. Synthetic
// identifiers occupy valid native roles so joins place them in the ordinary
// text, machine and page outputs. Private paths are not command arguments.
type privacySweep struct {
	exe, dir   string
	env        []string
	markers    map[string]string
	model      board.Model
	catalogue  []board.TaskCatalogueEntry
	store      board.Store
	key        string
	claudeHome string
}

var (
	privacyBoardOnce sync.Once
	privacyBoardExe  string
)

func buildPrivacyBoard() string {
	buildAMQTestBinary()
	privacyBoardOnce.Do(func() {
		privacyBoardExe = amqTestDir + string(filepath.Separator) + "amq-board"
		build := exec.Command("go", "build", "-o", privacyBoardExe, ".")
		if out, err := build.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "build amq-board for privacy test: %v: %s\n", err, out)
			os.Exit(1)
		}
	})
	return privacyBoardExe
}

func newPrivacySweep(t *testing.T) privacySweep {
	t.Helper()
	bin := buildPrivacyBoard()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	home := os.Getenv("HOME")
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
	)
	claudeHome := filepath.Join(home, "claude")
	codexHome := filepath.Join(home, "codex")
	if err := os.MkdirAll(claudeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.BindClaudeList(t.Context(), claudeHome, claudeList, false); err != nil {
		t.Fatal(err)
	}
	f.run("send", "--root", f.rootDir, "--me", "user", "--to", "worker", "--kind", "decision", "--body", "Publish weekly digest", "--thread", "standing-orders", "--labels", "standing-order")
	history, messages, evidence, receipts := source.ReadHistory(t.Context(), f.env, f.store.BaseRoot, nil, nil)
	if history.Status != board.StatusOK {
		t.Fatalf("standing-order history: %+v", history)
	}
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	binding := state.ClaudeLists[board.ClaudeListKey(claudeHome, claudeList)]
	claudeNS := board.ClaudeListKey(claudeHome, claudeList)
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
				PresenceSource: "notifier_live", PresenceStatus: "active",
				HookActivity: &presence.HookActivity{State: "running", ObservedAt: state.PublishedAt.Format(time.RFC3339Nano), SessionID: nativeSession},
			}}
			if nr.Result.AMQ == nil {
				nr.Result.AMQ = &board.AMQContext{BaseRoot: f.store.BaseRoot}
			}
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
	for i := range acquisition.Input.Results {
		nr := &acquisition.Input.Results[i]
		if nr.Name == "beads" {
			nr.Result.Items = append(nr.Result.Items, board.Item{Source: "beads", Ref: board.Ref{Kind: board.RefBead, ID: "done-123"}, Title: "Completed task", State: board.StateDone, Structural: true, UpdatedAt: now})
		}
	}
	price := 1.25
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
		}},
	}
	lead := "owner"
	record := board.ProjectRecord{
		SchemaVersion: 1, Key: "privacy-demo", Title: "Publish privacy checks", Status: "active", Lead: &lead, Recorded: true, UpdatedAt: now.UTC().Format(time.RFC3339),
		Areas:  []board.ProjectArea{{Key: "core", Title: "Core checks"}},
		Pieces: []board.ProjectPiece{{N: 1, Area: "core", Title: "Publish privacy checks", State: "being_built", PRs: []board.ProjectPR{}, Waits: []board.ProjectWait{}}},
	}
	recordData, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	projectsDir := filepath.Join(f.store.BaseRoot, board.ProjectDirectory)
	if err := os.MkdirAll(projectsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"manifest.json":     []byte(`{"schema_version":1,"layer":"projects","owns":["extensions/projects/*.json"]}`),
		"_teams.json":       []byte(`{"schema_version":1,"teams":[]}`),
		"privacy-demo.json": recordData,
	} {
		if err := os.WriteFile(filepath.Join(projectsDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	acquisition.Input.Now = now
	acquisition.Input.Results = append(acquisition.Input.Results,
		board.NamedResult{Name: "codex-goals", Result: board.Result{
			Status: board.StatusOK, ObservedAt: now,
			Items:        []board.Item{{Source: "codex-goals", Ref: board.Ref{Kind: "codex-goal", ID: codexGoal}, Container: codexThread, Namespace: codexHome, Title: "Native goal", State: board.StateActive, Structural: true, UpdatedAt: now}},
			NativeScopes: map[string]board.NativeScope{codexHome: {Complete: true}},
		}},
		board.NamedResult{Name: "claude-tasks", Result: board.Result{
			Status: board.StatusOK, ObservedAt: now,
			Items:        []board.Item{{Source: "claude-tasks", Ref: board.Ref{Kind: "claude-task", ID: "1"}, Namespace: claudeNS, BindingRevision: binding.Revision, Title: "Native task", State: board.StateActive, Structural: true, UpdatedAt: now}},
			NativeScopes: map[string]board.NativeScope{claudeNS: {Complete: true, BindingRevision: binding.Revision}},
		}},
	)
	state, err = f.store.CommitStateFrom(t.Context(), acquisition, state)
	if err != nil {
		t.Fatal(err)
	}
	model := state.ProjectFresh(board.DefaultConfig(), now, "privacy-sweep", f.store.Freshness())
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
	tools := t.TempDir()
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
	return privacySweep{exe: bin, dir: f.projectDir, env: env, model: model, catalogue: model.Catalogue, store: f.store, key: f.key, claudeHome: claudeHome, markers: map[string]string{
		"claude-list": claudeList, "codex-thread": codexThread, "native-session": nativeSession,
		"conversation-id": conversationID, "home": privateHome,
	}}
}

func (p privacySweep) check(t *testing.T, label string, output []byte) {
	t.Helper()
	for name, marker := range p.markers {
		if bytes.Contains(output, []byte(marker)) {
			t.Errorf("%s leaks %s %q", label, name, marker)
		}
	}
}

func (p privacySweep) run(t *testing.T, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.exe, args...)
	cmd.Dir, cmd.Env = p.dir, p.env
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("amq-board %s: %v", args, err)
	}
	if ctx.Err() != nil {
		t.Fatalf("amq-board %s exceeded its privacy sweep bound", args)
	}
	p.check(t, "amq-board "+strings.Join(args, " "), out)
	return out
}

func TestEveryPublicOutputHidesPrivateHarnessIdentifiers(t *testing.T) {
	sweep := newPrivacySweep(t)
	t.Run("root and views", func(t *testing.T) {
		var cases []struct {
			name string
			args []string
		}
		for _, format := range [][]string{nil, {"--json"}, {"--html"}, {"--pane-json"}} {
			cases = append(cases, struct {
				name string
				args []string
			}{name: "root/" + privacyFormat(format), args: format})
			for _, view := range viewNames {
				if privacyFormat(format) != "text" && privacyFormat(format) != "json" {
					continue
				}
				cases = append(cases, struct {
					name string
					args []string
				}{name: view + "/" + privacyFormat(format), args: append([]string{"--view", view}, format...)})
			}
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				out := sweep.run(t, tc.args...)
				if len(out) == 0 {
					t.Errorf("%v produced no public output", tc.args)
				}
			})
		}
	})
	t.Run("served routes", func(t *testing.T) {
		live := board.Live{
			Load:  func() (board.FileConfig, []string) { return board.FileConfig{Board: board.DefaultConfig()}, nil },
			Build: func(context.Context, board.FileConfig, bool) board.Model { return sweep.model },
			Now:   time.Now, Logf: func(string, ...any) {}, Ctx: t.Context(),
		}
		live.Refresh(t.Context(), false)
		handler := live.Handler("privacy-route", "board.test")
		for _, route := range liveRouteNames(t) {
			t.Run(route, func(t *testing.T) {
				t.Parallel()
				out := httptest.NewRecorder()
				handler.ServeHTTP(out, httptest.NewRequest(http.MethodGet, "http://board.test/privacy-route/"+route, nil))
				sweep.check(t, "HTTP "+route, out.Body.Bytes())
			})
		}
	})
	for _, command := range boardCommands {
		name := command.name
		nested := []string{""}
		if name == "service" {
			nested = append(nested, serviceCommands...)
		}
		for _, child := range nested {
			if name == "catalogue" {
				continue
			}
			name := name
			child := child
			t.Run(strings.TrimSpace(name+" "+child), func(t *testing.T) {
				args := []string{name}
				if child != "" {
					args = append(args, child)
				}
				if name == "serve" {
					args = append(args, "--help")
				}
				for _, format := range [][]string{nil, {"--json"}, {"--html"}} {
					call := append(append([]string(nil), args...), format...)
					t.Run(privacyFormat(format), func(t *testing.T) { sweep.run(t, call...) })
				}
			})
		}
	}
	for _, format := range [][]string{nil, {"--json"}, {"--html"}, {"--task", "fresh-123"}} {
		sweep.run(t, append([]string{"catalogue"}, format...)...)
	}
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
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "..", "internal", "board", "serve.go"), nil, 0)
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
