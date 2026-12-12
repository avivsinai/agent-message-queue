package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"testing"
)

// TestOwnerInboxWritesUseEvidenceLock rejects a new production caller that
// bypasses the instruction delivery wrappers. The CLI and lifecycle exceptions
// already hold the same lock around their complete delivery operation.
// Unqualified calls inside FSQ are implementation details of those primitives.
func TestOwnerInboxWritesUseEvidenceLock(t *testing.T) {
	graph := loadImportGraph(t)
	allowed := map[string]bool{
		"internal/cli/outgoing.go:sendOutgoing":                         true,
		"internal/instruction/lifecycle.go:Apply":                       true,
		"internal/instruction/inbox_delivery.go:DeliverToInbox":         true,
		"internal/instruction/inbox_delivery.go:DeliverToInboxes":       true,
		"internal/instruction/inbox_delivery.go:DeliverToExistingInbox": true,
		"internal/instruction/inbox_delivery.go:RetryFromDLQ":           true,
	}
	seen := map[string]bool{}
	fset := token.NewFileSet()
	for _, rel := range graph.files {
		path := filepath.Join("..", "..", rel)
		parsed, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		fsqAlias := ""
		for _, spec := range parsed.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			if importPath != module+"/internal/fsq" {
				continue
			}
			fsqAlias = "fsq"
			if spec.Name != nil {
				fsqAlias = spec.Name.Name
			}
		}
		if fsqAlias == "" || fsqAlias == "_" {
			continue
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				ident, ok := sel.X.(*ast.Ident)
				if !ok || ident.Name != fsqAlias {
					return true
				}
				switch sel.Sel.Name {
				case "DeliverToInbox", "DeliverToInboxes", "DeliverToExistingInbox", "RetryFromDLQ":
				default:
					return true
				}
				key := filepath.ToSlash(rel) + ":" + fn.Name.Name
				seen[key] = true
				if !allowed[key] {
					t.Errorf("%s writes an inbox without the owner-evidence lock; use internal/instruction delivery wrappers", key)
				}
				return true
			})
		}
	}
	for key := range allowed {
		if !seen[key] {
			t.Errorf("stale owner-inbox delivery exception %s", key)
		}
	}
}
