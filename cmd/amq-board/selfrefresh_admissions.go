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
type serveAdmissions struct {
	admitted atomic.Int32
	notify   chan struct{}
	once     sync.Once
}

// wrap returns a Handler that shades the inner one behind the counter.
func (a *serveAdmissions) wrap(inner http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.admitted.Add(1)
		defer func() {
			if a.admitted.Add(-1) == 0 && a.notify != nil {
				a.once.Do(func() { close(a.notify) })
			}
		}()
		inner.ServeHTTP(w, r)
	})
}

// waitAdmittedBounded waits up to timeout for the in-flight handler count
// to drop to zero. The timeout mirrors R6: 90s action timeout plus a
// small margin. Serving admission on existing keep-alive connections is
// addressed in the driver's http.Server config via ConnState hook rejecting
// new requests once we start stopping listener-level admission (closing
// ln). The actual drain is best-effort: handlers that exceed the bound
// are left to the running image when :1)says it keeps going.
// Returns true iff admitted reached zero within the timeout.
func (a *serveAdmissions) waitAdmittedBounded(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for a.admitted.Load() != 0 && time.Now().Before(deadline) {
		if a.notify == nil {
			a.notify = make(chan struct{})
		}
		n := a.notify
		select {
		case <-n:
		case <-time.After(minDuration(time.Until(deadline), time.Second/4)):
		}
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
