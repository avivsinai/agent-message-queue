package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Every module package, including command adapters and test support, has an
// explicit home. A new subpackage needs the same placement as a new root.
var layerMembers = map[string]string{
	"bus": `
		internal/agentidentity internal/amqhome internal/config internal/exitcode internal/followup
		internal/displayid internal/format internal/fsq internal/jsonkeys internal/lock internal/machineid internal/ownedfile internal/picture internal/presence
		internal/receipt internal/reviewaudit internal/roster internal/route internal/sessionpin internal/thread`,
	"runtime": `
		internal/acp internal/acp/acpwire internal/acp/host internal/actiongate internal/agyidentity internal/bridge
		internal/bridge/xferv3 internal/bridge/xferv3/internal/canon internal/chatwatch internal/claudeidentity internal/commanddial
		internal/claudepeer internal/cli/wakemutation internal/codexidentity internal/codexlaunch
		internal/desktopnotice internal/dialogguard internal/dirwatch internal/execidentity
		internal/gate internal/gateconfig internal/gatefacts internal/gatelog
		internal/harness internal/hookfile internal/instruction internal/keepalive/adapter internal/keepalive/amq
		internal/keepalive/app internal/keepalive/hookinstall internal/keepalive/launchd
		internal/keepalive/registry internal/keepalive/supervisor internal/launch
		internal/loginservice internal/notificationattempt internal/passkey internal/relay internal/remote/activity
		internal/remote/amqio internal/remote/binding internal/remote/bodykey
		internal/remote/buzzdirect internal/remote/buzzevent internal/remote/buzzio
		internal/remote/buzzop internal/remote/buzzwire internal/remote/claude internal/remote/codex
		internal/remote/core internal/remote/dialog internal/remote/ipc internal/remote/jcs
		internal/remote/linkcontract internal/remote/linkio internal/remote/loginservice
		internal/remote/machineagent internal/remote/machinecred internal/remote/mailbox
		internal/remote/mailprompt internal/remote/manifest internal/remote/mirror
		internal/remote/outbox internal/remote/pi internal/remote/protocol internal/remote/registry
		internal/remote/requests internal/remote/sender internal/remote/sharestate
		internal/remote/turn internal/seatstatus internal/selfupgrade internal/semver internal/sessionguard
		internal/ownerproof internal/permlearn internal/terminalrelay internal/update internal/usagecache internal/usageformat/codexrpc
		internal/remote/adoption internal/zapfence internal/zapgate internal/zapprocess internal/zapstate internal/zaptx
		internal/usagehold internal/usagenormalize/claude internal/usagenormalize/codex
		internal/zapslot internal/zapwire internal/zapworktree
		internal/usagetransport/command internal/wakecmd internal/wakelock internal/writerlock
		launchapi usage usage/collect usage/edge usage/taskcost`,
	"workspace": `
		internal/workspace`,
	"factory": `
		internal/board internal/board/source internal/board/usage internal/dispatch internal/swarm internal/team`,
	"entry": `
		cmd/amq cmd/amq-acp cmd/amq-board cmd/amq-bridge cmd/amq-chatwatch cmd/amq-keepalive cmd/amq-owner-sign
		cmd/amq-remote cmd/amq-zap internal/cli scripts/amq-bot-envelope-hop-probe-tool
		scripts/check-parallel-global`,
	"support": `
		integrations/pi internal/archtest internal/relay/relaytest internal/remote/fake
		internal/testenv`,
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
func TestWorkspaceImportsOnlyBus(t *testing.T)       { checkLayer(t, "workspace", "bus") }

func TestJSONKeysHasNoModuleDependencies(t *testing.T) {
	if deps := loadImportGraph(t).deps[module+"/internal/jsonkeys"]; len(deps) != 0 {
		t.Errorf("internal/jsonkeys must use only the standard library, imports %v", deps)
	}
}

func TestZapfenceImportsOnlyFSQ(t *testing.T) {
	deps := loadImportGraph(t).deps[module+"/internal/zapfence"]
	if len(deps) != 1 || deps[0] != module+"/internal/fsq" {
		t.Errorf("internal/zapfence must import only internal/fsq, imports %v", deps)
	}
}

// Literal Git commands use os/exec or the board's argv-based runner. Limit
// the board to the read operations it needs to discover repository facts.
func TestGitCommandsBelongToWorkspace(t *testing.T) {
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
		ast.Inspect(file, func(node ast.Node) bool {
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
			t.Errorf("%s: Git command outside the workspace package or board read queries", fset.Position(node.Pos()))
			return true
		})
	}
}

func literalString(expr ast.Expr) string {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return ""
	}
	value, _ := strconv.Unquote(lit.Value)
	return value
}
