package gate

import "strings"

const sharedCheckoutAction = "shared_checkout_mutation"

// NeedsSharedCheckoutFacts reports whether the command contains a Git
// operation covered by the shared-checkout rule. Its syntax-only probe shares
// command extraction and the Git parser without filesystem reads. Malformed
// input returns false so Decide owns the denial and its audit metadata.
func NeedsSharedCheckoutFacts(policy Policy, facts Facts) bool {
	if !policy.Enabled || !policy.defaultsEnabled() {
		return false
	}
	command, ok, err := bashCommand(facts)
	if err != nil || !ok {
		// Decide owns malformed-input denial and its audit metadata.
		return false
	}
	return needsSharedCheckoutText(command, 0)
}

// needsSharedCheckoutText is a syntax-only coverage probe. It mirrors command
// extraction without running policy classification; the real decision runs
// once after checkout facts resolve.
func needsSharedCheckoutText(command string, depth int) bool {
	if depth > maxInlineNesting {
		return false
	}
	for _, words := range splitCommands(command) {
		if needsSharedCheckoutWords(words, depth) {
			return true
		}
	}
	return false
}

func needsSharedCheckoutWords(words []string, depth int) bool {
	direct := func(words []string) bool {
		part, known := commandArgs(words)
		if !known || len(part) == 0 {
			return false
		}
		part = append([]string{program(part[0])}, part[1:]...)
		if part[0] == "git" {
			command := parseGit(part)
			return command.globalsSafe && sharedCheckoutCommand(command)
		}
		switch part[0] {
		case "eval":
			return needsSharedCheckoutText(strings.Join(part[1:], " "), depth+1)
		case "sh", "bash", "dash", "zsh", "fish", "ksh", "python", "python2", "python3", "pypy", "ruby", "perl", "node", "deno", "bun", "source", ".":
			payloads, _ := inlineScripts(part)
			for _, script := range payloads {
				if needsSharedCheckoutText(script, depth+1) {
					return true
				}
				if _, ok := sharedCheckoutText(script); ok {
					return true
				}
			}
		}
		return false
	}
	for index, word := range words {
		for start := 0; start < len(word); {
			marker := strings.Index(word[start:], opaqueCommand)
			if marker < 0 {
				break
			}
			start += marker
			part := append([]string{word[start+len(opaqueCommand):]}, words[index+1:]...)
			if len(part) > 0 && strings.ContainsAny(part[0], " \t\r\n") {
				part = append(strings.Fields(part[0]), part[1:]...)
			}
			if len(part) > 0 && part[0] == "" {
				part = part[1:]
			}
			if len(part) > 0 && direct(part) {
				return true
			}
			start += len(opaqueCommand)
		}
	}
	return direct(words)
}

func sharedCheckoutCommand(command gitCommand) bool {
	return command.globalsSafe && sharedCheckoutVerb(command)
}

func sharedCheckoutVerb(command gitCommand) bool {
	if !sharedCheckoutVerbName(command.name) || sharedCheckoutHelp(command.args) {
		return false
	}
	switch command.name {
	case "checkout", "switch", "restore", "rebase", "pull", "merge", "cherry-pick", "revert":
		return true
	case "stash":
		return len(command.args) == 0 || command.args[0] != "list" && command.args[0] != "show"
	case "reset":
		return resetSharedCheckout(command.args)
	case "clean":
		return cleanSharedCheckout(command.args)
	case "bisect":
		return len(command.args) == 0 || command.args[0] != "log" && command.args[0] != "view" && command.args[0] != "visualize"
	case "symbolic-ref":
		return symbolicRefSharedCheckout(command.args)
	}
	return false
}

func sharedCheckoutVerbName(name string) bool {
	switch name {
	case "checkout", "switch", "restore", "rebase", "pull", "merge", "cherry-pick", "revert", "stash", "reset", "clean", "bisect", "symbolic-ref":
		return true
	}
	return false
}

func sharedCheckoutHelp(args []string) bool {
	return len(args) > 0 && (args[0] == "-h" || args[0] == "--help")
}

func resetSharedCheckout(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		// A reset that names a commit moves HEAD in every mode. Operands
		// after -- are pathspecs, not commits.
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			return true
		}
		// Git accepts unique long-option prefixes. Check destructive modes
		// before the safe list so --m never becomes an allow by ambiguity.
		if longOption(arg, "--hard") || longOption(arg, "--merge") || longOption(arg, "--keep") {
			return true
		}
		if arg == "-q" || arg == "-N" || arg == "-p" || longOption(arg, "--soft") || longOption(arg, "--mixed") || longOption(arg, "--quiet") || longOption(arg, "--patch") || longOption(arg, "--no-refresh") {
			continue
		}
		return true // Unknown and destructive flags fail closed.
	}
	return false
}

func cleanSharedCheckout(args []string) bool {
	options := parseCleanOptions(args)
	return options.unknown || !options.dryRun
}

func symbolicRefSharedCheckout(args []string) bool {
	operands := 0
	for _, arg := range args {
		if arg == "--" {
			continue
		}
		if arg == "-d" || longOption(arg, "--delete") {
			return true
		}
		if !strings.HasPrefix(arg, "-") {
			operands++
		}
	}
	return operands >= 2
}

func sharedCheckoutMatch(command gitCommand, facts Facts) (match, bool) {
	if !sharedCheckoutCommand(command) || facts.Seats == SeatsAbsent {
		return match{}, false
	}
	if facts.Checkout == CheckoutLinked && facts.Seats == SeatsPresent && !sharedCheckoutAnyWorktree(command) {
		return match{}, false
	}
	checkout, seats := facts.Checkout, facts.Seats
	if checkout == "" {
		checkout = CheckoutUnknown
	}
	if seats == "" {
		seats = SeatsUnknown
	}
	switch checkout {
	case CheckoutPrimary, CheckoutLinked, CheckoutUnknown:
	default:
		checkout = CheckoutUnknown
	}
	switch seats {
	case SeatsPresent, SeatsAbsent, SeatsUnknown:
	default:
		seats = SeatsUnknown
	}
	// Empty or unrecognized states fail closed. Unknown evidence never
	// becomes an allow for a covered shared-checkout mutation.
	return match{action: sharedCheckoutAction, target: "git " + command.name, detail: "checkout=" + string(checkout) + ", seats=" + string(seats)}, true
}

func sharedCheckoutAnyWorktree(command gitCommand) bool {
	return command.name == "stash" && len(command.args) > 0 && (command.args[0] == "drop" || command.args[0] == "clear")
}
