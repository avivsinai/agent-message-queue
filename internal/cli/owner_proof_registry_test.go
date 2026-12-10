package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestRunOwnerSendRequiresAMMEWithManagedPins(t *testing.T) {
	clearInstructionAgentMarkers(t)
	setOptionalEnv(t, envMe, "", false)
	t.Setenv("AMQ_NO_UPDATE_CHECK", "1")
	root := t.TempDir()
	if err := runInit([]string{"--root", root, "--agents", "lead,user"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envRoot, root)
	t.Setenv(envBaseRoot, root)
	t.Setenv(envSession, "")
	err := Run([]string{"send", "--root", root, "--me", "user", "--to", "lead", "--body", "forged owner words", "--json"}, "test")
	pin, pinPresent := os.LookupEnv(envMe)
	if err == nil || GetExitCode(err) != ExitContextMismatch {
		t.Fatalf("Run owner send error = %v, want context mismatch; AM_ME=%q present=%v AM_BASE_ROOT=%q", err, pin, pinPresent, os.Getenv(envBaseRoot))
	}
}

func TestOwnerProofCommandRegistryIsExhaustive(t *testing.T) {
	classified := map[string]bool{}
	for _, group := range []struct {
		ownerProof bool
		paths      []string
	}{
		{ownerProof: true, paths: []string{
			"__instruction-capture",
			"cleanup",
			"instruction configure",
			"instruction promote",
			"instruction resolve",
			"instruction supersede",
			"reply",
			"send",
			"thread settle",
			"board attach",
			"board bind-claude-list",
			"board cancel",
			"board detach",
			"board dismiss",
			"board reopen",
			"board retro",
			"board unbind-claude-list",
		}},
		{ownerProof: false, paths: []string{
			"__codex-notify",
			"__launch-exec",
			"__terminal-relay",
			"completion",
			"coop",
			"coop exec",
			"coop hook",
			"coop init",
			"coop install-hooks",
			"coop join",
			"coop leave",
			"coop named-inject",
			"coop parent-start",
			"coop uninstall-hooks",
			"dispatch",
			"dispatch assign",
			"dispatch finish",
			"dispatch land",
			"dispatch move",
			"dispatch next",
			"dlq",
			"dlq list",
			"dlq purge",
			"dlq read",
			"dlq retry",
			"doctor",
			"drain",
			"env",
			"gate",
			"gate check",
			"gate status",
			"handoff",
			"help",
			"init",
			"integration",
			"instruction",
			"instruction show",
			"launch",
			"list",
			"monitor",
			"peer",
			"peer pair",
			"presence",
			"presence list",
			"presence set",
			"read",
			"receipts",
			"receipts list",
			"receipts wait",
			"route",
			"route explain",
			"route peers",
			"session",
			"session create",
			"session list",
			"session resume",
			"setup",
			"shell-setup",
			"swarm",
			"swarm block",
			"swarm bridge",
			"swarm claim",
			"swarm complete",
			"swarm fail",
			"swarm join",
			"swarm leave",
			"swarm list",
			"swarm tasks",
			"thread",
			"thread list",
			"thread open",
			"trace",
			"upgrade",
			"wake",
			"wake check",
			"wake config",
			"wake dialog",
			"wake install-dialog-hook",
			"wake recover-owner",
			"wake repair",
			"wake restart",
			"wake retire",
			"wake uninstall-dialog-hook",
			"watch",
			"who",
			"board catalogue",
		}},
	} {
		for _, path := range group.paths {
			if _, duplicate := classified[path]; duplicate {
				t.Fatalf("duplicate owner-proof classification for %q", path)
			}
			classified[path] = group.ownerProof
		}
	}
	registered := discoverOwnerProofDispatchPaths(t, commands)
	registrySeen := map[string]bool{}
	var walk func(string, []CommandInfo)
	walk = func(parent string, commands []CommandInfo) {
		for _, command := range commands {
			path := command.Name
			if parent != "" {
				path = parent + " " + path
			}
			if registrySeen[path] {
				t.Fatalf("command %q is registered more than once", path)
			}
			registrySeen[path] = true
			registered[path] = true
			walk(path, command.Children)
		}
	}
	walk("", commands)

	// amq-board has a separate main package. Discover its runOwner dispatch
	// instead of trusting a second hand-maintained command list.
	repoRoot, err := cliTestRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	boardDir := filepath.Join(repoRoot, "cmd", "amq-board")
	graph := loadBoardOwnerGraph(t, boardDir)
	assertBoardOwnerWriterSets(t, graph)
	for _, path := range boardOwnerDispatchPaths(t, graph) {
		if registered[path] {
			t.Fatalf("command %q is registered more than once", path)
		}
		registered[path] = true
	}
	for _, seam := range []struct{ file, function string }{
		{"snapshot.go", "runOwner"},
		{"answer.go", "ownerAnswer"},
		{"answer.go", "submitAnswer"},
		{"owner_action.go", "runOwnerActionWithExec"},
		{"owner_launch.go", "submitOwnerLaunch"},
		{"retro_assign.go", "runRetroAssign"},
	} {
		checkBoardOwnerGuardOrder(t, filepath.Join(boardDir, seam.file), seam.function, graph.transitive)
	}
	for path := range registered {
		if _, ok := classified[path]; !ok {
			t.Errorf("command %q has no owner-proof classification", path)
		}
	}
	for path := range classified {
		if !registered[path] {
			t.Errorf("owner-proof classification names unknown command %q", path)
		}
	}
	writers := map[string]int{}
	for _, writer := range ownerProofWriterCases(nil, nil) {
		writers[writer.path]++
		if ownerProof, ok := classified[writer.path]; !ok || !ownerProof {
			t.Errorf("writer %q is not classified ownerProof:true", writer.path)
		}
	}
	boardProbes := map[string]bool{
		"board attach": true, "board bind-claude-list": true, "board cancel": true,
		"board detach": true, "board dismiss": true, "board reopen": true,
		"board retro": true, "board unbind-claude-list": true,
	}
	for path, ownerProof := range classified {
		if ownerProof && writers[path] == 0 && !boardProbes[path] {
			t.Errorf("owner-proof command %q has no writer probe", path)
		}
	}
}

type boardOwnerGraph struct {
	direct     map[string]bool
	transitive map[string]bool
	present    map[string]bool
	main       *ast.File
}

func loadBoardOwnerGraph(t *testing.T, dir string) boardOwnerGraph {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	graph := boardOwnerGraph{direct: map[string]bool{}, transitive: map[string]bool{}, present: map[string]bool{}}
	functions := map[string]*ast.FuncDecl{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Base(path) == "main.go" {
			graph.main = file
		}
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			functions[fn.Name.Name] = fn
			graph.present[fn.Name.Name] = true
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if boardOwnerDirectStoreWrite(call) {
						graph.direct[fn.Name.Name] = true
						graph.transitive[fn.Name.Name] = true
					}
					if boardOwnerExternalWriteCall(call) {
						graph.transitive[fn.Name.Name] = true
					}
				}
				return true
			})
		}
	}
	for name := range functions {
		if boardOwnerExternalWriter(name) {
			graph.transitive[name] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for name, fn := range functions {
			if graph.transitive[name] {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				if callee, ok := call.Fun.(*ast.Ident); ok && graph.transitive[callee.Name] {
					graph.transitive[name] = true
					changed = true
				}
				return true
			})
		}
	}
	if graph.main == nil {
		t.Fatal("board main.go not found")
	}
	return graph
}

