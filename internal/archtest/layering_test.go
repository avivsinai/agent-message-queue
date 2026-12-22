// Package archtest checks the module's package layering on the transitive
// import graph. It reads import clauses only, so it needs no build and no
// child process. Build constraints are ignored: every file counts, which is
// the safe superset for a rule that forbids an edge.
package archtest

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/avivsinai/agent-message-queue"

const (
	cliPkg          = module + "/internal/cli"
	acpPkg          = module + "/internal/acp"
	machineAgentPkg = module + "/internal/remote/machineagent"
)

// importGraph holds the module-local imports of each package. Test-file
// imports are kept apart: they count only for the package under check, never
// for the packages it reaches.
type importGraph struct {
	deps    map[string][]string
	extDeps map[string][]string
	tests   map[string][]string
	files   []string // production Go source paths relative to the module root
}

// TestOnlyAMQCommandLinksCLI keeps internal/cli a leaf of the amq binary:
// no other package may reach it directly or transitively.
func TestOnlyAMQCommandLinksCLI(t *testing.T) {
	graph := loadImportGraph(t)
	for _, pkg := range graph.packages() {
		if pkg == cliPkg || pkg == module+"/cmd/amq" {
			continue
		}
		if chain := graph.chain(pkg, cliPkg); chain != nil {
			t.Errorf("%s reaches internal/cli: %s", pkg, strings.Join(chain, " -> "))
		}
	}
}

// TestRemotePackagesDoNotLinkACP keeps the remote-control packages and
// cmd/amq-remote apart from the ACP companion: none of them reaches
// internal/acp, and internal/acp does not reach the machine agent engine.
// The match on internal/acp is exact, so leaf packages under it stay
// allowed.
func TestRemotePackagesDoNotLinkACP(t *testing.T) {
	graph := loadImportGraph(t)
	remote := module + "/internal/remote"
	for _, pkg := range graph.packages() {
		if pkg != remote && !strings.HasPrefix(pkg, remote+"/") && pkg != module+"/cmd/amq-remote" {
			continue
		}
		if chain := graph.chain(pkg, acpPkg); chain != nil {
			t.Errorf("%s reaches internal/acp: %s", pkg, strings.Join(chain, " -> "))
		}
	}
	if chain := graph.chain(acpPkg, machineAgentPkg); chain != nil {
		t.Errorf("internal/acp reaches internal/remote/machineagent: %s", strings.Join(chain, " -> "))
	}
}

// TestAMQCLIDoesNotLinkBoard keeps the core amq CLI binary and dispatch
// package free of internal/board (including internal/board/source,
// internal/board/usage, and the embedded internal/board/web UI).
func TestAMQCLIDoesNotLinkBoard(t *testing.T) {
	graph := loadImportGraph(t)
	boardPrefix := module + "/internal/board"
	for _, root := range []string{
		module + "/cmd/amq",
		cliPkg,
		module + "/internal/dispatch",
	} {
		for pkg := range graph.deps {
			if pkg != boardPrefix && !strings.HasPrefix(pkg, boardPrefix+"/") {
				continue
			}
			if chain := graph.prodChain(root, pkg); chain != nil {
				t.Errorf("%s reaches %s in production code: %s", root, pkg, strings.Join(chain, " -> "))
			}
		}
	}
}

// TestAMQCLIDoesNotImportNostrOrRelay keeps the non-relay command binaries free
// of Nostr relay and WebSocket client stacks through module packages.
func TestAMQCLIDoesNotImportNostrOrRelay(t *testing.T) {
	graph := loadImportGraph(t)
	for _, cmd := range []string{
		"cmd/amq",
		"cmd/amq-board",
		"cmd/amq-acp",
		"cmd/amq-zap",
		"cmd/amq-keepalive",
		"cmd/amq-bridge",
		"cmd/amq-chatwatch",
	} {
		cmdPkg := module + "/" + cmd
		for _, forbidden := range []string{
			module + "/internal/relay",
			"fiatjaf.com/nostr",
			"github.com/coder/websocket",
		} {
			if chain := graph.prodChainToPrefix(cmdPkg, forbidden); chain != nil {
				t.Errorf("%s reaches %s: %s", cmd, forbidden, strings.Join(chain, " -> "))
			}
		}
	}
}

