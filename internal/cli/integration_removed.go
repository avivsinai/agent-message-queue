package cli

// runIntegration refuses: the interoperability adapters were removed (bead
// agent-message-queue-32u3.3). External orchestrators emit ordinary AMQ
// messages directly with `amq send`.
func runIntegration(args []string) error {
	command := "amq integration"
	if len(args) > 0 {
		command = "amq integration " + args[0]
	}
	_ = writeStderr("%s was removed. Emit ordinary AMQ messages directly with \"amq send\". The CLI exits with code 2.\n", command)
	return WithExitCode(ExitUsage, UsageError("%s was removed", command))
}
