// check-parallel-global reports test scopes that call t.Parallel() and also
// mutate process-wide state as a direct statement of the same scope. The safe
// pattern — a parent that calls t.Setenv and a subtest that only t.Parallel()
// and reads the environment — is not flagged: each t.Run closure is analyzed as
// its own scope, so a parent's setup is never merged with a child's Parallel.
//
// A mutation is process-wide only when its receiver is the shared process
// object: the test's own t.Setenv, os.Setenv/os.Unsetenv, or the package-level
// log.SetOutput/log.SetFlags default logger. A method on a local logger value
// (log.New().SetOutput) is not process-wide and is not flagged.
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
	"strings"
)

// scopeFacts accumulates the direct-statement calls of one function scope.
type scopeFacts struct {
	parallel bool
	global   string
}

// inspectScope walks one scope's statements without descending into nested
// function literals; each nested t.Run closure is analyzed separately.
func inspectScope(body *ast.BlockStmt, facts *scopeFacts) {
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
				// t.Parallel() — any receiver named like a testing.T is the
				// test object; only a selector method call reaches here.
				facts.parallel = true
			case "Setenv", "Unsetenv":
				// Process environment: os.Setenv/os.Unsetenv, or the test's
				// own t.Setenv. A local helper object's Setenv is not global
				// unless it is the os package or a testing receiver.
				if receiver.Name == "os" || isTestingReceiver(receiver.Name) {
					facts.global = receiver.Name + "." + sel.Sel.Name
				}
			case "SetOutput", "SetFlags":
				// Only the package-level default logger is process-wide; a
				// logger instance's SetOutput (log.New().SetOutput) is not.
				if receiver.Name == "log" {
					facts.global = "log." + sel.Sel.Name
				}
			}
			return true
		})
	}
}

// isTestingReceiver reports whether an identifier is conventionally the
// *testing.T/*testing.B parameter (t, b). The analyzer keys on the receiver
// name, which is how Go tests spell the test object.
func isTestingReceiver(name string) bool {
	return name == "t" || name == "b"
}

// checkScope analyzes one scope (a top-level test function or a t.Run closure)
// and, when it both parallelizes and mutates process-wide state, reports it.
func checkScope(path, name string, body *ast.BlockStmt, report func(string)) {
	facts := &scopeFacts{}
	inspectScope(body, facts)
	if facts.parallel && facts.global != "" {
		report(fmt.Sprintf("%s: %s calls t.Parallel() and %s mutates process-wide state; serialize it or inject the shared state", path, name, facts.global))
	}
	// Recurse into t.Run closures as independent scopes.
	for _, stmt := range body.List {
		ast.Inspect(stmt, func(n ast.Node) bool {
			call, isCall := n.(*ast.CallExpr)
			if !isCall {
				return true
			}
			sel, isSel := call.Fun.(*ast.SelectorExpr)
			if !isSel || sel.Sel.Name != "Run" {
				return true
			}
			if !isTestingReceiver(identName(sel.X)) {
				return true
			}
			for _, arg := range call.Args {
				if lit, isLit := arg.(*ast.FuncLit); isLit {
					checkScope(path, name+"/subtest", lit.Body, report)
				}
			}
			return true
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
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Recv != nil {
			continue
		}
		checkScope(path, fn.Name.Name, fn.Body, report)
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
