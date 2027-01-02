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

// reason names a failure without any text that a remote side chose. It reports
// only what the library tells: a refused WebSocket upgrade has no status here.
func reason(err error) string {
	var status client.ReservationError
	var wrongKey sec.ErrPeerIDMismatch
	var badCert *tls.CertificateVerificationError
	var noName *net.DNSError
	var notTLS tls.RecordHeaderError
	var proxy proxyError
	var alert *net.OpError
	if err == nil {
		return "ok"
	}
	if code, ok := errors.AsType[linkipc.Refusal](err); ok && code.Valid() {
		return code.Error()
	}
	for _, known := range []error{
		linkipc.ErrRevoked, linkipc.ErrNoListener, errRoute, errStopping,
		errUnconfirmed, linkipc.ErrReset,
	} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	if refused := securityRefusal(err); refused != nil {
		return refused.Error()
	}
	switch {
	case errors.Is(err, websocket.ErrBadHandshake):
		return "the WebSocket upgrade was refused (bad handshake)"
	case errors.As(err, &wrongKey):
		return "the other side has transport ID " + wrongKey.Actual.String() + ", which is not the pinned one"
	case errors.As(err, &badCert), isCertError(err):
		return "the TLS certificate is not trusted for the configured name"
	case errors.As(err, &notTLS):
		return "the server does not speak TLS"
	case errors.As(err, &alert) && alert.Op == "remote error" && alert.Err.Error() == "tls: handshake failure":
		// The inner TLS accepts every key exchange until its check, so only
		// the relay's address can answer this.
		return "the server at the relay's address refused the TLS handshake; it must offer TLS 1.3 with X25519MLKEM768"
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
	if errors.As(err, &proxy) {
		return proxy.reason()
	}
	return "connection lost"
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
