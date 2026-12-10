// Command amq-zap moves dirty worktrees between directories or hosts.
//
// Z1 ships the worktree codec:
//
//	amq-zap worktree export --repo DIR [--worktree PATH ...] FILE
//	amq-zap worktree import --repo DIR [--at PATH ...] FILE
//
// The artifact is one tar file: manifest.json, bundle.pack (a Git bundle
// carrying the transaction-private refs), and the byte sidecar of every
// exported worktree. Refusals are one typed line and exit 6.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) < 2 || args[0] != "worktree" {
		zapUsage()
		return 2
	}
	rest := args[1:]
	jsonOut := false
	var filtered []string
	for _, arg := range rest {
		if arg == "--json" {
			jsonOut = true
			continue
		}
		filtered = append(filtered, arg)
	}
	rest = filtered
	switch {
	case len(rest) > 0 && rest[0] == "export":
		return zapRunExport(rest[1:], jsonOut)
	case len(rest) > 0 && rest[0] == "import":
		return zapRunImport(rest[1:], jsonOut)
	default:
		zapUsage()
		return 2
	}
}

func zapUsageText() string {
	return `usage:
  amq-zap worktree export --repo DIR [--worktree PATH ...] FILE
  amq-zap worktree import --repo DIR [--at PATH ...] FILE

Both commands accept --json. Refusals print one typed line and exit 6.`
}

func zapUsage() {
	fmt.Fprintln(os.Stderr, zapUsageText())
}

// zapListVar collects repeated flag values.
type zapListVar []string

func (l *zapListVar) String() string { return fmt.Sprint(*l) }
func (l *zapListVar) Set(v string) error {
	*l = append(*l, v)
	return nil
}

func zapRunExport(args []string, jsonOut bool) int {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	repo := fs.String("repo", "", "repository root (required)")
	var worktrees zapListVar
	fs.Var(&worktrees, "worktree", "worktree path to export (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *repo == "" || fs.NArg() != 1 {
		zapUsage()
		return 2
	}
	artifact := fs.Arg(0)
	manifest, err := workspace.ZapWorktreeExport(context.Background(), *repo, worktrees, artifact)
	if err != nil {
		return zapReportError(err)
	}
	if jsonOut {
		return zapPrintJSON(manifest)
	}
	for _, entry := range manifest.Worktrees {
		fmt.Printf("exported %s id %s (head %s)\n", entry.Path, entry.ID, shortOID(entry.HeadOID))
	}
	for _, line := range manifest.Omitted {
		fmt.Printf("omitted: %s\n", line)
	}
	fmt.Printf("artifact: %s\n", artifact)
	return 0
}

func zapRunImport(args []string, jsonOut bool) int {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	repo := fs.String("repo", "", "destination repository root (required)")
	var at, worktrees zapListVar
	fs.Var(&at, "at", "place a worktree at PATH: worktree-id=PATH (repeatable; ids print at export)")
	fs.Var(&worktrees, "worktree", "worktree id or recorded path to import (repeatable; default all)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *repo == "" || fs.NArg() != 1 {
		zapUsage()
		return 2
	}
	placements, err := zapParseAt(at)
	if err != nil {
		return zapReportError(err)
	}
	manifest, err := workspace.ZapWorktreeImport(context.Background(), *repo, fs.Arg(0), worktrees, placements)
	if err != nil {
		return zapReportError(err)
	}
	if jsonOut {
		return zapPrintJSON(manifest)
	}
	for _, entry := range manifest.Worktrees {
		fmt.Printf("imported %s (head %s)\n", entry.Path, shortOID(entry.HeadOID))
	}
	return 0
}

// zapParseAt parses --at id=PATH placements.
func zapParseAt(at []string) (map[string]string, error) {
	if len(at) == 0 {
		return nil, nil
	}
	placements := make(map[string]string, len(at))
	for _, item := range at {
		id, path, found := strings.Cut(item, "=")
		if !found || id == "" || path == "" {
			return nil, workspace.ZapUsageError("--at expects worktree-id=PATH: " + item)
		}
		placements[id] = path
	}
	return placements, nil
}

func zapPrintJSON(manifest *workspace.ZapWorktreeManifest) int {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(manifest); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func zapReportError(err error) int {
	fmt.Fprintln(os.Stderr, err)
	if workspace.ZapActionRequired(err) {
		return exitcode.ExitActionRequired
	}
	return 1
}

func shortOID(oid string) string {
	if len(oid) > 10 {
		return oid[:10]
	}
	return oid
}
