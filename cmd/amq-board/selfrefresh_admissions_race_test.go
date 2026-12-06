package main

// bead agent-message-queue-ttue: a single serveAdmissions field is shared
// between HTTP handlers and the bounded waiter that drains them. The race
// was in the original sync.Once-driven signal-and-swap pattern: handler
// unblocking read a.notify while waitAdmittedBounded wrote it. Fixed
// by notifyMu + a rotating channel closed-and-made-only under that
// mutex (see selfrefresh_admissions.go).
//
// Lead #6: the admission counter and its notification live under one
// mutex (or the channel made in the constructor); the test runs under
// -race via the pre-push / CI hook.

import (
	"net/http"
	"testing"
	"time"
)

// TestAdmissionNotificationDoesNotRace runs the production waiter against
// a handler that holds the counter long enough to cross the bounded
// drain and asserts the wake-up happens without a data race. Run under
// -race to exercise the invariants.
func TestAdmissionNotificationDoesNotRace(t *testing.T) {
	state := newServeAdmissions()
	started, release := make(chan struct{}), make(chan struct{})
	go state.wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-release
	})).ServeHTTP(nil, nil)
	<-started
	done := make(chan bool, 1)
	go func() { done <- state.waitAdmittedBounded(time.Second) }()
	time.Sleep(20 * time.Millisecond)
	close(release)
	if !<-done {
		t.Fatal("handler completed but bounded drain timed out")
	}
}

// TestAdmissionNotificationSurvivesRepeatedDrains proves that one
// bounded waiter followed by a handler enter-and-exit cycle does not
// poison the rotation: a second waiter starts, observes the counter
// drop and receives a fresh notification, no missed close.
func TestAdmissionNotificationSurvivesRepeatedDrains(t *testing.T) {
	state := newServeAdmissions()
	for cycle := 0; cycle < 5; cycle++ {
		started := make(chan struct{})
		release := make(chan struct{})
		go state.wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			close(started)
			<-release
		})).ServeHTTP(nil, nil)
		<-started
		done := make(chan bool, 1)
		go func() { done <- state.waitAdmittedBounded(time.Second) }()
		time.Sleep(5 * time.Millisecond)
		close(release)
		if !<-done {
			t.Fatalf("cycle %d: drain did not see zero in time", cycle)
		}
	}
}
