package zapwire

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// ServerConfig is local evidence. None of it comes from an unauthenticated
// frame. Slot reservation and tracker reachability are supplied by the CLI
// when the slot registry becomes available.
type ServerConfig struct {
	Versions         map[string]string
	Root             string
	Slot             zaptx.Slot
	History          zaptx.History
	Peer             string
	Incarnation      string
	AuthorizeHello   func(string, zaptx.Hello) error
	ProbeReservation func(zaptx.Probe) (reserved bool, err error)
	TrackerReachable func(context.Context, string) bool
	PendingTransfers func(string, string) (*zaptx.ProbeTransfers, error)
	PreflightOffer   func(zaptx.Offer) error
	Offer            func(zaptx.Offer, io.Reader) error
	Prepared         func() (zaptx.Prepared, error)
	Grant            func(zaptx.Grant) error
	Activated        func(zaptx.Activated) (zaptx.Activated, error)
	Ack              func(string) error
	Abort            func(string) error
}

// Serve exchanges frames after the authenticated peer handshake. Probe reads
// gate and journal evidence without taking control.lock or writing a record.
func Serve(ctx context.Context, conn *Conn, peer xferv3.Host, cfg ServerConfig) error {
	tx := ""
	var offerFailure error
	for {
		kind, body, err := conn.ReadRequest()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if kind == frameProbe {
			if tx != "" {
				return conn.Refuse("PROTO_MISMATCH", "probe is a one-shot read-only exchange")
			}
			more, err := serveProbe(ctx, conn, peer, body, cfg)
			if err != nil {
				return err
			}
			for more {
				kind, body, err = conn.ReadRequest()
				if err != nil {
					return err
				}
				if kind != frameProbeTransfers {
					return conn.Refuse("PROTO_MISMATCH", "expected a pending transfer page")
				}
				more, err = serveTransferPage(conn, peer, body, cfg)
				if err != nil {
					return err
				}
			}
			return nil
		}
		if tx == "" {
			if kind != frameHello {
				return conn.Refuse("NOT_AUTHORIZED", "successful hello is required before transfer frames")
			}
			var hello zaptx.Hello
			if err := decodeJSON(body, &hello); err != nil {
				return refuseOrError(conn, "PROTO_MISMATCH", "invalid hello", err)
			}
			if cfg.AuthorizeHello == nil {
				return conn.Refuse("NOT_SUPPORTED", "this amq-zap does not accept transfers yet")
			}
			if err := cfg.AuthorizeHello(peer.String(), hello); err != nil {
				code := "NOT_AUTHORIZED"
				if hello.Proto != Protocol {
					code = "PROTO_MISMATCH"
				}
				return conn.Refuse(code, "peer or transaction does not match the local slot")
			}
			if err := conn.Reply(frameHelloOK, zaptx.HelloOK{Versions: cfg.Versions}); err != nil {
				return err
			}
			tx = hello.Tx
			continue
		}
		switch kind {
		case frameHello, frameChunk, frameRefuse:
			return conn.Refuse("PROTO_MISMATCH", "invalid frame after hello")
		case frameOffer:
			var offer zaptx.Offer
			if err := decodeJSON(body, &offer); err != nil || offer.Tx != tx {
				return refuseOrError(conn, "PROTO_MISMATCH", "offer transaction does not match hello", err)
			}
			if cfg.Offer == nil {
				return conn.Refuse("NOT_SUPPORTED", "this amq-zap does not accept transfers yet")
			}
			if cfg.PreflightOffer != nil {
				if err := cfg.PreflightOffer(offer); err != nil {
					return refuseOrError(conn, "NOT_AUTHORIZED", "offer was not accepted", err)
				}
			}
			if err := conn.Reply(frameOfferOK, struct {
				Tx string `json:"tx"`
			}{Tx: tx}); err != nil {
				return err
			}
			// The receiver owns all declared bytes. A failed writer drains and
			// discards them; the next Prepared request returns the refusal.
			offerFailure = cfg.Offer(offer, &chunkReader{conn: conn})
			if offerFailure != nil || conn.artifact < len(offer.Artifacts) {
				if err := conn.DiscardOffer(); err != nil {
					return err
				}
			}
		case framePrepared, frameGrant, frameActivated, frameAck, frameAbort:
			if kind == framePrepared && offerFailure != nil {
				err := offerFailure
				return refuseOrError(conn, "OFFER_FAILED", "offered artifacts were not accepted", err)
			}
			if err := serveTransaction(conn, kind, body, tx, cfg); err != nil {
				return err
			}
		default:
			if err := conn.Refuse("PROTO_MISMATCH", fmt.Sprintf("unknown zap frame %d", kind)); err != nil {
				return err
			}
			return errors.New("PROTO_MISMATCH: unknown zap frame")
		}
	}
}

