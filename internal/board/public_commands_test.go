package board

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Public copy commands must resolve the owner's project without disclosing
// the authenticated queue's absolute path.
func TestPublicCopyCommandsOmitAbsoluteRoot(t *testing.T) {
	const root = "/private/authenticated/queue"
	question := QuestionPlan{Obligation: ObligationFacts{OpenerID: "ask", OwnerSession: "s1"}, Root: root}
	answer := question.copy(projectIdentityCache{}, "answer", "answer", "")
	if answer.ProjectHint() != projectFolderHint || strings.Contains(answer.Command, projectFolderHint) {
		t.Fatalf("project hint is not separate display text: %+v", answer)
	}

	messageAction, ok := MessageAgent(root, "", "worker")
	if !ok {
		t.Fatal("base message action was refused")
	}
	threadAction, ok := ShowThread(root+"/s1", "s1", "p2p/lead__user")
	if !ok {
		t.Fatal("thread action was refused")
	}
	sessionList, ok := SessionList(root, "s1")
	if !ok {
		t.Fatal("session-list action was refused")
	}
	exact := messageActionsCached(Message{ID: "ask", Thread: "p2p/lead__user", Root: root}, projectIdentityCache{})
	if len(exact) != 1 {
		t.Fatalf("exact-message actions = %+v", exact)
	}

	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	ask.Root = root
	answered := requestMessage("answered", "answer", ask.Thread, reservedHuman, []string{"lead"}, "s1", requestNow, ask.ID)
	items := answeredItems(map[string]Message{ask.Key: ask, answered.Key: answered}, nil, requestNow, projectIdentityCache{}, testLabelKey, nil)
	if len(items) != 1 || items[0].Read == nil {
		t.Fatalf("answered items = %+v", items)
	}

	for _, tc := range []struct {
		name    string
		argv    []string
		command string
	}{
		{name: "question answer", argv: answer.Argv, command: answer.Command},
		{name: "base message", argv: messageAction.Argv, command: messageAction.Command},
		{name: "show thread", argv: threadAction.Argv, command: threadAction.Command},
		{name: "model-change thread", command: ownerThreadCheck(root, "s1", "p2p/lead__user")},
		{name: "owner launch recovery", argv: sessionList.Argv, command: sessionList.Command},
		{name: "message action", argv: exact[0].Argv, command: exact[0].Command},
		{name: "answered question", argv: items[0].Read.Argv, command: items[0].Read.Command},
		{name: "model-error requests", command: modelErrorInspectCommand(Model{}, Station{Handle: "worker"}, []openWorkAsk{{root: root}})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertPublicCommand(t, tc.argv, tc.command, root)
		})
	}
}

