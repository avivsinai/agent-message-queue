package archtest

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Every module package, including command adapters and test support, has an
// explicit home. A new subpackage needs the same placement as a new root.
var layerMembers = map[string]string{
	"bus": `
		internal/agentidentity internal/amqhome internal/config internal/exitcode internal/followup
		internal/format internal/fsq internal/jsonkeys internal/lock internal/machineid internal/ownedfile internal/presence
		internal/receipt internal/roster internal/route internal/sessionpin internal/thread`,
	"runtime": `
		internal/acp internal/acp/acpwire internal/acp/host internal/actiongate internal/backoff internal/bridge
		internal/bridge/link internal/bridge/linkipc internal/bridge/xferv3 internal/bridge/xferv3/internal/canon internal/chatwatch internal/commanddial
		internal/claudepeer internal/codexlaunch
		internal/desktopnotice internal/dialogguard internal/dirwatch internal/displayid
		internal/gate internal/gateconfig internal/gatefacts internal/gatelog
		internal/harness internal/harnessidentity internal/hookfile internal/instruction internal/keepalive/adapter internal/keepalive/amq
		internal/keepalive/app internal/keepalive/hookinstall internal/keepalive/launchd
		internal/keepalive/registry internal/keepalive/supervisor internal/launch internal/launch/adoption
		internal/loginservice internal/notificationattempt internal/passkey internal/picture internal/relay internal/relayurl internal/remote/activity
		internal/remote/agy internal/remote/amqio internal/remote/binding internal/remote/bodykey
		internal/remote/buzzdirect internal/remote/buzzevent internal/remote/buzzio
		internal/remote/buzzop internal/remote/buzzwire internal/remote/claude internal/remote/closedroot internal/remote/codex
		internal/remote/core internal/remote/dialog internal/remote/ipc internal/remote/jcs
		internal/remote/linkcontract internal/remote/linkio
		internal/remote/machineagent internal/remote/machinecred internal/remote/mailbox
		internal/remote/mailboxsetup internal/remote/mailprompt internal/remote/manifest internal/remote/mirror
		internal/remote/outbox internal/remote/pi internal/remote/protocol internal/remote/registry
		internal/remote/requests internal/remote/sender internal/remote/sharestate
		internal/remote/sessionlog internal/remote/turn internal/seatstatus internal/selfupgrade internal/semver internal/sessionguard
		internal/ownerask internal/ownerproof internal/permlearn internal/procgroup internal/push internal/terminalrelay internal/update internal/usagecache
		internal/zapfence internal/zapgate internal/zapmoved internal/zapprocess internal/zapstate internal/zaptx
		internal/zapslot internal/zapwire internal/zapworktree
		internal/wakecmd internal/wakelock internal/wakemutation internal/writerlock
		launchapi usage usage/collect usage/edge usage/taskcost`,
	"workspace": `
		internal/workspace`,
	"factory": `
		internal/board internal/board/source internal/board/usage internal/boardcontract internal/dispatch internal/inventory internal/plan internal/planstore internal/reviewaudit internal/swarm internal/team`,
	"entry": `
		cmd/amq cmd/amq-acp cmd/amq-board cmd/amq-bridge cmd/amq-chatwatch cmd/amq-door cmd/amq-keepalive cmd/amq-link cmd/amq-owner-sign
		cmd/amq-push cmd/amq-remote cmd/amq-zap internal/cli`,
	"support": `
		integrations/pi internal/archtest internal/relay/relaytest internal/remote/fake
		internal/testenv scripts/check-docs-links scripts/check-parallel-global`,
}

func checkLayer(t *testing.T, from string, allowed ...string) {
	t.Helper()
	graph := loadImportGraph(t)
	layerOf := map[string]string{}
	for layer, members := range layerMembers {
		for _, member := range strings.Fields(members) {
			path := module + "/" + member
			if previous := layerOf[path]; previous != "" {
				t.Fatalf("%s belongs to both %s and %s", member, previous, layer)
			}
			layerOf[path] = layer
		}
	}
	allowedLayer := map[string]bool{from: true}
	for _, layer := range allowed {
		allowedLayer[layer] = true
	}
	for _, pkg := range graph.packages() {
		if layerOf[pkg] == "" {
			t.Errorf("assign %s to a layer", pkg)
		}
		if layerOf[pkg] != from {
			continue
		}
		// Checking each package's production edges enforces the inward
		// direction transitively. Test fixtures may exercise outer layers.
		for _, dep := range graph.deps[pkg] {
			if !allowedLayer[layerOf[dep]] {
				t.Errorf("%s (%s) imports %s (%s)", pkg, from, dep, layerOf[dep])
			}
		}
	}
}