func assertBoardOwnerWriterSets(t *testing.T, graph boardOwnerGraph) {
	t.Helper()
	direct := []string{"assignRetroFix", "dispatchOwnerLaunch", "ownerAnswer", "runOwner", "runOwnerActionWithExec"}
	transitive := []string{"assignRetroFix", "dispatchOwnerLaunch", "main", "ownerAnswer", "run", "runOwner", "runOwnerAction", "runOwnerActionWithExec", "runRetro", "runRetroAssign", "runServe", "runWithIO", "submitAnswer", "submitOwnerDispatch", "submitOwnerLaunch", "submitOwnerSend"}
	if graph.present["submitTeamCreate"] {
		direct = append(direct, "submitTeamCreate", "teamSaveProgress")
		transitive = append(transitive, "continueTeamCreate", "createTeamSession", "runTeamLaunch", "runTeamMission", "runTeamSetup", "submitTeamCreate", "teamSaveProgress", "teamSetupPreflight")
	}
	for _, check := range []struct {
		name string
		got  map[string]bool
		want []string
	}{
		{name: "direct", got: graph.direct, want: direct},
		{name: "transitive", got: graph.transitive, want: transitive},
	} {
		var got []string
		for name := range check.got {
			got = append(got, name)
		}
		slices.Sort(got)
		slices.Sort(check.want)
		if !slices.Equal(got, check.want) {
			t.Errorf("%s board writers changed: got %v want %v; register and guard each new writer", check.name, got, check.want)
		}
	}
}

