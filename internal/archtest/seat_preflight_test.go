package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

func takesSeatRemoveRequest(function *ast.FuncDecl) bool {
	for _, field := range function.Type.Params.List {
		var ident *ast.Ident
		switch value := field.Type.(type) {
		case *ast.Ident:
			ident = value
		case *ast.StarExpr:
			ident, _ = value.X.(*ast.Ident)
		}
		if ident != nil && ident.Name == "SeatRemoveRequest" {
			return true
		}
	}
	return false
}

func TestSeatMutationLeasesRunPreflight(t *testing.T) {
	files := []string{
		"seat_ghostty.go",
		"seat_rex.go",
		"seat_replace.go",
		"seat_replace_pathb.go",
		"seat_cmux.go",
		"ghostty_recover_seat.go",
		"tmux_recover_seat.go",
		"rex_recover_seat.go",
	}
	for _, name := range files {
		path := filepath.Join("..", "..", "internal", "launch", name)
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil || takesSeatRemoveRequest(function) {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				ident, ok := call.Fun.(*ast.Ident)
				if ok && ident.Name == "AcquireLease" {
					t.Errorf("%s: replacement/recovery must use acquireLeaseWithPreflight", fset.Position(call.Pos()))
				}
				return true
			})
		}
	}
}