func serveProbe(ctx context.Context, conn *Conn, peer xferv3.Host, body []byte, cfg ServerConfig) (bool, error) {
	var probe zaptx.Probe
	if err := decodeJSON(body, &probe); err != nil || probe.Proto != Protocol {
		return false, refuseOrError(conn, "PROTO_MISMATCH", "expected zap protocol 1", err)
	}
	if probe.Env != cfg.Slot.Env || !validSlotLabel(probe.SrcSlot) || !validSlotLabel(cfg.Slot.Local) || probe.SrcSlot == cfg.Slot.Local {
		return false, conn.Refuse("NOT_AUTHORIZED", "probe does not match the local destination slot")
	}
	if cfg.ProbeReservation == nil || cfg.Peer == "" || peer.String() != cfg.Peer {
		return false, conn.Refuse("NOT_AUTHORIZED", "destination slot reservation is not configured")
	}
	reserved, err := cfg.ProbeReservation(probe)
	if err != nil || !reserved {
		return false, conn.Refuse("NOT_AUTHORIZED", "destination slot reservation is not configured")
	}
	g, m, err := zapgate.Status(cfg.Root)
	if err != nil || g.Env != cfg.Slot.Env || m.Incarnation != cfg.Incarnation {
		return false, conn.Refuse("SLOT_MOVED", "local slot binding is unavailable")
	}
	incarnation := cfg.Incarnation
	observation, err := zaptx.Observe(m, g)
	if err != nil {
		return false, conn.Refuse("UNSETTLED_STATE", "local transfer journal is unsettled")
	}
	answer := zaptx.ProbeOK{Versions: cfg.Versions, DstSlotReserved: reserved, DstSlotIncarnation: incarnation,
		Gate: zaptx.ProbeGate{State: g.State, Reason: g.Reason}, Epoch: observation.Epoch, Activated: observation.Activated, Surrendered: observation.Surrendered}
	if cfg.TrackerReachable != nil && cfg.TrackerReachable(ctx, probe.TrackerRemote) {
		answer.TrackerRemote = probe.TrackerRemote
	}
	if cfg.PendingTransfers != nil {
		answer.PendingTransfers, err = cfg.PendingTransfers(peer.String(), "")
		if err != nil {
			return false, conn.Refuse("UNSETTLED_STATE", "local outbound transfer state is unavailable")
		}
	}
	return answer.PendingTransfers != nil && answer.PendingTransfers.More, conn.Reply(frameProbeOK, answer)
}

func refuseOrError(conn *Conn, code, line string, err error) error {
	if refusal := conn.Refuse(code, line); refusal != nil {
		return refusal
	}
	if err == nil {
		err = errors.New(code + ": " + line)
	}
	return err
}

