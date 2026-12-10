package main

import "io"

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

var serviceCommands = []string{"install", "status", "uninstall"}

var boardCommands = []boardCommand{
	{name: "statusline", runIO: statusline},
	{name: "retro", run: runRetro},
	{name: "models", run: runModels},
	{name: "check", run: runCheck},
	{name: "sync", run: runSync},
	{name: "serve", run: runServe},
	{name: "service", run: service},
	{name: "cancel", run: ownerCommand("cancel")},
	{name: "reopen", run: ownerCommand("reopen")},
	{name: "attach", run: ownerCommand("attach")},
	{name: "detach", run: ownerCommand("detach")},
	{name: "dismiss", run: ownerCommand("dismiss")},
	{name: "bind-claude-list", run: ownerCommand("bind-claude-list")},
	{name: "unbind-claude-list", run: ownerCommand("unbind-claude-list")},
	{name: "catalogue", run: ownerCommand("catalogue")},
}

func dispatchBoardCommand(name string, args []string, stdin io.Reader, stdout io.Writer) (int, bool) {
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
