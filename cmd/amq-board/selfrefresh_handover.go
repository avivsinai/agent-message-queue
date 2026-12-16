package main

// Platform-agnostic helpers for listener descriptor hand-over (R6).
//
// The inheritance file carries the FD number as an ASCII integer plus the
// address it must be bound to on the other side; see selfrefresh_serve.go
// for the env var name and the adoption checks. This file provides the
// platform shim the handler-level loop needs: duplicate the bound listener
// as an *os.File the next image can pick up via os.NewFile, and the env
// entries that name it.
//
// net.Listener implementations differ. (*net.TCPListener).File is supported
// on Darwin and Linux — the same set of platforms where syscall.Exec
// preserves the descriptor passed. Other platforms without (*net.TCPListener)
// return a typed refusal; the driver then logs one line and continues on
// the running image, matching the R1 stop-and-fail-closed semantics.

import (
	"errors"
	"net"
	"os"
)

// listenerDup returns a duplicate handle of the TCP listener in *os.File form.
// The returned File is a fresh descriptor the EXEC call preserves past the
// process boundary; the caller must arrange for it to land at a stable FD
// (net.ListenFile on the next side re-wraps by the numeric FD). The default
// export uses the platform listener File helper; see
// selfrefresh_handover_<platform>.go for the actual wrap.
func listenerDup(ln net.Listener) (*os.File, error) {
	tcp, ok := ln.(*net.TCPListener)
	if !ok {
		return nil, errors.New("self-refresh: listener is not TCP")
	}
	return tcp.File()
}

// listenerFDEnvEntry formats KEY=fd:addr for the inherited env. split(": ")
// mirrors what inheritServeListener's fmt.Sscanf parses.
func listenerFDEnvEntryFor(name string, f *os.File, addr net.Addr) string {
	return name + "=" + fdString(f) + " " + addr.String()
}

// fdString returns the decimal file-descriptor number of f.
func fdString(f *os.File) string {
	return itoa(int(f.Fd()))
}

// itoa avoids a strconv import for the small int-only case and matches the
// formatting the rest of the codebase uses for pid/descriptor values.
func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var buf [20]byte
	p := len(buf)
	for i > 0 {
		p--
		buf[p] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		p--
		buf[p] = '-'
	}
	return string(buf[p:])
}

// withListenerFDInEnv augments env with the hand-over entry if f is non-nil;
// an existing entry (a prior failed refresh) is replaced so only the latest
// listener is named.
func withListenerFDInEnv(env []string, f *os.File, addr net.Addr) []string {
	return withListenerFDEnvInEnv(env, serveRefreshEnvName, f, addr)
}

func withListenerFDEnvInEnv(env []string, name string, f *os.File, addr net.Addr) []string {
	entry := listenerFDEnvEntryFor(name, f, addr)
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if lookupEnv([]string{kv}, name) != "" {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, entry)
	return out
}
