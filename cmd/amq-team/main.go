// Command amq-team manages launch-backed coding teams above one AMQ base root.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/team"
)

var version = "dev"

type usageError struct{ error }

func usage(err error) error { return &usageError{err} }

type coderFlags []team.CoderSpec

func (c *coderFlags) String() string { return fmt.Sprint(*c) }
func (c *coderFlags) Set(value string) error {
	program, model, ok := strings.Cut(value, ":")
	if !ok || program == "" || model == "" {
		return errors.New("coder must be PROGRAM:MODEL")
	}
	*c = append(*c, team.CoderSpec{Program: program, Model: model})
	return nil
}

func main() { os.Exit(runWithIO(os.Args[1:], os.Stdout, os.Stderr)) }

func runWithIO(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_ = printUsage(stderr)
		return 2
	}
	var err error
	switch args[0] {
	case "new":
		err = runNew(args[1:], stdout)
	case "list":
		err = runList(args[1:], stdout, stderr)
	case "version", "--version":
		_, err = fmt.Fprintln(stdout, version)
	case "-h", "--help", "help":
		if err := printUsage(stdout); err != nil {
			return 1
		}
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "amq-team: unknown command %q\n", args[0])
		_ = printUsage(stderr)
		return 2
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "amq-team: %v\n", err)
		var usageErr *usageError
		if errors.As(err, &usageErr) {
			return 2
		}
		return 1
	}
	return 0
}

func runNew(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("amq-team new", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usage(errors.New("team name must be the first argument"))
	}
	name := args[0]
	args = args[1:]
	root := fs.String("root", "", "Existing AMQ base root")
	repo := fs.String("repo", "", "Main checkout of the team repository")
	jsonOutput := fs.Bool("json", false, "Emit JSON")
	var coders coderFlags
	fs.Var(&coders, "coder", "Coder PROGRAM:MODEL; repeat for more coders")
	if err := fs.Parse(args); err != nil {
		return usage(err)
	}
	if *root == "" || *repo == "" || fs.NArg() != 0 {
		return usage(errors.New("usage: amq-team new NAME --root BASE --repo PATH [--coder PROGRAM:MODEL ...] [--json]"))
	}
	result, err := team.Create(context.Background(), team.DefaultDependencies(), team.Spec{Name: name, Root: *root, Repo: *repo, Coders: coders})
	if err != nil {
		return err
	}
	if *jsonOutput {
		return writeJSON(stdout, result)
	}
	if err := printRecord(stdout, result.Record); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(stdout, "Layout: lead on top; coders side by side below."); err != nil {
		return err
	}
	seats := append([]team.Seat{result.Record.Lead}, result.Record.Coders...)
	for i, command := range result.Commands {
		if err := printCommand(stdout, seats[i].Handle, command.Argv, command.Cwd, command.EnvOverlay); err != nil {
			return err
		}
	}
	return nil
}

func runList(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("amq-team list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	root := fs.String("root", "", "Existing AMQ base root")
	jsonOutput := fs.Bool("json", false, "Emit JSON")
	if err := fs.Parse(args); err != nil {
		return usage(err)
	}
	if *root == "" || fs.NArg() != 0 {
		return usage(errors.New("usage: amq-team list --root BASE [--json]"))
	}
	listing, err := team.ReadAll(*root)
	if err != nil {
		return err
	}
	for _, skipped := range listing.Skipped {
		if _, err := fmt.Fprintf(stderr, "amq-team: skipped %s: %s\n", skipped.Name, skipped.Reason); err != nil {
			return err
		}
	}
	records := listing.Teams
	if *jsonOutput {
		return writeJSON(stdout, records)
	}
	if len(records) == 0 {
		_, err = fmt.Fprintln(stdout, "No teams.")
		return err
	}
	for _, record := range records {
		if err := printRecord(stdout, record); err != nil {
			return err
		}
	}
	return nil
}

func printRecord(w io.Writer, record team.Record) error {
	if _, err := fmt.Fprintf(w, "%s [%s] %s\n", record.Name, record.State, record.Repo); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "  %s lead %s %s\n", record.Lead.Handle, record.Lead.Program, record.Lead.Worktree); err != nil {
		return err
	}
	for _, coder := range record.Coders {
		if _, err := fmt.Fprintf(w, "  %s %s %s %s\n", coder.Handle, coder.Program, coder.Model, coder.Worktree); err != nil {
			return err
		}
	}
	return nil
}

func printCommand(w io.Writer, handle string, argv []string, cwd string, overlay map[string]string) error {
	parts := []string{"cd", shellQuote(cwd), "&&", "env"}
	for _, key := range slices.Sorted(maps.Keys(overlay)) {
		parts = append(parts, shellQuote(key+"="+overlay[key]))
	}
	for _, arg := range argv {
		parts = append(parts, shellQuote(arg))
	}
	_, err := fmt.Fprintf(w, "[%s] %s\n", handle, strings.Join(parts, " "))
	return err
}

func shellQuote(value string) string {
	if value != "" {
		safe := true
		for _, r := range value {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', strings.ContainsRune("@%_+=:,./-", r):
			default:
				safe = false
			}
		}
		if safe {
			return value
		}
	}
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func writeJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func printUsage(w io.Writer) error {
	_, err := fmt.Fprintln(w, "Usage: amq-team new NAME --root BASE --repo PATH [--coder PROGRAM:MODEL ...] [--json]\n       amq-team list --root BASE [--json]")
	return err
}
