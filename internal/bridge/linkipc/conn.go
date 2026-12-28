package linkipc

import (
	"context"
	"net"
	"time"
)

// Services returns every fixed link service.
func Services() []Service { return []Service{Mail, Zap, Who} }

// String is the service name in the bindings file and in reports.
func (s Service) String() string {
	switch s {
	case Mail:
		return "mail"
	case Zap:
		return "zap"
	case Who:
		return "who"
	default:
		return "unknown"
	}
}

// Conn is one opened exchange as a net.Conn. Deadlines and addresses are those
// of the local socket, and every byte stays framed. A deadline that passes
// ends the exchange, so it cannot be moved afterwards to try again.
type Conn struct {
	stream *Stream
	openBy time.Time
}

var _ net.Conn = (*Conn)(nil)

// OpenDeadline is the end of the opening time that this exchange was given. A
// handshake that follows the opening is charged against the same deadline.
func (c *Conn) OpenDeadline() time.Time { return c.openBy }

func (c *Conn) Read(p []byte) (int, error)  { return c.stream.Read(p) }
func (c *Conn) Write(p []byte) (int, error) { return c.stream.Write(p) }

// CloseWrite tells the peer that this direction is complete.
func (c *Conn) CloseWrite() error { return c.stream.CloseWrite() }

// Close releases the exchange. Without CloseWrite the peer sees it fail.
func (c *Conn) Close() error { return c.stream.Close() }

// Reset abandons the exchange.
func (c *Conn) Reset() { c.stream.Reset() }

func (c *Conn) LocalAddr() net.Addr                { return c.stream.conn.LocalAddr() }
func (c *Conn) RemoteAddr() net.Addr               { return c.stream.conn.RemoteAddr() }
func (c *Conn) SetDeadline(t time.Time) error      { return c.stream.conn.SetDeadline(t) }
func (c *Conn) SetReadDeadline(t time.Time) error  { return c.stream.conn.SetReadDeadline(t) }
func (c *Conn) SetWriteDeadline(t time.Time) error { return c.stream.conn.SetWriteDeadline(t) }

// DialCompanion opens one exchange through the companion of this user. The
// binding and service of req select the remote peer. The opening deadline
// starts here and covers the local connection too. After opening only ctx
// bounds the exchange.
func DialCompanion(ctx context.Context, req Request) (*Conn, error) {
	return dial(ctx, companionSocket, req)
}

// DialService opens one exchange with the adapter that listens for the service
// of req, and otherwise works as DialCompanion does.
func DialService(ctx context.Context, req Request) (*Conn, error) {
	if req.Service.String() == "unknown" {
		return nil, RefusalService
	}
	return dial(ctx, socketName(req.Service), req)
}

func dial(ctx context.Context, name string, req Request) (*Conn, error) {
	openBy := openDeadline(ctx, req.Budget)
	dialCtx, cancel := context.WithDeadline(ctx, openBy)
	defer cancel()
	conn, err := dialSocket(dialCtx, name)
	if err != nil {
		return nil, err
	}
	req.Budget = time.Until(openBy)
	stream, err := Open(ctx, conn, req)
	if err != nil {
		return nil, err
	}
	return &Conn{stream: stream, openBy: openBy}, nil
}

const companionSocket = "link.sock"

func socketName(s Service) string { return s.String() + ".sock" }

// ListenCompanion takes the companion socket of this user.
func ListenCompanion() (*Listener, error) { return listen(companionSocket) }

// ListenService takes the socket of one service, for its local adapter.
func ListenService(s Service) (*Listener, error) {
	if s.String() == "unknown" {
		return nil, RefusalService
	}
	return listen(socketName(s))
}

// Pending is one local caller that runs as the same user and has not opened
// its exchange yet.
type Pending struct{ conn net.Conn }

// Open reads the caller's request and calls admit once, as Accept does. The
// context of admit ends when admit returns. Only ctx bounds the exchange.
func (p *Pending) Open(ctx context.Context, admit func(context.Context, Request) error) (*Conn, error) {
	c := &Conn{}
	stream, err := Accept(ctx, p.conn, func(admitCtx context.Context, req Request) error {
		c.openBy, _ = admitCtx.Deadline()
		return admit(admitCtx, req)
	})
	if err != nil {
		return nil, err
	}
	c.stream = stream
	return c, nil
}

// Close drops a caller that will not be opened.
func (p *Pending) Close() error { return p.conn.Close() }
