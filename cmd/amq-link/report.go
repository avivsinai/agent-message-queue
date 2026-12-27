//go:build darwin || linux

package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/core/sec"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/client"
	pbv2 "github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/pb"
	"github.com/multiformats/go-multistream"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
)

// reporter writes one line for each event the operator needs to see.
type reporter struct {
	mu  sync.Mutex
	out io.Writer
}

func newReporter(out io.Writer) *reporter { return &reporter{out: out} }

func (r *reporter) linef(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, _ = fmt.Fprintf(r.out, "%s amq-link: %s\n", time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), fmt.Sprintf(format, args...))
}

var errBusy = errors.New("too many exchanges are open")

// reason names a failure without any text that a remote side chose. It reports
// only what the library tells: a refused WebSocket upgrade has no status here.
func reason(err error) string {
	var status client.ReservationError
	var wrongKey sec.ErrPeerIDMismatch
	var badCert *tls.CertificateVerificationError
	var noName *net.DNSError
	var notTLS tls.RecordHeaderError
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, linkipc.ErrRevoked), errors.Is(err, errBusy),
		errors.Is(err, linkipc.RefusalBinding), errors.Is(err, linkipc.RefusalService),
		errors.Is(err, linkipc.ErrNoListener), errors.Is(err, errRoute), errors.Is(err, errStopping),
		errors.Is(err, errUnconfirmed), errors.Is(err, linkipc.ErrReset), errors.Is(err, linkipc.RefusalUnavailable):
		return leaf(err)
	case errors.Is(err, websocket.ErrBadHandshake):
		return "the WebSocket upgrade was refused (bad handshake)"
	case errors.As(err, &wrongKey):
		return "the other side has transport key " + wrongKey.Actual.String() + ", which is not the pinned one"
	case errors.As(err, &badCert), isCertError(err):
		return "the TLS certificate is not trusted for the configured name"
	case errors.As(err, &notTLS):
		return "the server does not speak TLS"
	case errors.As(err, &noName):
		return "the host name does not resolve"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		return "network unreachable"
	case errors.As(err, &status) && status.Status != pbv2.Status_CONNECTION_FAILED:
		return "the relay answered " + relayStatus(status.Status)
	case errors.Is(err, multistream.ErrNotSupported[protocol.ID]{}):
		return "the peer does not serve this"
	case errors.Is(err, context.DeadlineExceeded), isTimeout(err):
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	}
	for code := range pbv2.Status_name {
		if name := relayStatus(pbv2.Status(code)); strings.Contains(err.Error(), "error opening relay circuit: "+name) {
			return "the relay answered " + name
		}
	}
	// The WebSocket library returns only the phrase of a proxy's answer. The
	// phrase shown is the standard one, never the text that arrived.
	for code := 400; code < 600; code++ {
		if phrase := http.StatusText(code); phrase != "" && strings.HasSuffix(err.Error(), ": "+phrase) {
			return "the proxy answered " + phrase
		}
	}
	return "connection lost"
}

// leaf returns the text of the known local error in the chain.
func leaf(err error) string {
	for _, known := range []error{
		linkipc.ErrRevoked, errBusy, linkipc.ErrNoListener, errRoute, errStopping,
		errUnconfirmed, linkipc.ErrReset, linkipc.RefusalBinding, linkipc.RefusalService, linkipc.RefusalUnavailable,
	} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "failed"
}

func relayStatus(status pbv2.Status) string {
	if name, ok := pbv2.Status_name[int32(status)]; ok {
		return name
	}
	return fmt.Sprintf("status %d", int32(status))
}

func isCertError(err error) bool {
	var unknown x509.UnknownAuthorityError
	var name x509.HostnameError
	var invalid x509.CertificateInvalidError
	return errors.As(err, &unknown) || errors.As(err, &name) || errors.As(err, &invalid)
}

func isTimeout(err error) bool {
	timeout, ok := errors.AsType[net.Error](err)
	return ok && timeout.Timeout()
}

// short is enough of a transport key to find it in the bindings.
func short(id peer.ID) string {
	text := id.String()
	return text[:min(len(text), 16)]
}
