package board

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// A routing omission once sent a named PR re-review to the default recipient.
// Enumerate the declarations independently so a new kind cannot silently inherit
// that default, even when its producer lives outside check.go.
func TestEveryFloorProblemHasANotificationRoute(t *testing.T) {
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	declared := 0
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.CONST {
				continue
			}
			for _, spec := range group.Specs {
				value := spec.(*ast.ValueSpec)
				for _, expr := range value.Values {
					typ := value.Type
					if call, ok := expr.(*ast.CallExpr); ok && len(call.Args) == 1 {
						typ, expr = call.Fun, call.Args[0]
					}
					if id, ok := typ.(*ast.Ident); !ok || id.Name != "ProblemKind" {
						continue
					}
					literal, ok := expr.(*ast.BasicLit)
					if !ok {
						t.Fatalf("%s: expected a ProblemKind string literal", path)
					}
					name, err := strconv.Unquote(literal.Value)
					if err != nil {
						t.Fatal(err)
					}
					declared++
					if noticeRoutes[ProblemKind(name)] == 0 {
						t.Errorf("%s: no notification route for %q", path, name)
					}
				}
			}
		}
	}
	if declared != len(noticeRoutes) {
		t.Errorf("%d declared problem kinds, %d routes", declared, len(noticeRoutes))
	}
}
