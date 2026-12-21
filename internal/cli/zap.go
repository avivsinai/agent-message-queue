package cli

// Front-door discovery uses the process executable and PATH directly.
const zapHelp = `Usage:
  amq zap ARGS...

Run the amq-zap companion with ARGS unchanged. The companion is resolved next
to the running amq executable first, then on PATH.

Use "amq-zap --help" for companion commands and options.`

// runZap is only the companion front door. Zap policy and queue operations
// belong to amq-zap.
func runZap(args []string) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		return writeStdoutLine(zapHelp)
	}
	path, err := findZapCompanion()
	if err != nil {
		return err
	}
	return execZapCompanion(path, args)
}

func findZapCompanion() (string, error) {
	path, found, err := findCompanion("amq-zap")
	if err != nil {
		return "", err
	}
	if !found {
		return "", ActionRequiredError("COMPANION_MISSING: amq-zap not found next to amq or on PATH; install it with amq (see INSTALL.md)")
	}
	return path, nil
}
