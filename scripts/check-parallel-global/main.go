// check-parallel-global reports test scopes that call t.Parallel() and also
// mutate process-wide state as a direct statement of the same scope. The safe
// pattern — a parent that calls t.Setenv and a subtest that only t.Parallel()
// and reads the environment — is not flagged: each t.Run closure is analyzed as
// its own scope, so a parent's setup is never merged with a child's Parallel.
//
// A mutation is process-wide only when its receiver is the shared process
// object: the test's own t.Setenv, os.Setenv/os.Unsetenv, or the package-level
// log.SetOutput/log.SetFlags default logger. A method on a local logger value
// (log.New().SetOutput) is not process-wide and is not flagged. Package
// references are shadow-aware: log.SetOutput counts only when log still names
// the imported standard-library package, not a local variable that shadows it.
//
// Usage: check-parallel-global [file...]
// With no arguments it walks the repository for *_test.go files, propagating
// any parse or walk error. It prints one line per offending scope and exits 1
// when any are found, 2 on an operational error.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// fileInfo carries the package names a file imports from the standard library
// that this analyzer treats as process-wide (log for the default logger, os for
// the process environment), keyed by the local name they are bound to.
type fileInfo struct {
	logPkg string // local name for log, "" if not imported
	osPkg  string // local name for os, "" if not imported
}

// imports maps import paths to their local binding so a package reference is
// only honored when it actually resolves to the standard library. A dot or
// blank import cannot be referenced by name, so it is ignored.
func imports(f *ast.File) fileInfo {
	info := fileInfo{}
	for _, spec := range f.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if path != "log" && path != "os" {
			continue
		}
		name := ""
		if spec.Name != nil {
			name = spec.Name.Name
			if name == "." || name == "_" {
				continue
			}
		} else {
			name = path[strings.LastIndex(path, "/")+1:]
		}
		if path == "log" {
			info.logPkg = name
		} else {
			info.osPkg = name
		}
	}
	return info
}

// scopeFacts accumulates the direct-statement calls of one function scope.
type scopeFacts struct {
	parallel bool
	global   string
}

// analyzer holds per-file resolution state shared across scopes.
type analyzer struct {
	info   fileInfo
	path   string
	report func(string)
}

// testingParam returns the name of the *testing.T/*testing.B parameter of a
// function or closure, so Parallel and Setenv are recognized on the actual test
// object rather than any same-spelled identifier.
func testingParam(fl *ast.FuncType) string {
	if fl.Params == nil {
		return ""
	}
	for _, field := range fl.Params.List {
		sel, ok := field.Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		selExpr, ok := sel.X.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		pkg, ok := selExpr.X.(*ast.Ident)
		if !ok || pkg.Name != "testing" {
			continue
		}
		if selExpr.Sel.Name != "T" && selExpr.Sel.Name != "B" {
			continue
		}
		for _, name := range field.Names {
			return name.Name
		}
	}
	return ""
}

// shadowed reports whether name is declared as a local variable anywhere in the
// scope's statements, so log := log.New(...) stops log meaning the package.
// Only top-level declarations and short var statements of the scope are
// considered; a parameter named like a package is handled by testingParam.
func shadowed(body *ast.BlockStmt, name string) bool {
	found := false
	for _, stmt := range body.List {
		switch s := stmt.(type) {
		case *ast.DeclStmt:
			if gd, ok := s.Decl.(*ast.GenDecl); ok {
				for _, spec := range gd.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						for _, n := range vs.Names {
							if n.Name == name {
								found = true
							}
						}
					}
				}
			}
		case *ast.AssignStmt:
			if s.Tok == token.DEFINE {
				for _, lhs := range s.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name == name {
						found = true
					}
				}
			}
		}
	}
	return found
}

