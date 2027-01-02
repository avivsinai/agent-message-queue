package main

import (
	"fmt"
	"io"
	"os"
)

// boardCommand is one live CLI verb. The sweep enumerates this exact table,
// rather than maintaining a second list that can miss a newly routed verb.
type boardCommand struct {
	name  string
	run   func([]string) int
	runIO func([]string, io.Reader, io.Writer) int
}

func ownerCommand(name string) func([]string) int {
	return func(args []string) int { return runOwner(name, args) }
}

var serviceCommands = []string{"install", "status", "restart", "uninstall"}

var boardCommands = []boardCommand{
	{name: "statusline", runIO: statusline},
	{name: "usage-snapshot", runIO: runUsageSnapshot},
	{name: "query", runIO: runBoardQuery},
	{name: "retro", run: runRetro},
	{name: "metrics", run: runMetrics},
	{name: "tasks", run: runTasks},
	{name: "models", run: runModels},
	{name: "team", runIO: runTeam},
	{name: "passkey", runIO: runPasskey},
	{name: "check", run: runCheck},
	{name: "recover", runIO: runRecover},
	{name: "sync", run: runSync},
	{name: transcriptCommand, runIO: runTranscriptChild},
	{name: "serve", run: runServe},
	{name: "open", run: runOpen},
	{name: "service", run: service},
	{name: "cancel", run: ownerCommand("cancel")},
	{name: "reopen", run: ownerCommand("reopen")},
	{name: "attach", run: ownerCommand("attach")},
	{name: "detach", run: ownerCommand("detach")},
	{name: "dismiss", run: ownerCommand("dismiss")},
	{name: "undismiss", run: ownerCommand("undismiss")},
	{name: "bind-claude-list", run: ownerCommand("bind-claude-list")},
	{name: "unbind-claude-list", run: ownerCommand("unbind-claude-list")},
	{name: "catalogue", run: ownerCommand("catalogue")},
}

var removedCommands = map[string]string{
	"suggest":           "the local-model suggestions were removed in this release. The CLI exits with code 2. There is no replacement command.",
	"suggestions":       "the local-model suggestions were removed in this release. The CLI exits with code 2. There is no replacement command.",
	"adopt-suggestion":  "the local-model suggestions were removed in this release. The CLI exits with code 2. There is no replacement command.",
	"ignore-suggestion": "the local-model suggestions were removed in this release. The CLI exits with code 2. There is no replacement command.",
	"consolidate":       "this owner writer was removed in this release. Stored historical records remain readable. The CLI exits with code 2.",
	"move-alias":        "this owner writer was removed in this release. Stored historical records remain readable. The CLI exits with code 2.",
	"adopt":             "this owner writer was removed in this release. Stored historical records remain readable. The CLI exits with code 2.",
	"move":              "move was removed in this release. Use detach on the source and attach on the destination. The CLI exits with code 2.",
	"classify":          "classify was removed in this release. The CLI exits with code 2. There is no replacement command.",
	"admit":             "admit was removed in this release. Stored admitted tasks and authoritatively assigned native task owners stay readable. The CLI exits with code 2.",
}

func dispatchBoardCommand(name string, args []string, stdin io.Reader, stdout io.Writer) (int, bool) {
	if text, removed := removedCommands[name]; removed {
		fmt.Fprintln(os.Stderr, "amq-board:", text)
		return exitUsage, true
	}
	for _, command := range boardCommands {
		if command.name == name {
			if command.runIO != nil {
				return command.runIO(args, stdin, stdout), true
			}
			return command.run(args), true
		}
	}
	return 0, false
}
