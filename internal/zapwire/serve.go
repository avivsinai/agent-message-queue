package zapwire

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"time"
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
	Unbound        bool // Refuse-only endpoint for a pinned probe without a root binding.
	Versions       map[string]string
	Root           string
	Slot           zaptx.Slot
	History        zaptx.History
	Peer           string
	Incarnation    string
	AuthorizeHello func(string, zaptx.Hello) error
	// LockPull serializes source authorization and transfer for one slot.
	LockPull func() (func(), error)
	// AuthorizePull validates the pinned peer, environment, expected
	// destination slot against the last grant, local source binding and
	// versions before any mutation. It returns the Hello this host sends
	// as the source of the return transfer, or an error to refuse.
	AuthorizePull func(string, zaptx.Pull) (zaptx.Hello, error)
	// SourceServe runs the source transaction on the reversed connection
	// after the destination answered hello_ok with matching versions.
	// Both AuthorizePull and SourceServe are required to accept a pull.
	SourceServe      func(context.Context, *Conn, zaptx.Hello) error
	ProbeReservation func(zaptx.Probe) (reserved bool, err error)
	TrackerReachable func(context.Context, string) error
	PendingTransfers func(string) ([]xferv3.PendingMetadata, error)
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
// Its state machine is start -> probe admitted -> pages -> end; refusal -> end.
// After ProbeOK only the advertised page sequence or EOF is accepted.
// A successful pull runs SourceServe inline on the reversed connection.
func Serve(ctx context.Context, conn *Conn, peer xferv3.Host, cfg ServerConfig) error {
	return serve(ctx, conn, peer, cfg, "")
}

// ReceivePull accepts the source hello and handles the reversed transfer on
// the original pipe. EOF before the final acknowledgement is not success.
func (conn *Conn) ReceivePull(ctx context.Context, peer xferv3.Host, cfg ServerConfig, h zaptx.Hello) error {
	if cfg.AuthorizeHello == nil || h.Tx == "" || h.Role != zaptx.Source || peer.String() != cfg.Peer || !maps.Equal(h.Versions, cfg.Versions) {
		return refuseOrError(conn, "NOT_AUTHORIZED", "invalid pull hello", zaptx.ErrUnauthorized)
	}
	if err := cfg.AuthorizeHello(peer.String(), h); err != nil {
		if errors.Is(err, zaptx.ErrSuperseded) {
			return refuseOrError(conn, "SUPERSEDED", "the owning incarnation was retired", err)
		}
		return refuseOrError(conn, "NOT_AUTHORIZED", "pull hello does not match the destination", err)
	}
	if err := conn.Reply(frameHelloOK, zaptx.HelloOK{Versions: cfg.Versions}); err != nil {
		return err
	}
	return serve(ctx, conn, peer, cfg, h.Tx)
}

