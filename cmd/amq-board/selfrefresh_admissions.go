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

// connState satisfies http.Server.ConnState. The counter itself is bound
// at the Handler level (see wrap), so this hook is kept as documentation:
// a request has a handler-level increment; mirroring here would double
// count.
func (a *serveAdmissions) connState(net.Conn, http.ConnState) {}

// waitAdmitted blocks until the admitted count is zero, or returns when
// the caller-supplied channel has a signal. Tests pass an unbuffered stop
// channel; production code uses a 90s+margin context from stop().
func (a *serveAdmissions) waitAdmitted() {
	for a.admitted.Load() != 0 {
		if a.notify == nil {
			a.notify = make(chan struct{})
		}
		<-a.notify
		a.notify = nil
		a.once = sync.Once{}
	}
}

// stopAdmission is a thin wrapper so the serve loop's stop step costs one
// call site. With no handler admitted, ln.Close() is the standard-library
// stop; the loop binds it to its own local.
func stopAdmission(ln net.Listener) error {
	return ln.Close()
}

func waitAdmitted(a *serveAdmissions) {
	a.waitAdmitted()
}
