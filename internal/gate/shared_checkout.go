package gate

import "strings"

const sharedCheckoutAction = "shared_checkout_mutation"

// NeedsSharedCheckoutFacts reports whether the command contains a Git
// operation covered by the shared-checkout rule. It uses the real classifier
// with known primary/present facts so shell wrappers and the verb table have
// exactly one implementation and no filesystem reads.
func NeedsSharedCheckoutFacts(policy Policy, facts Facts) (bool, error) {
	if !policy.Enabled || !policy.defaultsEnabled() {
		return false, nil
	}
	probe := facts
	probe.Repository.Checkout = CheckoutPrimary
	probe.Repository.Seats = SeatsPresent
	match, err := classify(policy, probe)
	if err != nil {
		return false, err
	}
	for action := range strings.SplitSeq(match.action, ",") {
		if action == sharedCheckoutAction {
			return true, nil
		}
	}
	return false, nil
}

func sharedCheckoutCommand(command gitCommand) bool {
	if !command.globalsSafe || sharedCheckoutHelp(command.args) {
		return false
	}
	switch command.name {
	case "checkout", "switch", "restore", "rebase", "pull", "merge":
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

func sharedCheckoutHelp(args []string) bool {
	return len(args) > 0 && (args[0] == "-h" || args[0] == "--help")
}

func resetSharedCheckout(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}
		// Git accepts unique long-option prefixes. Check destructive modes
		// before the safe list so --m never becomes an allow by ambiguity.
		if longOption(arg, "hard", "merge", "keep") {
			return true
		}
		if arg == "-q" || arg == "-N" || arg == "-p" || longOption(arg, "soft", "mixed", "quiet", "patch", "no-refresh") {
			continue
		}
		return true // Unknown and destructive flags fail closed.
	}
	return false
}

func cleanSharedCheckout(args []string) bool {
	dryRun, force := false, false
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if longOption(arg, "no-dry-run") {
			dryRun = false
		} else if arg == "-n" || longOption(arg, "dry-run") {
			dryRun = true
		}
		if longOption(arg, "force", "interactive") || strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.ContainsAny(arg[1:], "fi") {
			force = true
		}
	}
	return force && !dryRun
}

func symbolicRefSharedCheckout(args []string) bool {
	operands := 0
	for _, arg := range args {
		if arg == "--" {
			continue
		}
		if longOption(arg, "delete") {
			return true
		}
		if !strings.HasPrefix(arg, "-") {
			operands++
		}
	}
	return operands >= 2
}

func longOption(arg string, names ...string) bool {
	if !strings.HasPrefix(arg, "--") {
		return false
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
	if name == "" {
		return false
	}
	for _, option := range names {
		if strings.HasPrefix(option, name) {
			return true
		}
	}
	return false
}

func sharedCheckoutMatch(command gitCommand, repository Repository) (match, bool) {
	if !sharedCheckoutCommand(command) || repository.Seats == SeatsAbsent {
		return match{}, false
	}
	if repository.Checkout == CheckoutLinked && repository.Seats == SeatsPresent {
		return match{}, false
	}
	checkout, seats := repository.Checkout, repository.Seats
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
	return match{sharedCheckoutAction, "git " + command.name + " (checkout=" + string(checkout) + ", seats=" + string(seats) + ")"}, true
}