func serve(ctx context.Context, conn *Conn, peer xferv3.Host, cfg ServerConfig, tx string) error {
	reversed := tx != ""
	// After refusing a reversed transfer, allow one abort on the same
	// authenticated pipe. A successful abort does not undo the refusal.
	refusePreparation := func(code, line string, cause error) error {
		if !reversed {
			return refuseOrError(conn, code, line, cause)
		}
		if cause == nil {
			cause = errors.New(code + ": " + line)
		}
		if err := conn.Refuse(code, line); err != nil {
			return errors.Join(cause, err)
		}
		kind, body, err := conn.recv()
		if err != nil {
			return errors.Join(cause, err)
		}
		if kind != frameAbort {
			return errors.Join(cause, refuseOrError(conn, "PROTO_MISMATCH", "only abort may follow a refused pull", nil))
		}
		if err := serveTransaction(conn, kind, body, tx, cfg); err != nil {
			return errors.Join(cause, err)
		}
		return errors.Join(cause, conn.waitPullAbort(tx))
	}
	var offerFailure error
	probeDone := false
	var pending []xferv3.PendingMetadata
	offset := 0
	lastID := ""
	for {
		kind, body, err := conn.ReadRequest()
		if errors.Is(err, io.EOF) && !reversed {
			return nil
		}
		if err != nil {
			return err
		}
		if cfg.Unbound && kind != frameProbe {
			return conn.Refuse("NOT_AUTHORIZED", "no destination binding")
		}
		if kind == frameProbe {
			if tx != "" || probeDone {
				return conn.Refuse("PROTO_MISMATCH", "probe is a one-shot read-only exchange")
			}
			admitted, err := serveProbe(ctx, conn, peer, body, cfg)
			if err != nil || !admitted {
				return err
			}
			probeDone = true
			continue
		}
		if probeDone && kind != frameProbeTransfers {
			return conn.Refuse("PROTO_MISMATCH", "probe accepts only pending transfer pages")
		}
		if kind == frameProbeTransfers {
			if tx != "" || !probeDone || cfg.PendingTransfers == nil {
				return conn.Refuse("NOT_SUPPORTED", "this amq-zap does not report pending transfers")
			}
			if pending == nil {
				var err error
				pending, err = cfg.PendingTransfers(peer.String())
				if err != nil {
					return conn.Refuse("UNSETTLED_STATE", "local outbound transfer state is unavailable")
				}
			}
			more, err := serveTransferPage(conn, body, pending, &offset, &lastID)
			if err != nil {
				return err
			}
			if !more {
				return nil
			}
			continue
		}
		if kind == framePull {
			if tx != "" {
				return conn.Refuse("PROTO_MISMATCH", "pull is a first-request role reversal")
			}
			return servePull(ctx, conn, peer, body, cfg)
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
				if errors.Is(err, zaptx.ErrSuperseded) {
					code = "SUPERSEDED"
				}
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
					return refusePreparation("NOT_AUTHORIZED", "offer was not accepted", err)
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
		case framePrepared:
			if offerFailure != nil {
				code, line := preparationRefusal(offerFailure, "OFFER_FAILED", "offered artifacts were not accepted")
				return refusePreparation(code, line, offerFailure)
			}
			if cfg.Prepared == nil {
				if reversed {
					return refusePreparation("NOT_SUPPORTED", "this amq-zap does not accept transfers yet", nil)
				}
				if err := conn.Refuse("NOT_SUPPORTED", "this amq-zap does not accept transfers yet"); err != nil {
					return err
				}
				continue
			}
			if err := decodeJSON(body, &struct{}{}); err != nil {
				if reversed {
					return refusePreparation("PROTO_MISMATCH", "prepared has no request payload", err)
				}
				if err := conn.Refuse("PROTO_MISMATCH", "prepared has no request payload"); err != nil {
					return err
				}
				continue
			}
			answer, err := cfg.Prepared()
			if err != nil {
				code, line := preparationRefusal(err, "PREPARE_FAILED", "the receiver could not prepare the transfer")
				return refusePreparation(code, line, err)
			}
			if answer.Tx != tx {
				return refusePreparation("PROTO_MISMATCH", "prepared transaction does not match hello", nil)
			}
			if err := conn.Reply(framePrepared, answer); err != nil {
				return err
			}
		case frameGrant, frameActivated, frameAck, frameAbort:
			if err := serveTransaction(conn, kind, body, tx, cfg); err != nil {
				return err
			}
			if reversed && kind == frameAbort {
				return conn.waitPullAbort(tx)
			}
			if reversed && kind == frameAck {
				return nil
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
	if cfg.ProbeReservation == nil || cfg.Peer == "" || peer.String() != cfg.Peer || !validSlotLabel(probe.SrcSlot) {
		return false, conn.Refuse("NOT_AUTHORIZED", "destination slot reservation is not configured")
	}
	if !cfg.Unbound && (probe.Env != cfg.Slot.Env || !validSlotLabel(cfg.Slot.Local) || probe.SrcSlot == cfg.Slot.Local) {
		return false, conn.Refuse("NOT_AUTHORIZED", "probe does not match the local destination slot")
	}
	reserved, err := cfg.ProbeReservation(probe)
	if cfg.Unbound {
		if err != nil || reserved {
			return false, conn.Refuse("SLOT_MOVED", "check the destination slot binding")
		}
		return false, conn.Refuse(slotNotRegistered, "register the destination slot")
	}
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
	if cfg.TrackerReachable != nil {
		switch trackerError(cfg.TrackerReachable(ctx, probe.TrackerRemote)) {
		case "":
			answer.TrackerRemote = probe.TrackerRemote
		case "TRACKER_SCHEMA_MISMATCH":
			return false, conn.Refuse("TRACKER_SCHEMA_MISMATCH", "upgrade bd on the destination host")
		default:
			return false, conn.Refuse("TRACKER_UNAVAILABLE", "check the destination tracker")
		}
	}
	push := cfg.AuthorizeHello != nil && cfg.PreflightOffer != nil && cfg.Offer != nil && cfg.Prepared != nil && cfg.Grant != nil && cfg.Activated != nil && cfg.Ack != nil && cfg.Abort != nil
	if push || cfg.PendingTransfers != nil {
		answer.Versions = maps.Clone(answer.Versions)
	}
	if push {
		answer.Versions["zap_push"] = "1"
	}
	if cfg.PendingTransfers != nil {
		answer.Versions["zap_pending_transfers"] = "1"
	}
	return true, conn.Reply(frameProbeOK, answer)
}

// servePull reverses roles on the same authenticated connection. On success
// this host becomes the source and sends its Hello first; the dialing side
// enters the ordinary destination exchange. On failure the peer gets the
// existing typed refusal and no local state changes.
func servePull(ctx context.Context, conn *Conn, peer xferv3.Host, body []byte, cfg ServerConfig) error {
	var pull zaptx.Pull
	if err := decodeJSON(body, &pull); err != nil || pull.Proto != Protocol {
		return refuseOrError(conn, "PROTO_MISMATCH", "expected zap protocol 1", err)
	}
	if !validSlotLabel(pull.DstSlot) {
		return conn.Refuse("PROTO_MISMATCH", "invalid pull destination slot")
	}
	if cfg.AuthorizePull == nil || cfg.SourceServe == nil || cfg.Peer == "" || peer.String() != cfg.Peer {
		return conn.Refuse("NOT_AUTHORIZED", "this amq-zap does not accept pull requests")
	}
	if cfg.LockPull != nil {
		release, err := cfg.LockPull()
		if err != nil {
			if errors.Is(err, zaptx.ErrBusy) {
				return refuseOrError(conn, "TX_IN_FLIGHT", "another pull is in progress", err)
			}
			return refuseOrError(conn, "UNSETTLED_STATE", "cannot acquire the source pull lock", err)
		}
		defer release()
	}
	hello, err := cfg.AuthorizePull(peer.String(), pull)
	if err != nil {
		// Report actionable categories without forwarding paths or command output.
		code, _, _ := strings.Cut(err.Error(), ":")
		switch code {
		case "SUPERSEDED":
			return refuseOrError(conn, code, "the owning incarnation was retired", err)
		case "HANDOFF_MISSING":
			return refuseOrError(conn, code, "send a fresh handoff for each mailbox on the source", err)
		case "TRACKER_UNAVAILABLE":
			return refuseOrError(conn, code, "check the declared source tracker", err)
		case "TRACKER_SCHEMA_MISMATCH":
			return refuseOrError(conn, code, "upgrade bd on the source host", err)
		case "TX_IN_FLIGHT", "UNSETTLED_STATE", "WRITERS_UNRESOLVED":
			return refuseOrError(conn, code, "settle the source before pulling", err)
		default:
			return refuseOrError(conn, "NOT_AUTHORIZED", "pull does not match the local source binding", err)
		}
	}
	// The authorized Hello is authoritative: check it agrees with the pull
	// request and this host's advertised versions instead of rewriting it.
	// The source Hello must advance the destination's own reserved epoch by
	// exactly one, and neither side may advertise a different protocol set.
	if hello.Proto != Protocol || hello.Env != pull.Env || hello.DstSlot != pull.DstSlot ||
		hello.SrcSlot != cfg.Incarnation || hello.Role != zaptx.Source {
		return conn.Refuse("NOT_AUTHORIZED", "pull source hello does not match the request")
	}
	if pull.Epoch == ^uint64(0) || hello.Epoch != pull.Epoch+1 {
		return conn.Refuse("NOT_AUTHORIZED", "pull source hello does not advance the destination epoch")
	}
	if !maps.Equal(hello.Versions, cfg.Versions) || !maps.Equal(pull.Versions, cfg.Versions) {
		return conn.Refuse("VERSION_MISMATCH", "peer changed during transfer")
	}
	if err := conn.Reply(frameHello, hello); err != nil {
		return err
	}
	kind, body, err := conn.ReadRequest()
	if err != nil {
		return err
	}
	if kind == frameRefuse {
		var refusal Refusal
		if err := decodeJSON(body, &refusal); err != nil {
			return err
		}
		return errors.New("pull destination refused: " + refusal.Error())
	}
	if kind != frameHelloOK {
		return conn.Refuse("PROTO_MISMATCH", "pull destination must answer hello_ok")
	}
	var ok zaptx.HelloOK
	if err := decodeJSON(body, &ok); err != nil {
		return err
	}
	if !maps.Equal(ok.Versions, cfg.Versions) {
		return conn.Refuse("VERSION_MISMATCH", "peer changed during transfer")
	}
	// Honor cancellation before the source starts any mutation.
	if err := ctx.Err(); err != nil {
		return err
	}
	return cfg.SourceServe(ctx, conn, hello)
}

// Callback errors cross only as typed protocol categories, never diagnostics.
func trackerError(err error) string {
	if err == nil {
		return ""
	}
	code, _, _ := strings.Cut(err.Error(), ":")
	if code == "TRACKER_SCHEMA_MISMATCH" || code == "TRACKER_UNAVAILABLE" {
		return code
	}
	return "TRACKER_UNAVAILABLE"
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

func transferPage(pending []xferv3.PendingMetadata, offset int, now time.Time) (*zaptx.ProbeTransfers, int) {
	end := min(offset+probeTransferPageLimit, len(pending))
	page := &zaptx.ProbeTransfers{Count: len(pending), Transfers: make([]zaptx.ProbeTransfer, 0, end-offset), More: end < len(pending)}
	for _, item := range pending[offset:end] {
		page.Transfers = append(page.Transfers, zaptx.ProbeTransfer{ID: item.ID.String(), Age: max(now.Sub(item.Modified), 0)})
	}
	return page, end
}

func serveTransferPage(conn *Conn, body []byte, pending []xferv3.PendingMetadata, offset *int, lastID *string) (bool, error) {
	var page zaptx.ProbeTransferPage
	if err := decodeJSON(body, &page); err != nil || page.After != *lastID {
		return false, refuseOrError(conn, "PROTO_MISMATCH", "invalid pending transfer cursor", err)
	}
	answer, end := transferPage(pending, *offset, time.Now())
	if len(answer.Transfers) > 0 {
		*lastID = answer.Transfers[len(answer.Transfers)-1].ID
	}
	*offset = end
	return answer.More, conn.Reply(frameProbeOK, answer)
}

// ConfirmPullAbort lets the dialing side close the child only after the
// source has durably reopened admission.
func (c *Conn) ConfirmPullAbort(tx string) error {
	return c.Reply(frameAck, struct {
		Tx string `json:"tx"`
	}{tx})
}

func (c *Conn) waitPullAbort(tx string) error {
	kind, body, err := c.recv()
	if err != nil {
		return err
	}
	var confirmed struct {
		Tx string `json:"tx"`
	}
	if kind != frameAck || decodeJSON(body, &confirmed) != nil || confirmed.Tx != tx {
		return zaptx.ErrConflict
	}
	return nil
}
