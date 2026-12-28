// Package linkipc carries one exchange between an adapter and the link
// companion over a local connection that the caller has already authenticated
// as belonging to the same user.
//
// Every frame is a version byte (1), a kind byte, a big-endian uint32 payload
// length and exactly that many payload bytes. The opening side sends one open
// frame and receives opened or refused. After opened, each direction carries
// data frames and ends with one finish frame. A connection that ends in any
// other way is a failed exchange, never a clean end of stream.
package linkipc

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// openLimit bounds opening only. The opened exchange has no limit of its own.
const openLimit = 5 * time.Second

// Service is the wire code of one fixed link service.
type Service byte

const (
	Mail Service = 1 // amq/mail/1
	Zap  Service = 2 // amq/zap/1
	Who  Service = 3 // amq/who/1
)

// maxBinding is the longest local binding id in bytes.
const maxBinding = 128

// openFixed is the service byte and the uint32 budget before the binding id.
const openFixed = 1 + 4

// Request names what the opening side asks for.
type Request struct {
	Service Service
	// Binding is an opaque local id of 1 to 128 ASCII letters, digits,
	// hyphens or underscores.
	Binding string
	// Budget is the time left to open the exchange. The wire carries whole
	// milliseconds, and no opening takes longer than five seconds.
	Budget time.Duration
}

// Refusal carries a nonzero answer byte, including codes from newer peers.
type Refusal byte

const (
	RefusalVersion     Refusal = 1
	RefusalMalformed   Refusal = 2
	RefusalService     Refusal = 3
	RefusalBinding     Refusal = 4
	RefusalExpired     Refusal = 5
	RefusalUnavailable Refusal = 6
	RefusalBusy        Refusal = 7
)

// Valid reports whether this byte is a refusal. Zero means success.
func (r Refusal) Valid() bool { return r != 0 }

// RefusalCode returns only the refusal byte, never a local error string.
func RefusalCode(err error) Refusal {
	if code, ok := errors.AsType[Refusal](err); ok && code.Valid() {
		return code
	}
	return RefusalUnavailable
}

func (r Refusal) Error() string {
	switch r {
	case RefusalVersion:
		return "link refused: unsupported protocol version"
	case RefusalMalformed:
		return "link refused: malformed open request"
	case RefusalService:
		return "link refused: unsupported service"
	case RefusalBinding:
		return "link refused: unknown binding"
	case RefusalExpired:
		return "link refused: open request expired"
	case RefusalUnavailable:
		return "link refused: service unavailable"
	case RefusalBusy:
		return "link refused: busy, try again"
	default:
		return fmt.Sprintf("link refused, unknown code %d", byte(r))
	}
}

// Open asks the peer for one exchange and returns its stream once the peer has
// admitted the request. It takes over conn and its deadlines, and closes conn
// on failure. Opening ends at the earliest of the ctx deadline, the request's
// budget and five seconds. After that only ctx bounds the stream. A refusal by
// the peer is returned as a Refusal.
func Open(ctx context.Context, conn net.Conn, req Request) (*Stream, error) {
	s := newStream(ctx, conn)
	if err := s.open(ctx, req); err != nil {
		return nil, fmt.Errorf("open link: %w", s.fail(err))
	}
	return s, nil
}

func (s *Stream) open(ctx context.Context, req Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if code := req.check(); code != 0 {
		return fmt.Errorf("invalid request (%s)", code.Error())
	}
	deadline := openDeadline(ctx, req.Budget)
	budget := time.Until(deadline).Milliseconds()
	if budget <= 0 {
		return context.DeadlineExceeded
	}
	if err := s.conn.SetDeadline(deadline); err != nil {
		return err
	}
	payload := make([]byte, 0, openFixed+len(req.Binding))
	payload = append(payload, byte(req.Service))
	payload = binary.BigEndian.AppendUint32(payload, uint32(budget))
	payload = append(payload, req.Binding...)
	if _, err := s.writeFrame(kindOpen, payload); err != nil {
		return err
	}
	kind, _, err := s.readHeader()
	if err != nil {
		return err
	}
	switch kind {
	case kindOpened:
		return s.restoreDeadline(ctx)
	case kindRefused:
		var code [1]byte
		if err := s.readFull(code[:]); err != nil {
			return err
		}
		if !Refusal(code[0]).Valid() {
			return fmt.Errorf("%w: refusal code is zero", ErrProtocol)
		}
		return Refusal(code[0])
	default:
		return fmt.Errorf("%w: frame kind %d answers an open request", ErrProtocol, kind)
	}
}

