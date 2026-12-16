package main

// One transition at the serve safe point. Tests drive this exact function
// against a real loopback listener and the same Controller interface that the
// production driver owns. Only the drain deadline is shortened in tests.

import (
	"context"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

type serveRefreshOutcome int

const (
	serveRefreshedNext serveRefreshOutcome = iota
	serveResumedOld
	serveHoldCandidate
	serveAborted
)

type serveRefreshInput struct {
	srv          **http.Server
	ln           net.Listener
	v6           net.Listener
	admitted     *serveAdmissions
	dec          selfupgrade.Decision
	refresh      *boardRefreshDriver
	env          []string
	argv         []string
	logf         func(string, ...any)
	drainTimeout time.Duration
	// receiveStopped observes the production planned Serve stop in-process.
	// runServe installs a closure that receives the existing buffered channel;
	// a cancelled Serve therefore cannot leave a stale result for the resume.
	receiveStopped     func()
	receiveIPv6Stopped func()
	// Production waits for asynchronous page refreshes, bounded by the same
	// action budget. Nil selects a handler-only test fixture.
	waitPageWork func(time.Duration) bool
}

// stepBoardServeRefresh captures both listeners before stopping admission. A
// drain timeout returns before Arm, then resumes on the saved descriptors;
// a returned Arm or Replace has the same resume behavior. The caller binds
// fresh result channels, re-enables keep-alives, and starts Serve again.
func stepBoardServeRefresh(in serveRefreshInput) (net.Listener, net.Listener, serveRefreshOutcome) {
	if in.ln == nil || in.srv == nil || *in.srv == nil || in.refresh == nil || in.admitted == nil {
		return in.ln, in.v6, serveHoldCandidate
	}
	listenerFile, err := listenerDup(in.ln)
	if err != nil {
		in.logf("self-refresh listener hand-over failed: %v", err)
		return in.ln, in.v6, serveHoldCandidate
	}
	var listenerIPv6File *os.File
	if in.v6 != nil {
		listenerIPv6File, err = listenerDup(in.v6)
		if err != nil {
			_ = listenerFile.Close()
			in.logf("self-refresh IPv6 listener hand-over failed: %v", err)
			return in.ln, in.v6, serveHoldCandidate
		}
	}
	// Keep CLOEXEC throughout drain and Arm. Only Controller.Replace needs
	// the cleared flag, after the bounded armed attempt has been recorded.
	// Disable future requests on idle keep-alive connections as well as new
	// connections. Only pre-admitted requests may still finish.
	oldServer := *in.srv
	deadline := time.Now().Add(in.drainTimeout)
	in.admitted.beginStopping()
	oldServer.SetKeepAlivesEnabled(false)
	_ = stopAdmission(in.ln)
	if in.v6 != nil {
		_ = stopAdmission(in.v6)
	}
	drained := in.admitted.waitAdmittedBounded(in.drainTimeout)
	if in.receiveStopped != nil {
		in.receiveStopped()
	}
	if in.v6 != nil && in.receiveIPv6Stopped != nil {
		in.receiveIPv6Stopped()
	}

	resume := func() (net.Listener, net.Listener, serveRefreshOutcome) {
		_ = setCloseOnExec(listenerFile)
		ln, wrapErr := net.FileListener(listenerFile)
		_ = listenerFile.Close() // FileListener now owns its own descriptor.
		if wrapErr != nil {
			if listenerIPv6File != nil {
				_ = listenerIPv6File.Close()
			}
			in.logf("self-refresh resume: %v", wrapErr)
			return nil, nil, serveAborted
		}
		var v6 net.Listener
		if listenerIPv6File != nil {
			_ = setCloseOnExec(listenerIPv6File)
			v6, wrapErr = net.FileListener(listenerIPv6File)
			_ = listenerIPv6File.Close()
			if wrapErr != nil {
				_ = ln.Close()
				in.logf("self-refresh IPv6 resume: %v", wrapErr)
				return nil, nil, serveAborted
			}
		}
		if drained {
			*in.srv = newRefreshHTTPServer(oldServer)
		}
		(*in.srv).SetKeepAlivesEnabled(true)
		in.admitted.resume()
		return ln, v6, serveResumedOld
	}

	if !drained {
		return resume()
	}
	// The old Serve has returned and every handler completed. Retire this
	// http.Server before any restart: connections already accepted by it
	// retain the disabled keep-alive bit even if it is toggled back on.
	// The in-flight timeout path above does not reach here and keeps its
	// server (and admitted request) alive.
	shutdownContext, cancel := context.WithTimeout(context.Background(), time.Until(deadline))
	if err := oldServer.Shutdown(shutdownContext); err != nil {
		cancel()
		return resume()
	}
	cancel()
	remaining := time.Until(deadline)
	if in.waitPageWork != nil && (remaining <= 0 || !in.waitPageWork(remaining)) {
		return resume()
	}
	// Arm while neither HTTP handlers nor background page work are live.
	if err := in.refresh.arm(in.dec); err != nil {
		in.logf("self-refresh deferred: %v", err)
		return resume()
	}
	if err := clearCloseOnExec(listenerFile); err != nil {
		in.logf("self-refresh listener hand-over failed: %v", err)
		return resume()
	}
	if listenerIPv6File != nil {
		if err := clearCloseOnExec(listenerIPv6File); err != nil {
			in.logf("self-refresh IPv6 listener hand-over failed: %v", err)
			return resume()
		}
	}
	env := withListenerFDInEnv(in.env, listenerFile, in.ln.Addr())
	if listenerIPv6File != nil {
		env = withListenerFDEnvInEnv(env, serveRefreshIPv6EnvName, listenerIPv6File, in.v6.Addr())
	}
	if err := in.refresh.replace(in.argv, env); err != nil {
		in.logf("self-refresh deferred: %v", err)
		return resume()
	}
	_ = listenerFile.Close()
	if listenerIPv6File != nil {
		_ = listenerIPv6File.Close()
	}
	return nil, nil, serveRefreshedNext
}

// newRefreshHTTPServer copies configuration only. It deliberately copies
// none of http.Server's mutexes, listener registry, or shutdown state.
func newRefreshHTTPServer(old *http.Server) *http.Server {
	return &http.Server{
		Handler: old.Handler, ErrorLog: old.ErrorLog,
		ReadTimeout: old.ReadTimeout, ReadHeaderTimeout: old.ReadHeaderTimeout,
		WriteTimeout: old.WriteTimeout, IdleTimeout: old.IdleTimeout,
		MaxHeaderBytes: old.MaxHeaderBytes, TLSConfig: old.TLSConfig,
		TLSNextProto: old.TLSNextProto, ConnState: old.ConnState,
		BaseContext: old.BaseContext, ConnContext: old.ConnContext,
		HTTP2: old.HTTP2, Protocols: old.Protocols,
	}
}
