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
			"instruction answer",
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
			"board serve",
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
	commands   ast.Node
}

func loadBoardOwnerGraph(t *testing.T, dir string) boardOwnerGraph {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	graph := boardOwnerGraph{direct: map[string]bool{}, transitive: map[string]bool{}, present: map[string]bool{}}
	// Nodes are top-level functions, methods and package-level var values.
	bodies := map[string][]ast.Node{}
	topLevel := map[*ast.ValueSpec]bool{}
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
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				if declaration.Body == nil {
					continue
				}
				// Methods live in their own namespace: "." + name.
				key := declaration.Name.Name
				if declaration.Recv != nil {
					key = "." + key
				}
				bodies[key] = append(bodies[key], declaration.Body)
				graph.present[key] = true
			case *ast.GenDecl:
				for _, spec := range declaration.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					topLevel[value] = true
					for i, name := range value.Names {
						if i < len(value.Values) {
							bodies[name.Name] = append(bodies[name.Name], value.Values[i])
							graph.present[name.Name] = true
							if name.Name == "boardCommands" {
								graph.commands = value.Values[i]
							}
						}
					}
				}
			}
		}
	}
	// Leaves: any reference (call or value) to a write primitive.
	for name, nodes := range bodies {
		for _, node := range nodes {
			ast.Inspect(node, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.SelectorExpr:
					if boardOwnerStorePrimitive(node.Sel.Name) {
						graph.direct[name] = true
						graph.transitive[name] = true
					}
					if boardOwnerExternalPrimitive(node.Sel.Name) {
						graph.transitive[name] = true
					}
				case *ast.CompositeLit:
					if boardOwnerWriteArgv(node) {
						graph.transitive[name] = true
					}
				case *ast.BasicLit:
					if node.Value == `"--apply"` {
						graph.transitive[name] = true
					}
				}
				return true
			})
		}
	}
	// Edges: any reference to a writer, not only a direct call by name.
	for changed := true; changed; {
		changed = false
		for name, nodes := range bodies {
			if graph.transitive[name] {
				continue
			}
			for _, node := range nodes {
				if boardOwnerReferencesWriter(node, graph.transitive, topLevel) {
					graph.transitive[name] = true
					changed = true
					break
				}
			}
		}
	}
	if graph.main == nil {
		t.Fatal("board main.go not found")
	}
	return graph
}

func boardOwnerReferencesWriter(root ast.Node, writers map[string]bool, topLevel map[*ast.ValueSpec]bool) bool {
	found := false
	var visit func(ast.Node) bool
	visit = func(node ast.Node) bool {
		if found || node == nil {
			return false
		}
		switch node := node.(type) {
		case *ast.SelectorExpr:
			if writers["."+node.Sel.Name] {
				found = true
				return false
			}
			ast.Inspect(node.X, visit)
			return false
		case *ast.KeyValueExpr:
			if _, field := node.Key.(*ast.Ident); !field {
				ast.Inspect(node.Key, visit)
			}
			ast.Inspect(node.Value, visit)
			return false
		case *ast.Ident:
			if !writers[node.Name] {
				return true
			}
			// Unresolved names are package-level declarations in another file.
			if node.Obj == nil || node.Obj.Kind == ast.Fun {
				found = true
			} else if spec, ok := node.Obj.Decl.(*ast.ValueSpec); ok && node.Obj.Kind == ast.Var && topLevel[spec] {
				found = true
			}
		}
		return true
	}
	ast.Inspect(root, visit)
	return found
}

func boardOwnerStorePrimitive(name string) bool {
	switch name {
	case "Apply", "BindClaudeList", "UnbindClaudeListKey", "ReserveOwnerAction", "CommitOwnerAction", "WithAnswerSnapshot":
		return true
	}
	return false
}

// External owner writes: the team record, the typed launch apply seam, and
// amq argv that creates a session or runs setup.
func boardOwnerExternalPrimitive(name string) bool {
	return name == "EnsureRecord" || name == "apply"
}

