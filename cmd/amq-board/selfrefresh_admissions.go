package main

// Admission counter for the serve loop's safe point (R6). The refresh
// driver refuses to arm a refresh attempt while any HTTP handler is
// admitted. The counter is informational — it never rejects or blocks a
// request; the handler-level safe point just looks at .admitted.Load().
//
// We wrap the http.Handler instead of using http.Server.ConnState so the
// count tracks admitted handlers, not new connections: a keep-alive
// connection carrying three requests still counts once per request.
//
// Two primitives the driver expects:
//
//   - wrap: http.Handler that increments before the inner handler runs
//     and decrements after it returns.
//   - waitAdmitted: block until admitted.Load()==0. The action timeout
//     bounds the worst-case wait externally; the driver passes a context
//     if it later needs to abort.

import (
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// serveAdmissions tracks the current number of active HTTP handlers.
// notify carries a broadcast-on-zero channel. Access is governed by
// notifyMu; the channel is rotated to a fresh one immediately before
// every close, so a racing waiter always observes a non-nil, un-closed
// channel whose next signal matches the next zero-count.
type serveAdmissions struct {
	admitted atomic.Int32
	notifyMu sync.Mutex
	notify   chan struct{}
}

// newServeAdmissions pre-creates one channel so the struct is ready for
// unsynchronized handler wrapping; subsequent replacements only run under
// notifyMu.
func newServeAdmissions() *serveAdmissions {
	return &serveAdmissions{notify: make(chan struct{})}
}

// wrap returns a Handler that shades the inner one behind the counter.
func (a *serveAdmissions) wrap(inner http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.admitted.Add(1)
		defer func() {
			if a.admitted.Add(-1) == 0 {
				a.notifyMu.Lock()
				// Snapshot the current channel, close it under the mutex,
				// then install a fresh unclosed one so subsequent
				// waiters that arrive after the broadcast hear the
				// next transition instead of a stale closed channel.
				n := a.notify
				select {
				case <-n:
				default:
					close(n)
				}
				a.notify = make(chan struct{})
				a.notifyMu.Unlock()
			}
		}()
		inner.ServeHTTP(w, r)
	})
}

// waitAdmittedBounded waits up to timeout for admitted to read zero.
// Returns true iff the count is zero by the deadline. senders and readers
// of a.notify are reconciled under notifyMu to avoid the race amit7
// observed with the original sync.Once pattern.
func (a *serveAdmissions) waitAdmittedBounded(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for a.admitted.Load() != 0 && time.Now().Before(deadline) {
		a.notifyMu.Lock()
		n := a.notify
		a.notifyMu.Unlock()
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		tick := time.NewTimer(minDuration(remaining, 250*time.Millisecond))
		select {
		case <-tick.C:
		case <-n:
		}
		tick.Stop()
	}
	return a.admitted.Load() == 0
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

// stopAdmission is a thin wrapper so the serve loop's stop step costs one
// call site. With no handler admitted, ln.Close() is the standard-library
// stop; the loop binds it to its own local.
func stopAdmission(ln net.Listener) error {
	return ln.Close()
}
