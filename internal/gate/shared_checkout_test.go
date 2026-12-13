package gate

import (
	"strings"
	"testing"
)

func TestSharedCheckoutTextHasLinearStepBound(t *testing.T) {
	command := strings.Repeat(" git status", 1000)
	_, _, steps := sharedCheckoutTextSteps(command)
	limit := 2*len(commandTextFields(command)) + 1
	if steps > limit {
		t.Fatalf("sharedCheckoutText used %d steps; linear limit is %d", steps, limit)
	}
}

func TestSharedCheckoutMutationRule(t *testing.T) {
	covered := []string{
		"git checkout feature", "git checkout -- internal/file.go", "git switch feature",
		"git restore internal/file.go", "git stash", "git stash push -m -h", "git stash -m --help", "git merge -m -h feature",
		"git reset --hard HEAD", "git rebase main", "eval git restore .",
		"git reset --har HEAD", "git reset --ha HEAD", "git reset --h HEAD", "git reset --merge", "git reset --keep", "git reset --future HEAD",
		"git clean", "git clean -fd", "git clean -id", "git clean -i", "git clean --interactive -d", "git clean --interact -d",
		"git clean --force", "git clean --fo -d", "git clean --forc",
		"git clean -n --no-dry-run -f", "git clean -n --no-d -f", "git clean -n --no-dry -f",
		"git clean -e -n", "git clean -e -n -f", "git clean --exclude -n -f",
		"git pull", "git merge feature", "git bisect start", "git symbolic-ref HEAD refs/heads/other", "git symbolic-ref -d HEAD",
		"python3 -c 'import os; os.system(\"git status\"); os.system(\"git reset --hard\")'",
		"python3 -c 'import os; os.system(\"git reset --hard\")'",
		"python3 -c 'import os; os.system(\"/usr/bin/git reset --hard\")'",
		"perl -e 'system(\"git reset --hard\")'",
	}
	for _, command := range covered {
		t.Run(command, func(t *testing.T) {
			facts := actionFacts(command)
			facts.Repository.Checkout, facts.Repository.Seats = CheckoutPrimary, SeatsPresent
			result, err := Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Ask || !strings.Contains(result.Action, sharedCheckoutAction) {
				t.Fatalf("Decide() = %+v, %v; want shared-checkout ask", result, err)
			}
			if !strings.Contains(result.Target, "checkout=primary") || !strings.Contains(result.Target, "seats=present") {
				t.Fatalf("decision target hides evidence states: %q", result.Target)
			}
			needed, err := NeedsSharedCheckoutFacts(Policy{Enabled: true}, facts)
			if err != nil || !needed {
				t.Fatalf("NeedsSharedCheckoutFacts() = %t, %v", needed, err)
			}
		})
	}
	for _, test := range []struct {
		name     string
		command  string
		checkout CheckoutKind
		seats    SeatPresence
		covered  bool
	}{
		{name: "linked worktree", command: "git stash", checkout: CheckoutLinked, seats: SeatsPresent, covered: true},
		{name: "no seats", command: "git checkout feature", checkout: CheckoutPrimary, seats: SeatsAbsent, covered: true},
		{name: "ordinary reset", command: "git reset --mixed HEAD", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "stash list", command: "git stash list", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "stash show", command: "git stash show", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "help", command: "git checkout --help", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "dry-run forced clean", command: "git clean -n -f", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "bundled dry-run forced clean", command: "git clean -nf", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "reverse bundled dry-run forced clean", command: "git clean -fn", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "dry-run prefix forced clean", command: "git clean --dry -f", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "bisect log", command: "git bisect log", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "read symbolic ref", command: "git symbolic-ref HEAD", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "linked interpreter", command: "python3 -c 'import os; os.system(\"git reset --hard\")'", checkout: CheckoutLinked, seats: SeatsPresent, covered: true},
		{name: "uncovered command", command: "git status", checkout: CheckoutPrimary, seats: SeatsPresent},
	} {
		t.Run(test.name, func(t *testing.T) {
			facts := actionFacts(test.command)
			facts.Repository.Checkout, facts.Repository.Seats = test.checkout, test.seats
			result, err := Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Allow {
				t.Fatalf("Decide() = %+v, %v; want allow", result, err)
			}
			needed, err := NeedsSharedCheckoutFacts(Policy{Enabled: true}, facts)
			if err != nil || needed != test.covered {
				t.Fatalf("NeedsSharedCheckoutFacts() = %t, %v; want %t", needed, err, test.covered)
			}
		})
	}
}

func TestSharedCheckoutInterpreterGitContextFailsClosed(t *testing.T) {
	facts := actionFacts("python3 -c 'import os; os.system(\"git -C . reset --hard\")'")
	facts.Repository.Checkout, facts.Repository.Seats = CheckoutPrimary, SeatsPresent
	result, err := Decide(Policy{Enabled: true}, facts)
	if err != nil || result.Decision != Ask || !strings.Contains(result.Action, "unverified_git_context") {
		t.Fatalf("Decide() = %+v, %v; want unverified Git context ask", result, err)
	}
}

func TestSharedCheckoutUnknownEvidenceFailsClosed(t *testing.T) {
	for _, test := range []struct {
		name     string
		checkout CheckoutKind
		seats    SeatPresence
	}{
		{name: "missing"},
		{name: "unknown", checkout: CheckoutUnknown, seats: SeatsUnknown},
		{name: "unrecognized", checkout: "future-checkout", seats: "future-seats"},
	} {
		t.Run(test.name, func(t *testing.T) {
			facts := actionFacts("git restore .")
			facts.Repository.Checkout, facts.Repository.Seats = test.checkout, test.seats
			result, err := Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Ask || result.Action != sharedCheckoutAction {
				t.Fatalf("Decide() = %+v, %v; want closed ask", result, err)
			}
			if !strings.Contains(result.Target, "checkout=unknown") || !strings.Contains(result.Target, "seats=unknown") {
				t.Fatalf("unknown evidence is hidden: %q", result.Target)
			}
			facts.OwnerChannel = ""
			result, err = Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Deny {
				t.Fatalf("Decide() without an owner channel = %+v, %v; want deny", result, err)
			}
		})
	}
}

func TestSharedCheckoutPredicateUsesShellWrapperAndHonorsDisabledPolicy(t *testing.T) {
	facts := actionFacts("bash -c 'git restore .'")
	needed, err := NeedsSharedCheckoutFacts(Policy{Enabled: true}, facts)
	if err != nil || !needed {
		t.Fatalf("wrapped covered command = %t, %v", needed, err)
	}
	needed, err = NeedsSharedCheckoutFacts(Policy{}, facts)
	if err != nil || needed {
		t.Fatalf("disabled policy = %t, %v; want false", needed, err)
	}
}