// inspectScope walks one scope's statements without descending into nested
// function literals; each nested t.Run closure is analyzed separately. testParam
// is the testing parameter name for this scope.
func (a *analyzer) inspectScope(body *ast.BlockStmt, testParam string, facts *scopeFacts) {
	logPkg := a.info.logPkg
	osPkg := a.info.osPkg
	// A local variable that shadows the package name disables the package
	// interpretation for this scope.
	if logPkg != "" && shadowed(body, logPkg) {
		logPkg = ""
	}
	if osPkg != "" && shadowed(body, osPkg) {
		osPkg = ""
	}
	for _, stmt := range body.List {
		ast.Inspect(stmt, func(n ast.Node) bool {
			if _, isLit := n.(*ast.FuncLit); isLit {
				return false
			}
			call, isCall := n.(*ast.CallExpr)
			if !isCall {
				return true
			}
			sel, isSel := call.Fun.(*ast.SelectorExpr)
			if !isSel {
				return true
			}
			receiver, isIdent := sel.X.(*ast.Ident)
			if !isIdent {
				return true
			}
			switch sel.Sel.Name {
			case "Parallel":
				if testParam != "" && receiver.Name == testParam {
					facts.parallel = true
				}
			case "Setenv", "Unsetenv":
				if osPkg != "" && receiver.Name == osPkg {
					facts.global = receiver.Name + "." + sel.Sel.Name
				} else if testParam != "" && receiver.Name == testParam && sel.Sel.Name == "Setenv" {
					facts.global = receiver.Name + ".Setenv"
				}
			case "SetOutput", "SetFlags":
				// Only the package-level default logger is process-wide; a
				// logger instance's method is not.
				if logPkg != "" && receiver.Name == logPkg {
					facts.global = "log." + sel.Sel.Name
				}
			}
			return true
		})
	}
}

// checkScope analyzes one scope and recurses into each t.Run closure exactly
// once, so a two-level nesting with one bad inner scope reports only once.
func (a *analyzer) checkScope(name string, fl *ast.FuncType, body *ast.BlockStmt) {
	testParam := testingParam(fl)
	facts := &scopeFacts{}
	a.inspectScope(body, testParam, facts)
	if facts.parallel && facts.global != "" {
		a.report(fmt.Sprintf("%s: %s calls t.Parallel() and %s mutates process-wide state; serialize it or inject the shared state", a.path, name, facts.global))
	}
	// Find direct t.Run(...) calls and recurse into their closure argument once.
	for _, stmt := range body.List {
		ast.Inspect(stmt, func(n ast.Node) bool {
			if _, isLit := n.(*ast.FuncLit); isLit {
				return false // closures are entered via their t.Run call below
			}
			call, isCall := n.(*ast.CallExpr)
			if !isCall {
				return true
			}
			sel, isSel := call.Fun.(*ast.SelectorExpr)
			if !isSel || sel.Sel.Name != "Run" {
				return true
			}
			if identName(sel.X) != testParam {
				return true
			}
			for _, arg := range call.Args {
				if lit, isLit := arg.(*ast.FuncLit); isLit {
					a.checkScope(name+"/subtest", lit.Type, lit.Body)
				}
			}
			return false // do not descend into this call's nested closures again
		})
	}
}

func identName(e ast.Expr) string {
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func checkFile(path string, report func(string)) error {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return err
	}
	a := &analyzer{info: imports(f), path: path, report: report}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Recv != nil {
			continue
		}
		a.checkScope(fn.Name.Name, fn.Type, fn.Body)
	}
	return nil
}

func main() {
	args := os.Args[1:]
	offenders := 0
	report := func(line string) {
		fmt.Println(line)
		offenders++
	}
	var files []string
	if len(args) == 1 && args[0] == "-z" {
		// Read a NUL-delimited file list from stdin so paths with spaces or
		// glob characters are never split or expanded by a shell.
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintf(os.Stderr, "check-parallel-global: read stdin: %v\n", err)
			os.Exit(2)
		}
		for _, p := range strings.Split(string(data), "\x00") {
			if p != "" {
				files = append(files, p)
			}
		}
	} else {
		files = args
	}
	if len(files) == 0 && len(args) == 0 {
		walkErr := filepath.Walk(".", func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.IsDir() || !strings.HasSuffix(path, "_test.go") {
				return nil
			}
			return checkFile(path, report)
		})
		if walkErr != nil {
			fmt.Fprintf(os.Stderr, "check-parallel-global: %v\n", walkErr)
			os.Exit(2)
		}
	} else {
		for _, path := range files {
			if err := checkFile(path, report); err != nil {
				fmt.Fprintf(os.Stderr, "check-parallel-global: %v\n", err)
				os.Exit(2)
			}
		}
	}
	if offenders > 0 {
		os.Exit(1)
	}
}