func TestBusImportsOnlyBus(t *testing.T)             { checkLayer(t, "bus") }
func TestRuntimeImportsOnlyInnerLayers(t *testing.T) { checkLayer(t, "runtime", "bus", "workspace") }
func TestFactoryImportsOnlyInnerLayers(t *testing.T) {
	checkLayer(t, "factory", "runtime", "bus", "workspace")
}
func TestWorkspaceImportsOnlyBus(t *testing.T) { checkLayer(t, "workspace", "bus") }

func TestPlanHasNoModuleDependencies(t *testing.T) {
	if deps := loadImportGraph(t).deps[module+"/internal/plan"]; len(deps) != 0 {
		t.Errorf("internal/plan must use only the standard library, imports %v", deps)
	}
}

func TestJSONKeysHasNoModuleDependencies(t *testing.T) {
	if deps := loadImportGraph(t).deps[module+"/internal/jsonkeys"]; len(deps) != 0 {
		t.Errorf("internal/jsonkeys must use only the standard library, imports %v", deps)
	}
}

func TestZapfenceImportsOnlyFSQAndExitcode(t *testing.T) {
	deps := slices.Clone(loadImportGraph(t).deps[module+"/internal/zapfence"])
	slices.Sort(deps)
	want := []string{module + "/internal/exitcode", module + "/internal/fsq"}
	if !slices.Equal(deps, want) {
		t.Errorf("internal/zapfence must import only %v, imports %v", want, deps)
	}
}

// TestQueueWritingMainsRegisterZapfence ensures every main package that
// reaches internal/fsq directly imports internal/zapfence and registers the
// storage write guard with an unconditional `func init() { zapfence.Register() }`
// in a non-test file compiled on every build target. Any exception must be
// listed explicitly with its reason.
func TestQueueWritingMainsRegisterZapfence(t *testing.T) {
	exceptions := map[string]string{
		module + "/cmd/amq-owner-sign": "only calls unguarded WriteFileAtomicFollowLinks for owner grant/bundle files; never writes queue slots",
	}
	graph := loadImportGraph(t)
	root := filepath.Join("..", "..")
	fsqPkg := module + "/internal/fsq"
	zapfencePkg := module + "/internal/zapfence"

	mainFiles := map[string][]string{}
	for _, path := range graph.files {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filepath.Join(root, path), nil, parser.PackageClauseOnly)
		if err != nil {
			t.Fatal(err)
		}
		if file.Name.Name != "main" {
			continue
		}
		relDir := filepath.ToSlash(filepath.Dir(path))
		pkg := module
		if relDir != "." {
			pkg = module + "/" + relDir
		}
		mainFiles[pkg] = append(mainFiles[pkg], path)
	}

	for pkg, files := range mainFiles {
		if graph.chain(pkg, fsqPkg) == nil {
			continue
		}
		if _, exempt := exceptions[pkg]; exempt {
			continue
		}
		if !slices.Contains(graph.deps[pkg], zapfencePkg) {
			t.Errorf("%s reaches internal/fsq without directly importing internal/zapfence", pkg)
			continue
		}
		registered := false
		for _, path := range files {
			if !matchesSupportedTargets(filepath.Join(root, filepath.Dir(path)), filepath.Base(path)) {
				continue
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, filepath.Join(root, path), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			names := importLocalNames(file, zapfencePkg)
			if len(names) == 0 {
				continue
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Recv != nil || fn.Name.Name != "init" || fn.Body == nil || len(fn.Body.List) != 1 {
					continue
				}
				exprStmt, ok := fn.Body.List[0].(*ast.ExprStmt)
				if !ok {
					continue
				}
				call, ok := exprStmt.X.(*ast.CallExpr)
				if !ok || len(call.Args) != 0 || call.Ellipsis.IsValid() {
					continue
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Register" {
					continue
				}
				if id, ok := sel.X.(*ast.Ident); ok && names[id.Name] {
					registered = true
				}
			}
		}
		if !registered {
			t.Errorf("%s imports internal/zapfence without unconditional func init() { zapfence.Register() } in an all-target file", pkg)
		}
	}
}

