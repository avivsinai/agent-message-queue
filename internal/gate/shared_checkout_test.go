package gate

import (
	"strings"
	"testing"
)

// Shared-checkout coverage: clean values, reset commits, interpreter
// separators, and the expanded Git verbs reach the same decision rule.
func TestSharedCheckoutMutationRule(t *testing.T) {
	covered := []string{
		"git checkout feature", "git checkout -- internal/file.go", "git switch feature",
		"git restore internal/file.go", "git stash", "git stash push -m -h", "git stash -m --help", "git merge -m -h feature",
		"git reset --hard HEAD", "git reset --mixed HEAD", "git reset --soft HEAD", "git rebase main", "eval git restore .",
		"git reset --har HEAD", "git reset --ha HEAD", "git reset --h HEAD", "git reset --merge", "git reset --keep", "git reset --future HEAD",
		"git clean", "git clean -fd", "git clean -id", "git clean -i", "git clean --interactive -d", "git clean --interact -d",
		"git clean --force", "git clean --fo -d", "git clean --forc",
		"git clean -n --no-dry-run -f", "git clean -n --no-d -f", "git clean -n --no-dry -f",
		"git clean -e -n", "git clean -e -n -f", "git clean --exclude -n -f",
		"git clean -f -e -n", "git clean -f --exclude -n", "git clean -f -e-n", "git clean -f --exclude=-n",
		"git clean -n --future", "git clean -n -Z",
		"git cherry-pick topic", "git revert HEAD", "git stash drop", "git stash clear",
		"git pull", "git merge feature", "git bisect start", "git symbolic-ref HEAD refs/heads/other", "git symbolic-ref -d HEAD",
		"python3 -c 'import os; os.system(\"git status\"); os.system(\"git reset --hard\")'",
		"python3 -c 'import os; os.system(\"git reset --hard\")'",
		"python3 -c 'import os; os.system(\"git fetch&&git reset --hard\")'",
		"python3 -c 'import os; os.system(\"git fetch|git reset --hard\")'",
		"python3 -c 'import os; os.system(\"/usr/bin/git reset --hard\")'",
		"perl -e 'system(\"git reset --hard\")'",
		"python3 -c 'print(\"git status & git reset --hard\")'",
		"python3 -c 'print(\"git status | git reset --hard\")'",
		"python3 -c 'print(\"git status < git reset --hard\")'",
		"python3 -c 'print(\"git status > git reset --hard\")'",
	}
	for _, command := range covered {
		t.Run(command, func(t *testing.T) {
			facts := actionFacts(command)
			facts.Checkout, facts.Seats = CheckoutPrimary, SeatsPresent
			result, err := Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Ask || !strings.Contains(result.Action, sharedCheckoutAction) {
				t.Fatalf("Decide() = %+v, %v; want shared-checkout ask", result, err)
			}
			wantCheckout := "checkout=primary"
			if strings.Contains(command, "python") || strings.Contains(command, "perl") {
				wantCheckout = "checkout=unknown"
			}
			if !strings.Contains(result.Detail, wantCheckout) || !strings.Contains(result.Detail, "seats=present") {
				t.Fatalf("decision detail hides evidence states: %q, want %s", result.Detail, wantCheckout)
			}
			if !NeedsSharedCheckoutFacts(Policy{Enabled: true}, facts) {
				t.Fatal("NeedsSharedCheckoutFacts() = false")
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
		{name: "linked worktree with unknown seats", command: "git checkout feature", checkout: CheckoutLinked, seats: SeatsUnknown, covered: true},
		{name: "no seats", command: "git checkout feature", checkout: CheckoutPrimary, seats: SeatsAbsent, covered: true},
		{name: "stash list", command: "git stash list", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "stash show", command: "git stash show", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "help", command: "git checkout --help", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "dry-run forced clean", command: "git clean -n -f", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "bundled dry-run forced clean", command: "git clean -nf", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "reverse bundled dry-run forced clean", command: "git clean -fn", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "dry-run exclude", command: "git clean -n -f -e '*.tmp'", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "dry-run prefix forced clean", command: "git clean --dry -f", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "bisect log", command: "git bisect log", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "read symbolic ref", command: "git symbolic-ref HEAD", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "uncovered command", command: "git status", checkout: CheckoutPrimary, seats: SeatsPresent},
		{name: "no-seat interpreter global log", command: "python3 -c 'print(\"git -C sub log\")'", checkout: CheckoutPrimary, seats: SeatsAbsent},
		{name: "no-seat interpreter global reset", command: "python3 -c 'print(\"git -C sub reset --hard\")'", checkout: CheckoutPrimary, seats: SeatsAbsent, covered: true},
		{name: "interpreter global stash list", command: "python3 -c 'print(\"git -C sub stash list\")'", checkout: CheckoutPrimary, seats: SeatsPresent},
	} {
		t.Run(test.name, func(t *testing.T) {
			facts := actionFacts(test.command)
			facts.Checkout, facts.Seats = test.checkout, test.seats
			result, err := Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Allow {
				t.Fatalf("Decide() = %+v, %v; want allow", result, err)
			}
			if needed := NeedsSharedCheckoutFacts(Policy{Enabled: true}, facts); needed != test.covered {
				t.Fatalf("NeedsSharedCheckoutFacts() = %t; want %t", needed, test.covered)
			}
		})
	}
}

func TestSharedCheckoutInterpreterGitContextFailsClosed(t *testing.T) {
	for _, payload := range []string{"git -C . reset --hard", "git --future reset --hard"} {
		facts := actionFacts("python3 -c 'import os; os.system(\"" + payload + "\")'")
		facts.Checkout, facts.Seats = CheckoutPrimary, SeatsPresent
		result, err := Decide(Policy{Enabled: true}, facts)
		if err != nil || result.Decision != Ask || !strings.Contains(result.Action, "unverified_git_context") {
			t.Fatalf("Decide(%q) = %+v, %v; want unverified Git context ask", payload, result, err)
		}
	}
}

// Interpreter checkout identity: an opaque payload does not establish the
// checkout, even when the outer call ran in a registered linked worktree.
func TestSharedCheckoutInterpreterCheckoutIsUnknown(t *testing.T) {
	for _, checkout := range []CheckoutKind{CheckoutPrimary, CheckoutLinked} {
		facts := actionFacts("python3 -c 'print(\"git reset --hard\")'")
		facts.Checkout, facts.Seats = checkout, SeatsPresent
		result, err := Decide(Policy{Enabled: true}, facts)
		if err != nil || result.Decision != Ask || !strings.Contains(result.Detail, "checkout=unknown") {
			t.Fatalf("interpreter checkout %q = %+v, %v; want unknown-checkout ask", checkout, result, err)
		}
	}
}

// Shared stash identity: drop and clear change the stash from every worktree.
func TestSharedCheckoutStashDropAndClearFromLinkedWorktree(t *testing.T) {
	for _, command := range []string{"git stash drop", "git stash clear"} {
		facts := actionFacts(command)
		facts.Checkout, facts.Seats = CheckoutLinked, SeatsPresent
		result, err := Decide(Policy{Enabled: true}, facts)
		if err != nil || result.Decision != Ask || result.Action != sharedCheckoutAction {
			t.Fatalf("%s in linked worktree = %+v, %v; want ask", command, result, err)
		}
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
	} {
		t.Run(test.name, func(t *testing.T) {
			facts := actionFacts("git restore .")
			facts.Checkout, facts.Seats = test.checkout, test.seats
			result, err := Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Ask || result.Action != sharedCheckoutAction {
				t.Fatalf("Decide() = %+v, %v; want closed ask", result, err)
			}
			if !strings.Contains(result.Detail, "checkout=unknown") || !strings.Contains(result.Detail, "seats=unknown") {
				t.Fatalf("unknown evidence is hidden: %q", result.Detail)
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
	if !NeedsSharedCheckoutFacts(Policy{Enabled: true}, facts) {
		t.Fatal("wrapped covered command was not detected")
	}
	if NeedsSharedCheckoutFacts(Policy{}, facts) {
		t.Fatal("disabled policy requested shared-checkout facts")
	}
}
