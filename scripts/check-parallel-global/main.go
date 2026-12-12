// check-parallel-global reports test scopes that call t.Parallel() and also
// mutate process-wide state as a direct statement of the same scope. The safe
// pattern — a parent that calls t.Setenv and a subtest that only t.Parallel()
// and reads the environment — is not flagged: each t.Run closure is analyzed as
// its own scope, so a parent's setup is never merged with a child's Parallel.
//
// Resolution uses go/ast object binding (parser.ParseFile mode 0), not name
// matching. A receiver that names the log or os package counts as process-wide
// only when its identifier resolves to the package (Ident.Obj == nil); a local
// variable that shadows the package — declared in the same scope or captured
// from an enclosing one — resolves to a local object and is not flagged.
// Likewise t.Parallel and t.Setenv are recognized on the actual testing
// parameter, resolved through its object.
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

// fileInfo records which local names the standard-library log and os packages
// are imported under, so a package reference is honored only when it actually
// resolves to that import.
type fileInfo struct {
	logPkg string
	osPkg  string
}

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
				continue // dot/blank imports are not referenced by name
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

// analyzer carries per-file import state shared across scopes.
type analyzer struct {
	info   fileInfo
	path   string
	report func(string)
}

// isPackageIdent reports whether id refers to the named imported package: its
// name matches the import binding and it does not resolve to a local object
// (a shadowing variable or captured outer local). Unresolved identifiers
// (Obj == nil) at file scope are package references.
func isPackageIdent(id *ast.Ident, pkg string) bool {
	return pkg != "" && id.Name == pkg && id.Obj == nil
}

// isTestingParam reports whether id is a *testing.T/*testing.B parameter. The
// identifier must resolve to a parameter object whose declaration type is
// *testing.T or *testing.B; this recognizes the test object on any name,
// including a closure that shadows an outer variable of the same spelling.
func isTestingParam(id *ast.Ident) bool {
	if id.Obj == nil || id.Obj.Kind != ast.Var {
		return false
	}
	field, ok := id.Obj.Decl.(*ast.Field)
	if !ok {
		return false
	}
	star, ok := field.Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "testing" {
		return false
	}
	return sel.Sel.Name == "T" || sel.Sel.Name == "B"
}

// inspectScope walks one scope's statements without descending into nested
// function literals; each nested t.Run closure is analyzed separately.
func (a *analyzer) inspectScope(body *ast.BlockStmt, facts *scopeFacts) {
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
				if isTestingParam(receiver) {
					facts.parallel = true
				}
			case "Setenv":
				if isPackageIdent(receiver, a.info.osPkg) || isTestingParam(receiver) {
					facts.global = receiver.Name + ".Setenv"
				}
			case "Unsetenv":
				if isPackageIdent(receiver, a.info.osPkg) {
					facts.global = receiver.Name + ".Unsetenv"
				}
			case "SetOutput", "SetFlags":
				// Only the package-level default logger is process-wide; a
				// logger instance's method (a local object) is not.
				if isPackageIdent(receiver, a.info.logPkg) {
					facts.global = "log." + sel.Sel.Name
				}
			}
			return true
		})
	}
}

// checkScope analyzes one scope and recurses into each t.Run closure exactly
// once, so a two-level nesting with one bad inner scope reports only once.
func (a *analyzer) checkScope(name string, body *ast.BlockStmt) {
	facts := &scopeFacts{}
	a.inspectScope(body, facts)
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
			receiver, ok := sel.X.(*ast.Ident)
			if !ok || !isTestingParam(receiver) {
				return true
			}
			for _, arg := range call.Args {
				if lit, isLit := arg.(*ast.FuncLit); isLit {
					a.checkScope(name+"/subtest", lit.Body)
				}
			}
			return false // do not descend into this call's nested closures again
		})
	}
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
		a.checkScope(fn.Name.Name, fn.Body)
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