func TestBeadActionsRequireTheAcquiredProjectDatabase(t *testing.T) {
	root := t.TempDir()
	defaultDB := filepath.Join(t.TempDir(), "default", "beads.db")
	otherDB := filepath.Join(t.TempDir(), "other", "beads.db")
	known := map[string]string{"demo-r1": "open"}
	item := Item{Source: "beads", Namespace: otherDB, Ref: Ref{Kind: RefBead, ID: "demo-r1"}, Title: "Same id in two databases", State: StateOpenUnowned}
	if action, ok := ShowBeadProject(root, "", item, defaultDB, known); ok {
		t.Fatalf("foreign database produced a show action: %+v", action)
	}
	if action, ok := ClaimBeadProject(root, "", item, defaultDB, known); ok {
		t.Fatalf("foreign database produced a claim action: %+v", action)
	}
	emptyItem := item
	emptyItem.Namespace = ""
	if action, ok := ShowBeadProject(root, "", emptyItem, "", known); ok {
		t.Fatalf("empty database produced a show action: %+v", action)
	}
	if action, ok := ClaimBeadProject(root, "", emptyItem, "", known); ok {
		t.Fatalf("empty database produced a claim action: %+v", action)
	}
	if _, ok := projectBeadDatabase(nil); ok {
		t.Fatal("missing bead acquisition authorized a project database")
	}
	validItem := item
	validItem.Namespace = defaultDB
	for _, test := range []struct {
		name, root, session string
		item                Item
		known               map[string]string
	}{
		{name: "relative project root", root: "relative", item: validItem, known: known},
		{name: "empty project root", root: "", item: validItem, known: known},
		{name: "invalid session", root: root, session: "-bad", item: validItem, known: known},
		{name: "control in project root", root: "/tmp/bad\nroot", item: validItem, known: known},
		{name: "not a bead", root: root, item: Item{Ref: Ref{Kind: "claude-task", ID: "demo-r1"}, Namespace: defaultDB}, known: known},
		{name: "unknown bead", root: root, item: Item{Ref: Ref{Kind: RefBead, ID: "demo-r2"}, Namespace: defaultDB}, known: known},
	} {
		t.Run(test.name, func(t *testing.T) {
			if action, ok := ShowBeadProject(test.root, test.session, test.item, defaultDB, test.known); ok {
				t.Fatalf("show action = %+v, want refused", action)
			}
			if action, ok := ClaimBeadProject(test.root, test.session, test.item, defaultDB, test.known); ok {
				t.Fatalf("claim action = %+v, want refused", action)
			}
		})
	}
	if action, ok := ShowBeadProject(root, "", validItem, defaultDB, known); !ok || !strings.Contains(action.Command, `cd -P -- "${AM_BASE_ROOT:?}/.."`) || !strings.Contains(action.Command, "unset BEADS_DIR BEADS_DB") {
		t.Fatalf("valid show action is not database-bound: %+v", action)
	}
	if action, ok := ClaimBeadProject(root, "", validItem, defaultDB, known); !ok || !strings.Contains(action.Command, `cd -P -- "${AM_BASE_ROOT:?}/.."`) || strings.Contains(action.Command, "--me "+reservedHuman) {
		t.Fatalf("valid claim action is not seat- and database-bound: %+v", action)
	}

	now := time.Now()
	alias := "beads:" + otherDB + ":demo-r1"
	snapshot := Snapshot{
		BaseRoot: root,
		Input: Input{Known: known, Results: []NamedResult{
			{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now, Namespace: defaultDB}},
			{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{BaseRoot: root}}},
		}},
		Facts: map[string]AliasFact{alias: {Fact: item, ObservedAt: now}},
		Tasks: map[string]Task{"bead:demo-r1": {ID: "bead:demo-r1", Title: item.Title, Authority: alias, Aliases: []string{alias}, Fact: item, ObservedAt: now}},
	}
	assertRefused := func(t *testing.T, model Model) {
		t.Helper()
		for _, column := range model.Columns {
			for _, card := range column.Cards {
				if card.ID != "bead:demo-r1" {
					continue
				}
				if len(card.Actions) != 0 {
					t.Fatalf("unverified database produced actions: %+v", card.Actions)
				}
				foundReason := false
				for _, mark := range card.Marks {
					foundReason = foundReason || mark == beadDatabaseActionRefused
				}
				if !foundReason {
					t.Fatalf("missing fixed refusal reason: %+v", card.Marks)
				}
				return
			}
		}
		t.Fatal("bead card is missing")
	}
	t.Run("foreign saved namespace", func(t *testing.T) {
		assertRefused(t, snapshot.Project(DefaultConfig(), now, "test"))
	})
	t.Run("single acquisition copies the namespace", func(t *testing.T) {
		input := validItem
		input.Namespace = ""
		model := Build(Input{Known: known, Now: now, Results: []NamedResult{
			{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now, Namespace: defaultDB, Items: []Item{input}}},
			{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{BaseRoot: root}}},
		}})
		for _, column := range model.Columns {
			for _, card := range column.Cards {
				if card.ID == "bead:demo-r1" && len(card.Actions) > 0 {
					return
				}
			}
		}
		t.Fatal("one acquired database did not authorize bead actions")
	})
	t.Run("Build ambiguous acquisition marks the refusal", func(t *testing.T) {
		assertRefused(t, Build(Input{Known: known, Now: now, Results: []NamedResult{
			{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now, Namespace: defaultDB, Items: []Item{item}}},
			{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now, Namespace: otherDB, Items: []Item{item}}},
			{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{BaseRoot: root}}},
		}}))
	})
	t.Run("ambiguous acquisition", func(t *testing.T) {
		ambiguous := snapshot
		ambiguousItem := item
		ambiguousItem.Namespace = otherDB
		ambiguous.Input.Results = append([]NamedResult(nil), snapshot.Input.Results...)
		ambiguous.Input.Results = append(ambiguous.Input.Results, NamedResult{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now, Namespace: otherDB}})
		ambiguous.Facts = map[string]AliasFact{alias: {Fact: ambiguousItem, ObservedAt: now}}
		ambiguous.Tasks = map[string]Task{"bead:demo-r1": {ID: "bead:demo-r1", Title: item.Title, Authority: alias, Aliases: []string{alias}, Fact: ambiguousItem, ObservedAt: now}}
		assertRefused(t, ambiguous.Project(DefaultConfig(), now, "test"))
	})
	if snapshot.Facts[alias].Fact.Namespace != otherDB {
		t.Fatal("public projection changed the private bead namespace")
	}
}

func assertPublicCommand(t *testing.T, argv []string, command, root string) {
	t.Helper()
	if strings.Contains(command, root) || strings.Contains(command, "--root") {
		t.Fatalf("public command exposes a root: %q", command)
	}
	if !strings.HasPrefix(command, "(unset AM_ROOT AM_BASE_ROOT AM_SESSION AM_ROOT_ID AM_BASE_ROOT_ID AMQ_GLOBAL_ROOT; amq_context=") {
		t.Fatalf("public command does not establish its own route: %q", command)
	}
	if !strings.Contains(command, "$AM_BASE_ROOT_ID") || !strings.Contains(command, "run this from the project folder") {
		t.Fatalf("public command does not bind the project identity: %q", command)
	}
	if strings.Contains(command, "--ignore-session-pin") || strings.Contains(command, projectFolderHint) {
		t.Fatalf("public command mixes routing or display text into execution: %q", command)
	}
	for i, arg := range argv {
		if arg == "--root" || strings.Contains(arg, root) {
			t.Fatalf("public argv exposes a root at %d: %v", i, argv)
		}
	}
	if output, err := exec.Command("/bin/sh", "-n", "-c", command).CombinedOutput(); err != nil {
		t.Fatalf("root-free command does not parse: %v\n%s\n%s", err, output, command)
	}
}
