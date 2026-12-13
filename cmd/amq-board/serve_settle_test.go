package main

// Staff regression ttue item 3: the first clean serving observation must
// consume an already-buffered Serve failure instead of racing Settle with it.
// Production and this test call the same observation function.

import (
	"context"
	"errors"
	"testing"
)

func TestCleanTickDoesNotSettleAfterServeFailure(t *testing.T) {
	t.Parallel()
	for i := 0; i < 128; i++ {
		served := make(chan error, 1)
		served <- errors.New("injected completed Serve error")
		idle, stop, err := cleanServeObservation(context.Background(), served, newServeAdmissions())
		if idle || !stop || err == nil {
			t.Fatalf("iteration %d observation = idle=%v stop=%v err=%v", i, idle, stop, err)
		}
	}
}

func TestCleanTickRequiresNoAdmittedRequest(t *testing.T) {
	t.Parallel()
	served := make(chan error, 1)
	admissions := newServeAdmissions()
	admissions.gateMu.Lock()
	admissions.admitted = 1
	admissions.gateMu.Unlock()
	idle, stop, err := cleanServeObservation(context.Background(), served, admissions)
	if idle || stop || err != nil {
		t.Fatalf("admitted request observation = idle=%v stop=%v err=%v", idle, stop, err)
	}
	admissions.finishAdmission()
	idle, stop, err = cleanServeObservation(context.Background(), served, admissions)
	if !idle || stop || err != nil {
		t.Fatalf("idle observation = idle=%v stop=%v err=%v", idle, stop, err)
	}
}