// Accept reads one open request, validates it and calls admit once. The stream
// is returned after admit has succeeded and the peer has been told. A Refusal
// in admit's error is sent as its code, and any other error is sent as
// RefusalUnavailable without its text. The context passed to admit ends with
// the opening. Accept takes over conn and its deadlines as Open does.
func Accept(ctx context.Context, conn net.Conn, admit func(context.Context, Request) error) (*Stream, error) {
	s := newStream(ctx, conn)
	if err := s.accept(ctx, admit); err != nil {
		return nil, fmt.Errorf("accept link: %w", s.fail(err))
	}
	return s, nil
}

func (s *Stream) accept(ctx context.Context, admit func(context.Context, Request) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	start := time.Now()
	deadline := openDeadlineFrom(ctx, start, openLimit)
	if err := s.conn.SetDeadline(deadline); err != nil {
		return err
	}
	kind, size, err := s.readHeader()
	switch {
	case errors.Is(err, errVersion):
		return s.refuse(RefusalVersion, err)
	case errors.Is(err, ErrProtocol):
		return s.refuse(RefusalMalformed, err)
	case err != nil:
		return err
	case kind != kindOpen:
		return s.refuse(RefusalMalformed, fmt.Errorf("%w: frame kind %d before open", ErrProtocol, kind))
	}
	// Charge the header and fixed fields to the advertised budget too.
	// The peer can delay even the first byte of the binding.
	payload := make([]byte, size)
	if err := s.readFull(payload[:openFixed]); err != nil {
		return err
	}
	budget := time.Duration(binary.BigEndian.Uint32(payload[1:openFixed])) * time.Millisecond
	if budget == 0 {
		return s.refuse(RefusalExpired, RefusalExpired)
	}
	if budgetEnd := start.Add(budget); budgetEnd.Before(deadline) {
		deadline = budgetEnd
		if err := s.conn.SetDeadline(deadline); err != nil {
			return err
		}
	}
	if err := s.readFull(payload[openFixed:]); err != nil {
		return err
	}
	req := Request{Service: Service(payload[0]), Binding: string(payload[openFixed:]), Budget: budget}
	if code := req.check(); code != 0 {
		return s.refuse(code, code)
	}
	admitCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if err := admitCtx.Err(); err != nil {
		return err
	}
	if err := admit(admitCtx, req); err != nil {
		return s.refuse(RefusalCode(err), err)
	}
	if err := admitCtx.Err(); err != nil {
		return err
	}
	if _, err := s.writeFrame(kindOpened, nil); err != nil {
		return err
	}
	return s.restoreDeadline(ctx)
}

// refuse sends code within the opening deadline and returns cause, which stays
// on this side.
func (s *Stream) refuse(code Refusal, cause error) error {
	_, _ = s.writeFrame(kindRefused, []byte{byte(code)})
	return cause
}

// check returns the code that refuses an invalid request, or zero.
func (r Request) check() Refusal {
	if r.Service < Mail || r.Service > Who {
		return RefusalService
	}
	if len(r.Binding) < 1 || len(r.Binding) > maxBinding {
		return RefusalMalformed
	}
	for i := range len(r.Binding) {
		c := r.Binding[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return RefusalMalformed
		}
	}
	if r.Budget <= 0 {
		return RefusalExpired
	}
	return 0
}

func openDeadline(ctx context.Context, budget time.Duration) time.Time {
	return openDeadlineFrom(ctx, time.Now(), budget)
}

func openDeadlineFrom(ctx context.Context, start time.Time, budget time.Duration) time.Time {
	deadline := start.Add(min(budget, openLimit))
	if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
		return end
	}
	return deadline
}

// restoreDeadline replaces the opening deadline with the one of the exchange.
func (s *Stream) restoreDeadline(ctx context.Context) error {
	end, _ := ctx.Deadline()
	return s.conn.SetDeadline(end)
}

func (s *Stream) readFull(p []byte) error {
	_, err := io.ReadFull(s.conn, p)
	return connError(err)
}