func matchesSupportedTargets(dir, name string) bool {
	for _, goos := range []string{"darwin", "linux", "windows"} {
		for _, goarch := range []string{"amd64", "arm64"} {
			ctx := build.Default
			ctx.GOOS = goos
			ctx.GOARCH = goarch
			ctx.CgoEnabled = false
			ctx.BuildTags = nil
			ok, err := ctx.MatchFile(dir, name)
			if err != nil || !ok {
				return false
			}
		}
	}
	return true
}

// Literal Git commands use os/exec or the board's argv-based runner, and
// workspace.GitCommand is reserved for internal/zapworktree. Limit the board
// to the read operations it needs to discover repository facts.
func TestGitCommandsBelongToWorkspace(t *testing.T) {
	workspacePkg := module + "/internal/workspace"
	gitRunnerAllowlist := map[string]bool{
		"internal/zapworktree": true,
	}
	root := filepath.Join("..", "..")
	for _, path := range loadImportGraph(t).files {
		pkg := filepath.ToSlash(filepath.Dir(path))
		if pkg == "internal/workspace" {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filepath.Join(root, path), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		workspaceNames := importLocalNames(file, workspacePkg)
		for _, spec := range file.Imports {
			if imp, err := strconv.Unquote(spec.Path.Value); err == nil && imp == workspacePkg && spec.Name != nil && spec.Name.Name == "." && !gitRunnerAllowlist[pkg] {
				t.Errorf("%s: dot-import of internal/workspace outside internal/zapworktree", fset.Position(spec.Pos()))
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if sel, ok := node.(*ast.SelectorExpr); ok && sel.Sel.Name == "GitCommand" {
				if id, ok := sel.X.(*ast.Ident); ok && workspaceNames[id.Name] && !gitRunnerAllowlist[pkg] {
					t.Errorf("%s: workspace.GitCommand outside internal/zapworktree", fset.Position(node.Pos()))
				}
			}
			var argv []ast.Expr
			switch n := node.(type) {
			case *ast.CallExpr:
				fn, ok := n.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch fn.Sel.Name {
				case "Command", "StartProcess", "Exec":
					argv = n.Args
				case "CommandContext":
					if len(n.Args) > 1 {
						argv = n.Args[1:]
					}
				}
			case *ast.CompositeLit:
				arr, ok := n.Type.(*ast.ArrayType)
				if !ok {
					return true
				}
				elem, ok := arr.Elt.(*ast.Ident)
				if ok && elem.Name == "string" {
					argv = n.Elts
				}
			}
			if len(argv) == 0 || literalString(argv[0]) != "git" {
				return true
			}
			if pkg == "cmd/amq-board" || pkg == "internal/board/source" {
				if len(argv) >= 3 && ((literalString(argv[1]) == "worktree" && literalString(argv[2]) == "list") ||
					(literalString(argv[1]) == "remote" && literalString(argv[2]) == "get-url")) {
					return true
				}
			}
			if pkg == "internal/board/source" && len(argv) >= 3 &&
				((literalString(argv[1]) == "rev-parse" && literalString(argv[2]) == "--is-shallow-repository") ||
					(literalString(argv[1]) == "merge-base" && literalString(argv[2]) == "--is-ancestor")) {
				return true
			}
			if pkg == "scripts/check-docs-links" && len(argv) >= 2 && literalString(argv[1]) == "ls-files" {
				return true // The standalone docs check reads tracked file names without mutating the repository.
			}
			t.Errorf("%s: Git command outside the workspace package or board read queries", fset.Position(node.Pos()))
			return true
		})
	}
}

func importLocalNames(file *ast.File, target string) map[string]bool {
	names := map[string]bool{}
	for _, spec := range file.Imports {
		imp, err := strconv.Unquote(spec.Path.Value)
		if err != nil || imp != target {
			continue
		}
		if spec.Name != nil {
			if spec.Name.Name != "_" && spec.Name.Name != "." {
				names[spec.Name.Name] = true
			}
			continue
		}
		names[filepath.Base(target)] = true
	}
	return names
}

func literalString(expr ast.Expr) string {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return ""
	}
	value, _ := strconv.Unquote(lit.Value)
	return value
}