func boardOwnerWriteArgv(literal *ast.CompositeLit) bool {
	var words []string
	for _, element := range literal.Elts {
		word := ""
		if basic, ok := element.(*ast.BasicLit); ok && basic.Kind == token.STRING {
			word, _ = strconv.Unquote(basic.Value)
		}
		words = append(words, word)
	}
	for i := 0; i+1 < len(words); i++ {
		if words[i] == "amq" && (words[i+1] == "setup" || i+2 < len(words) && words[i+1] == "session" && words[i+2] == "create") {
			return true
		}
	}
	return false
}

func assertBoardOwnerWriterSets(t *testing.T, graph boardOwnerGraph) {
	t.Helper()
	direct := []string{"assignRetroFix", "dispatchOwnerLaunch", "ownerAnswer", "ownerCoderRemovalSpec", "runOwner", "runOwnerActionWithExec"}
	transitive := []string{"assignRetroFix", "boardCommands", "dispatchBoardCommand", "dispatchOwnerLaunch", "main", "ownerAnswer", "ownerCoderRemovalSpec", "ownerCommand", "run", "runOwner", "runOwnerAction", "runOwnerActionWithExec", "runRetro", "runRetroAssign", "runServe", "runWithIO", "submitAnswer", "submitOwnerCoderRemoval", "submitOwnerDispatch", "submitOwnerLaunch", "submitOwnerSend"}
	if graph.present["submitTeamCreate"] {
		direct = append(direct, "submitAnswer", "submitTeamCreate", "teamSaveProgress")
		transitive = append(transitive, "continueTeamCreate", "createTeamSession", "prepareTeamSetup", "runTeamLaunch", "runTeamMission", "runTeamSetup", "submitTeamCreate", "teamSaveProgress", "teamSetupArgs", "teamSetupPreflight")
	}
	if graph.present["submitOwnerModelChange"] {
		transitive = append(transitive, "ownerModelChangeSpec", "recordModelChange", "submitOwnerModelChange")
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
	seen := map[string]bool{}
	add := func(name string) {
		if !seen[name] {
			seen[name] = true
		}
	}
	if graph.commands != nil {
		ast.Inspect(graph.commands, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			name := ""
			for _, element := range literal.Elts {
				field, ok := element.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := field.Key.(*ast.Ident)
				if !ok || key.Name != "name" {
					continue
				}
				value, ok := field.Value.(*ast.BasicLit)
				if !ok {
					t.Errorf("board owner dispatch has a nonliteral command")
					return false
				}
				name, _ = strconv.Unquote(value.Value)
			}
			if name == "" {
				return true
			}
			if boardOwnerReferencesWriter(literal, graph.transitive, nil) {
				add("board " + name)
			}
			return false
		})
	}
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
			add("board " + name)
		}
		return false
	})
	if len(seen) == 0 {
		t.Fatal("no board owner dispatch found")
	}
	commands := make([]string, 0, len(seen))
	for command := range seen {
		commands = append(commands, command)
	}
	slices.Sort(commands)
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
		if name, ok := call.Fun.(*ast.Ident); ok && (name.Name == "guardBoardOwnerWrite" || name.Name == "guardBoardOwnerRoot" || name.Name == "boardOwnerWriteRefusal" || name.Name == "resolveOwnerStore" || name.Name == "resolveOwnerBoardContext") && !guard.IsValid() {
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

func boardOwnerExternalWriteCall(call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	return ok && boardOwnerExternalPrimitive(selector.Sel.Name)
}

func boardOwnerWriteCall(call *ast.CallExpr, writers map[string]bool) bool {
	if boardOwnerDirectStoreWrite(call) || boardOwnerExternalWriteCall(call) {
		return true
	}
	name, ok := call.Fun.(*ast.Ident)
	return ok && writers[name.Name]
}