func loadImportGraph(t *testing.T) importGraph {
	t.Helper()
	// go test runs in the package directory, internal/archtest.
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve the module root: %v", err)
	}
	graph := importGraph{
		deps:    map[string][]string{},
		extDeps: map[string][]string{},
		tests:   map[string][]string{},
	}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (name == "testdata" || name == "vendor" ||
				strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		parsed, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		pkg := module
		if rel != "." {
			pkg = module + "/" + filepath.ToSlash(rel)
		}
		target := graph.deps
		if strings.HasSuffix(name, "_test.go") {
			target = graph.tests
		} else {
			graph.files = append(graph.files, filepath.Join(rel, name))
		}
		if _, seen := target[pkg]; !seen {
			target[pkg] = nil
		}
		for _, spec := range parsed.Imports {
			imp, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if imp == module || strings.HasPrefix(imp, module+"/") {
				target[pkg] = append(target[pkg], imp)
			} else if !strings.HasSuffix(name, "_test.go") {
				graph.extDeps[pkg] = append(graph.extDeps[pkg], imp)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read module imports: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("module root %s has no go.mod: %v", root, err)
	}
	return graph
}

func (g importGraph) packages() []string {
	set := map[string]bool{}
	for pkg := range g.deps {
		set[pkg] = true
	}
	for pkg := range g.tests {
		set[pkg] = true
	}
	out := make([]string, 0, len(set))
	for pkg := range set {
		out = append(out, pkg)
	}
	sort.Strings(out)
	return out
}

// chain returns one import path from pkg to target, or nil when target is
// unreachable. pkg's own test files count; the test files of the packages it
// reaches do not.
func (g importGraph) chain(pkg, target string) []string {
	parent := map[string]string{pkg: ""}
	queue := []string{pkg}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		next := g.deps[cur]
		if cur == pkg {
			next = append(append([]string(nil), next...), g.tests[pkg]...)
		}
		for _, dep := range next {
			if _, seen := parent[dep]; seen {
				continue
			}
			parent[dep] = cur
			if dep == target {
				var chain []string
				for at := dep; at != ""; at = parent[at] {
					chain = append([]string{at}, chain...)
				}
				return chain
			}
			queue = append(queue, dep)
		}
	}
	return nil
}

// prodChain returns one production-only import path from pkg to target, or nil
// when target is unreachable without test-file edges.
func (g importGraph) prodChain(pkg, target string) []string {
	parent := map[string]string{pkg: ""}
	queue := []string{pkg}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, dep := range g.deps[cur] {
			if _, seen := parent[dep]; seen {
				continue
			}
			parent[dep] = cur
			if dep == target {
				var chain []string
				for at := dep; at != ""; at = parent[at] {
					chain = append([]string{at}, chain...)
				}
				return chain
			}
			queue = append(queue, dep)
		}
	}
	return nil
}

// prodChainToPrefix returns one production-only import path from pkg to a
// module-local or third-party package matching prefix (exact or subpackage).
func (g importGraph) prodChainToPrefix(pkg, prefix string) []string {
	matches := func(imp string) bool {
		return imp == prefix || strings.HasPrefix(imp, prefix+"/")
	}
	parent := map[string]string{pkg: ""}
	queue := []string{pkg}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, imp := range g.extDeps[cur] {
			if matches(imp) {
				chain := []string{imp}
				for at := cur; at != ""; at = parent[at] {
					chain = append([]string{at}, chain...)
				}
				return chain
			}
		}
		for _, dep := range g.deps[cur] {
			if _, seen := parent[dep]; seen {
				continue
			}
			parent[dep] = cur
			if matches(dep) {
				var chain []string
				for at := dep; at != ""; at = parent[at] {
					chain = append([]string{at}, chain...)
				}
				return chain
			}
			queue = append(queue, dep)
		}
	}
	return nil
}
