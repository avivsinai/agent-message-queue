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
		"internal/cli/outgoing.go:sendOutgoingLocked":                   true,
		"internal/instruction/lifecycle.go:Apply":                       true,
		"internal/instruction/inbox_delivery.go:DeliverToInbox":         true,
		"internal/instruction/inbox_delivery.go:DeliverToInboxes":       true,
		"internal/instruction/inbox_delivery.go:DeliverToExistingInbox": true,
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
			if refs := ownerInboxDeliveryRefs(fn, fsqAlias); len(refs) != 0 {
				key := filepath.ToSlash(rel) + ":" + fn.Name.Name
				seen[key] = true
				if !allowed[key] {
					t.Errorf("%s writes an inbox without the owner-evidence lock; use internal/instruction delivery wrappers", key)
				}
			}
		}
	}
	for key := range allowed {
		if !seen[key] {
			t.Errorf("stale owner-inbox delivery exception %s", key)
		}
	}
}

func ownerInboxDeliveryRefs(fn *ast.FuncDecl, fsqAlias string) []string {
	var refs []string
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		sel, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		ident, ok := sel.X.(*ast.Ident)
		if !ok || ident.Name != fsqAlias {
			return true
		}
		switch sel.Sel.Name {
		case "DeliverToInbox", "DeliverToInboxes", "DeliverToExistingInbox":
			refs = append(refs, sel.Sel.Name)
		}
		return true
	})
	return refs
}

func TestOwnerInboxWritesRejectsDeliveryFunctionValue(t *testing.T) {
	parsed, err := parser.ParseFile(token.NewFileSet(), "fixture.go", `package fixture
		func promote() { followup.PromoteWithDelivery(nil, "user", now, nil, fsq.DeliverToInbox) }`, 0)
	if err != nil {
		t.Fatal(err)
	}
	fn := parsed.Decls[0].(*ast.FuncDecl)
	refs := ownerInboxDeliveryRefs(fn, "fsq")
	if len(refs) != 1 || refs[0] != "DeliverToInbox" {
		t.Fatalf("function-value delivery refs = %v, want DeliverToInbox", refs)
	}
}
