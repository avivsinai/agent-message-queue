package cli

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func discoverOwnerProofDispatchPaths(t *testing.T, commands []CommandInfo) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	functions := map[string]*ast.FuncDecl{}
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate CLI source directory")
	}
	sourceDir := filepath.Dir(sourceFile)
	entries, err := os.ReadDir(sourceDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		match, err := build.Default.MatchFile(sourceDir, name)
		if err != nil || !match {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(sourceDir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
				functions[fn.Name.Name] = fn
			}
		}
	}
	discovered := map[string]bool{}
	if functions["Run"] == nil {
		t.Fatalf("Run is missing among %d parsed functions", len(functions))
	}
	for _, name := range ownerProofDirectDispatchCases(t, functions["Run"]) {
		if name == "-h" || name == "--help" {
			continue
		}
		discovered[name] = true
	}
	var walk func(string, []CommandInfo)
	walk = func(parent string, commands []CommandInfo) {
		for _, command := range commands {
			path := command.Name
			if parent != "" {
				path = parent + " " + path
			}
			if len(command.Children) > 0 {
				if command.Handler == nil {
					t.Fatalf("command group %q has no dispatcher", path)
				}
				name := runtime.FuncForPC(reflect.ValueOf(command.Handler).Pointer()).Name()
				name = name[strings.LastIndex(name, ".")+1:]
				if functions[name] == nil {
					t.Fatalf("command group %q names missing dispatcher %q", path, name)
				}
				for _, child := range ownerProofDirectDispatchCases(t, functions[name]) {
					if child == "-h" || child == "--help" {
						continue
					}
					discovered[path+" "+child] = true
				}
			}
			walk(path, command.Children)
		}
	}
	walk("", commands)
	return discovered
}

func ownerProofDirectDispatchCases(t *testing.T, fn *ast.FuncDecl) []string {
	t.Helper()
	if fn == nil {
		t.Fatal("missing real command dispatcher")
	}
	var paths []string
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.SwitchStmt:
			if !ownerProofArgsZero(node.Tag) {
				return true
			}
			for _, stmt := range node.Body.List {
				clause := stmt.(*ast.CaseClause)
				for _, expr := range clause.List {
					if value, ok := ownerProofStringLiteral(expr); ok {
						paths = append(paths, value)
					}
				}
			}
			return false
		case *ast.BinaryExpr:
			if node.Op.String() != "==" {
				return true
			}
			if ownerProofArgsZero(node.X) {
				if value, ok := ownerProofStringLiteral(node.Y); ok {
					paths = append(paths, value)
				}
			}
			if ownerProofArgsZero(node.Y) {
				if value, ok := ownerProofStringLiteral(node.X); ok {
					paths = append(paths, value)
				}
			}
		}
		return true
	})
	return paths
}

func ownerProofArgsZero(expr ast.Expr) bool {
	index, ok := expr.(*ast.IndexExpr)
	if !ok {
		return false
	}
	name, ok := index.X.(*ast.Ident)
	if !ok || name.Name != "args" {
		return false
	}
	literal, ok := index.Index.(*ast.BasicLit)
	return ok && literal.Kind == token.INT && literal.Value == "0"
}

func ownerProofStringLiteral(expr ast.Expr) (string, bool) {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(literal.Value)
	return value, err == nil
}