func serveTransaction(conn *Conn, kind byte, body []byte, tx string, cfg ServerConfig) error {
	switch kind {
	case framePrepared:
		if cfg.Prepared == nil {
			return conn.Refuse("NOT_SUPPORTED", "this amq-zap does not accept transfers yet")
		}
		if err := decodeJSON(body, &struct{}{}); err != nil {
			return conn.Refuse("PROTO_MISMATCH", "prepared has no request payload")
		}
		answer, err := cfg.Prepared()
		if err != nil || answer.Tx != tx {
			return refuseOrError(conn, "PROTO_MISMATCH", "prepared transaction does not match hello", err)
		}
		return conn.Reply(framePrepared, answer)
	case frameGrant:
		if cfg.Grant == nil {
			return conn.Refuse("NOT_SUPPORTED", "this amq-zap does not accept transfers yet")
		}
		var grant zaptx.Grant
		if err := decodeJSON(body, &grant); err != nil || grant.Tx != tx {
			return refuseOrError(conn, "PROTO_MISMATCH", "invalid grant", err)
		}
		if err := cfg.Grant(grant); err != nil {
			return err
		}
		return conn.Reply(frameAck, struct{}{})
	case frameActivated:
		if cfg.Activated == nil {
			return conn.Refuse("NOT_SUPPORTED", "this amq-zap does not accept transfers yet")
		}
		var active zaptx.Activated
		if err := decodeJSON(body, &active); err != nil || active.Tx != tx {
			return refuseOrError(conn, "PROTO_MISMATCH", "invalid activation", err)
		}
		answer, err := cfg.Activated(active)
		if err != nil || answer.Tx != tx {
			return refuseOrError(conn, "PROTO_MISMATCH", "activation transaction does not match hello", err)
		}
		return conn.Reply(frameActivated, answer)
	case frameAck, frameAbort:
		var request struct {
			Tx string `json:"tx"`
		}
		if err := decodeJSON(body, &request); err != nil || request.Tx != tx {
			return refuseOrError(conn, "PROTO_MISMATCH", "invalid transaction id", err)
		}
		if kind == frameAck {
			if cfg.Ack == nil {
				return conn.Refuse("NOT_SUPPORTED", "this amq-zap does not accept transfers yet")
			}
			if err := cfg.Ack(request.Tx); err != nil {
				return err
			}
		} else {
			if cfg.Abort == nil {
				return conn.Refuse("NOT_SUPPORTED", "this amq-zap does not accept transfers yet")
			}
			if err := cfg.Abort(request.Tx); err != nil {
				return err
			}
		}
		return conn.Reply(frameAck, struct{}{})
	}
	return errors.New("PROTO_MISMATCH: invalid transaction frame")
}

type chunkReader struct {
	conn *Conn
	data []byte
}

func (r *chunkReader) Read(p []byte) (int, error) {
	for len(r.data) == 0 {
		if r.conn.artifact >= len(r.conn.offer.Artifacts) {
			return 0, io.EOF
		}
		_, data, err := r.conn.NextChunk()
		if err != nil {
			return 0, err
		}
		r.data = data
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func LocalVersions(amqVersion string) map[string]string {
	return map[string]string{"amq": strings.TrimSpace(amqVersion), "zap_proto": "1", "root_schema": zapstate.Schema}
}

func validSlotLabel(value string) bool {
	return value != "" && len(value) <= 255 && utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n")
}

func serveTransferPage(conn *Conn, peer xferv3.Host, body []byte, cfg ServerConfig) (bool, error) {
	if cfg.PendingTransfers == nil {
		return false, conn.Refuse("NOT_SUPPORTED", "this amq-zap does not report pending transfers")
	}
	var page zaptx.ProbeTransferPage
	if err := decodeJSON(body, &page); err != nil || page.After == "" {
		return false, refuseOrError(conn, "PROTO_MISMATCH", "invalid pending transfer page", err)
	}
	answer, err := cfg.PendingTransfers(peer.String(), page.After)
	if err != nil {
		return false, conn.Refuse("UNSETTLED_STATE", "local outbound transfer state is unavailable")
	}
	return answer.More, conn.Reply(frameProbeOK, answer)
}