func boardOwnerDispatchPaths(t *testing.T, graph boardOwnerGraph) []string {
	t.Helper()
	var commands []string
	ast.Inspect(graph.main, func(node ast.Node) bool {
		clause, ok := node.(*ast.CaseClause)
		if !ok {
			return true
		}
		owner := false
		ast.Inspect(clause, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if name, ok := call.Fun.(*ast.Ident); ok && graph.transitive[name.Name] {
				owner = true
			}
			return true
		})
		if !owner {
			return false
		}
		for _, expression := range clause.List {
			literal, ok := expression.(*ast.BasicLit)
			if !ok {
				t.Errorf("board owner dispatch has a nonliteral command")
				continue
			}
			name, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Errorf("board owner dispatch command: %v", err)
				continue
			}
			commands = append(commands, "board "+name)
		}
		return false
	})
	if len(commands) == 0 {
		t.Fatal("no board owner dispatch found")
	}
	return commands
}

func checkBoardOwnerGuardOrder(t *testing.T, path, function string, writers map[string]bool) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var body *ast.BlockStmt
	for _, declaration := range file.Decls {
		if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Name.Name == function {
			body = fn.Body
		}
	}
	if body == nil {
		t.Errorf("%s: function %s not found", path, function)
		return
	}
	var guard, write token.Pos
	ast.Inspect(body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if name, ok := call.Fun.(*ast.Ident); ok && (name.Name == "guardBoardOwnerWrite" || name.Name == "boardOwnerWriteRefusal") && !guard.IsValid() {
			guard = call.Pos()
		}
		if !write.IsValid() && boardOwnerWriteCall(call, writers) {
			write = call.Pos()
		}
		return true
	})
	if !guard.IsValid() {
		t.Errorf("%s: %s has no owner-proof guard", path, function)
	} else if write.IsValid() && guard > write {
		t.Errorf("%s: %s writes before its owner-proof guard", path, function)
	}
}

func boardOwnerDirectStoreWrite(call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch selector.Sel.Name {
	case "Apply", "BindClaudeList", "UnbindClaudeListKey", "ReserveOwnerAction", "CommitOwnerAction", "WithAnswerSnapshot":
		return true
	}
	return false
}

func boardOwnerExternalWriter(name string) bool {
	switch name {
	case "createTeamSession", "teamSetupPreflight", "runTeamSetup", "runTeamLaunch":
		return true
	}
	return false
}

func boardOwnerExternalWriteCall(call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "EnsureRecord"
}

func boardOwnerWriteCall(call *ast.CallExpr, writers map[string]bool) bool {
	if boardOwnerDirectStoreWrite(call) || boardOwnerExternalWriteCall(call) {
		return true
	}
	name, ok := call.Fun.(*ast.Ident)
	return ok && writers[name.Name]
}
