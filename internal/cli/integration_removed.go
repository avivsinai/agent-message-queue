package cli

// runIntegration refuses: the interoperability adapters were removed (bead
// agent-message-queue-32u3.3). External orchestrators emit ordinary AMQ
// messages directly with `amq send`.
func runIntegration(args []string) error {
	command := "amq integration"
	sentence := "There is no replacement command: emit ordinary AMQ messages with \"amq send\"."
	if len(args) > 0 {
		switch args[0] {
		case "symphony":
			command = "amq integration symphony"
			sentence = "There is no replacement command: remove the \"AMQ MANAGED\" block from WORKFLOW.md and emit ordinary AMQ messages with \"amq send\"."
		case "kanban":
			command = "amq integration kanban"
		}
	}
	return WithExitCode(ExitUsage, UsageError("%s was removed. %s The CLI exits with code 2.", command, sentence))
}
