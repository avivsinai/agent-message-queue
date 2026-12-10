package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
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
	for _, path := range boardOwnerDispatchPaths(t, boardDir) {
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
	} {
		checkBoardOwnerGuardOrder(t, filepath.Join(boardDir, seam.file), seam.function)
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
	for path, ownerProof := range classified {
		if ownerProof && writers[path] == 0 && !strings.HasPrefix(path, "board ") {
			t.Errorf("owner-proof command %q has no writer probe", path)
		}
	}
}

func boardOwnerDispatchPaths(t *testing.T, dir string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	writers := map[string]bool{}
	var main *ast.File
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Base(path) == "main.go" {
			main = file
		}
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok && boardOwnerDirectStoreWrite(call) {
					writers[fn.Name.Name] = true
				}
				return true
			})
		}
	}
	if main == nil {
		t.Fatal("board main.go not found")
	}
	var commands []string
	ast.Inspect(main, func(node ast.Node) bool {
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
			if name, ok := call.Fun.(*ast.Ident); ok && writers[name.Name] {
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

func checkBoardOwnerGuardOrder(t *testing.T, path, function string) {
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
		if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "guardBoardOwnerWrite" && !guard.IsValid() {
			guard = call.Pos()
		}
		if !write.IsValid() && boardOwnerWriteCall(call) {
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
	receiver, ok := selector.X.(*ast.Ident)
	if !ok || receiver.Name != "store" {
		return false
	}
	switch selector.Sel.Name {
	case "Apply", "BindClaudeList", "UnbindClaudeListKey", "ReserveOwnerAction", "CommitOwnerAction", "WithAnswerSnapshot":
		return true
	}
	return false
}

func boardOwnerWriteCall(call *ast.CallExpr) bool {
	if boardOwnerDirectStoreWrite(call) {
		return true
	}
	name, ok := call.Fun.(*ast.Ident)
	if !ok {
		return false
	}
	switch name.Name {
	case "submitOwnerSend", "submitOwnerLaunch", "submitOwnerDispatch", "dispatchOwnerLaunch":
		return true
	}
	return false
}
