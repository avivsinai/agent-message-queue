// check_parallel_global.go reports test functions that call t.Parallel() and
// also mutate process-wide state as a direct statement of the same function
// body. A parent that sets t.Setenv and subtests that only t.Parallel() and
// read the environment are safe; the danger is one parallel function that
// itself redirects the default logger, sets an environment variable, or
// otherwise mutates shared process state that sibling parallel tests observe.
//
// Usage: go run scripts/check_parallel_global.go [file...]
// With no arguments it walks the repository for *_test.go files. It prints one
// line per offending function and exits 1 when any are found.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
)

// globalMutators are selector names that redirect process-wide state. t.Setenv
// sets a process environment variable; log.SetOutput/SetFlags redirect the
// default logger; os.Setenv/Unsetenv mutate the process environment.
var globalMutators = map[string]bool{
	"Setenv":    true,
	"Unsetenv":  true,
	"SetOutput": true,
	"SetFlags":  true,
}

func checkFile(path string, report func(string)) error {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return err
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		var hasParallel, hasGlobal bool
		// Inspect only direct statements of the function body. Descending into
		// a nested FuncLit would conflate a parent's setup (t.Setenv) with a
		// subtest's t.Parallel, which is the safe pattern we must not flag.
		for _, stmt := range fn.Body.List {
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
				name := sel.Sel.Name
				if name == "Parallel" {
					hasParallel = true
				}
				if globalMutators[name] {
					hasGlobal = true
				}
				return true
			})
		}
		if hasParallel && hasGlobal {
			report(fmt.Sprintf("%s: %s calls t.Parallel() and mutates process-wide state; serialize it or inject the shared state", path, fn.Name.Name))
		}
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
	if len(args) == 0 {
		walkErr := filepath.Walk(".", func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(path, "_test.go") {
				return nil
			}
			_ = checkFile(path, report)
			return nil
		})
		if walkErr != nil {
			fmt.Fprintf(os.Stderr, "check_parallel_global: %v\n", walkErr)
			os.Exit(2)
		}
	} else {
		for _, path := range args {
			if err := checkFile(path, report); err != nil {
				fmt.Fprintf(os.Stderr, "check_parallel_global: %v\n", err)
				os.Exit(2)
			}
		}
	}
	if offenders > 0 {
		os.Exit(1)
	}
}
