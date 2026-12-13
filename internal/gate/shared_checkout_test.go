package gate

import (
	"strings"
	"testing"
)

func TestSharedCheckoutMutationRule(t *testing.T) {
	covered := []string{
		"git checkout feature", "git checkout -- internal/file.go", "git switch feature",
		"git restore internal/file.go", "git stash", "git reset --hard HEAD", "git rebase main",
		"git clean -fd", "git clean --force", "git pull", "git merge feature",
	}
	for _, command := range covered {
		t.Run(command, func(t *testing.T) {
			facts := actionFacts(command)
			facts.Repository.Checkout, facts.Repository.Seats = CheckoutPrimary, SeatsPresent
			result, err := Decide(Policy{Enabled: true}, facts)
			if err != nil || result.Decision != Ask || !strings.Contains(result.Action, sharedCheckoutAction) {
				t.Fatalf("Decide() = %+v, %v; want shared-checkout ask", result, err)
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
		{name: "ordinary clean", command: "git clean -d", checkout: CheckoutPrimary, seats: SeatsPresent},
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
