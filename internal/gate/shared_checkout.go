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
	if !command.globalsSafe {
		return false
	}
	switch command.name {
	case "checkout", "switch", "restore", "stash", "rebase", "pull", "merge":
		return true
	case "reset":
		for _, arg := range command.args {
			if arg == "--hard" {
				return true
			}
		}
	case "clean":
		for _, arg := range command.args {
			if arg == "--force" || strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg[1:], "f") {
				return true
			}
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
	// Empty or unrecognized states fail closed. Unknown evidence never
	// becomes an allow for a covered shared-checkout mutation.
	return match{sharedCheckoutAction, "git " + command.name}, true
}
