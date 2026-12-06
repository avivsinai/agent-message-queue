package main

// Admission is a stopping gate, not merely an integer sampled by the refresh
// loop. beginStopping and handler admission share the same mutex: once stop
// begins, even a connection accepted by net/http before its listener closed
// cannot enter a new handler. The ordinary keep-alive/read shutdown completes
// requests which were already admitted before the gate closed.

import (
	"net"
	"net/http"
	"sync"
	"time"
)

type serveAdmissions struct {
	gateMu   sync.Mutex
	stopping bool
	admitted int32
	notify   chan struct{}
}

func newServeAdmissions() *serveAdmissions {
	return &serveAdmissions{notify: make(chan struct{})}
}

func (a *serveAdmissions) wrap(inner http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.gateMu.Lock()
		if a.stopping {
			a.gateMu.Unlock()
			w.Header().Set("Retry-After", "1")
			http.Error(w, "board is stopping; retry the same page", http.StatusServiceUnavailable)
			return
		}
		a.admitted++
		a.gateMu.Unlock()
		defer a.finishAdmission()
		inner.ServeHTTP(w, r)
	})
}

func (a *serveAdmissions) finishAdmission() {
	a.gateMu.Lock()
	defer a.gateMu.Unlock()
	a.admitted--
	if a.admitted == 0 {
		// Rotate before waking waiters so later waiters subscribe to the next
		// zero transition, never a previously closed notification channel.
		old := a.notify
		a.notify = make(chan struct{})
		close(old)
	}
}

func (a *serveAdmissions) count() int32 {
	a.gateMu.Lock()
	defer a.gateMu.Unlock()
	return a.admitted
}

func (a *serveAdmissions) beginStopping() {
	a.gateMu.Lock()
	a.stopping = true
	a.gateMu.Unlock()
}

// waitAdmittedBounded waits only for requests that entered before stopping.
// It never starts or waits for a new request after beginStopping's gate.
func (a *serveAdmissions) waitAdmittedBounded(timeout time.Duration) bool {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		a.gateMu.Lock()
		idle, notify := a.admitted == 0, a.notify
		a.gateMu.Unlock()
		if idle {
			return true
		}
		select {
		case <-notify:
		case <-deadline.C:
			return a.count() == 0
		}
	}
}

// resume permits new requests on the running image after a returned/stale
// refresh. All admitted work is unaffected; the notification channel is fresh.
func (a *serveAdmissions) resume() {
	a.gateMu.Lock()
	a.stopping = false
	a.gateMu.Unlock()
}

func stopAdmission(ln net.Listener) error { return ln.Close() }
